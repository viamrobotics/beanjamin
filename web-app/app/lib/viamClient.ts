// Types only — no runtime side effects
import type { JsonValue } from "@bufbuild/protobuf";
import type { ViamClient, RobotClient } from "@viamrobotics/sdk";
import type { PoseValue } from "./calibration";
import { ORG_ID, RESOURCE_NAME } from "./fleet";
import { withTimeout } from "./timeout";

/**
 * Upper bound on one RPC to a machine once connected. A dead WebRTC channel can
 * leave a call pending forever, and the dashboard's refresh waits on every
 * machine's call before the next cycle, so one hung machine would otherwise
 * freeze them all.
 */
export const MACHINE_CALL_TIMEOUT_MS = 15_000;

/**
 * finish_registration retrains the face embeddings before it answers, which
 * takes far longer than an ordinary command.
 */
const FINISH_REGISTRATION_TIMEOUT_MS = 120_000;

export interface ViamConnection {
  viamClient: ViamClient;
  robotClient: RobotClient;
  machineId: string;
  hostname: string;
  isDev: boolean;
}

// --------------- Dev mode (localhost) ---------------

// Dev mode returns mock data so the app runs without a real robot.
//
// Detection rules:
//   - No `userToken` cookie → dev mode (no way to make a real connection).
//   - userToken present:
//       1. ?mock=1 query param → force dev mode
//       2. ?mock=0 query param → force real mode
//       3. otherwise → real mode
function isDevMode(): boolean {
  if (typeof window === "undefined") return false;

  if (!hasUserToken()) return true;

  const params = new URLSearchParams(window.location.search);
  const mockParam = params.get("mock");
  if (mockParam === "1" || mockParam === "true") return true;
  if (mockParam === "0" || mockParam === "false") return false;

  return false;
}

function hasUserToken(): boolean {
  if (typeof document === "undefined") return false;
  const prefix = "userToken=";
  for (const part of document.cookie.split(";")) {
    if (part.trim().startsWith(prefix)) return true;
  }
  return false;
}

// Simulated queue: each order takes DEV_ORDER_DURATION_MS to process
const DEV_ORDER_DURATION_MS = 15_000;
const DEV_STEPS = [
  "Grinding",
  "Tamping",
  "Locking portafilter",
  "Brewing",
  "Serving",
  "Cleaning", // exercises the "Ready to pick up" green card in dev mode
];

interface DevOrder {
  id: string;
  name: string;
  drink: string;
  beans: string;
}
// Mirrors the backend's recent buffer in dev mode so the frontend can poll
// a single shape regardless of which environment it's running in.
interface DevRecentOrder {
  id: string;
  name: string;
  drink: string;
  beans: string;
  rawStep: string;
  completedAt: number; // ms epoch
}
const DEV_RECENT_DISPLAY_MS = 15_000;
const devQueue: DevOrder[] = [];
const devRecent: DevRecentOrder[] = [];
let devOrderCounter = 0;
let devProcessing = false;
let devProcessingStartedAt = 0;

function startDevProcessing() {
  if (devProcessing) return;
  devProcessing = true;
  devProcessingStartedAt = Date.now();
  const tick = () => {
    if (devQueue.length === 0) {
      devProcessing = false;
      return;
    }
    setTimeout(() => {
      const finished = devQueue.shift();
      if (finished) {
        devRecent.push({
          id: finished.id,
          name: finished.name,
          drink: finished.drink,
          beans: finished.beans,
          rawStep: DEV_STEPS[DEV_STEPS.length - 1],
          completedAt: Date.now(),
        });
        devFinished.unshift({
          id: finished.id,
          drink: finished.drink,
          beans: finished.beans,
          customerName: finished.name,
          at: new Date(),
          status: "done",
        });
      }
      // Start timing the next order
      devProcessingStartedAt = Date.now();
      tick();
    }, DEV_ORDER_DURATION_MS);
  };
  tick();
}

function pruneDevRecent() {
  const cutoff = Date.now() - DEV_RECENT_DISPLAY_MS;
  while (devRecent.length > 0 && devRecent[0].completedAt < cutoff) {
    devRecent.shift();
  }
}

// Stands in for the machine's order-events readings: dev orders land here as
// they finish. Seeded so the report flow has orders to show before any dev
// order has run.
const devFinished: RecentOrder[] = [
  {
    id: "dev-seed-2",
    drink: "iced_latte",
    beans: "regular",
    customerName: "Ada",
    at: new Date(Date.now() - 4 * 60_000),
    status: "done",
  },
  {
    id: "dev-seed-1",
    drink: "lungo",
    beans: "decaf",
    customerName: "Grace",
    at: new Date(Date.now() - 38 * 60_000),
    status: "failed",
  },
  {
    id: "dev-seed-0",
    drink: "espresso",
    beans: "light_roast",
    customerName: "Ada",
    at: new Date(Date.now() - 3 * 24 * 60 * 60_000),
    status: "done",
  },
];

// Mirrors the backend's "claimed order" rule in dev mode: the front order is
// only being made while the simulated consumer is running.
function isDevOrderInFlight(index: number): boolean {
  return index === 0 && devProcessing;
}

function getDevStep(): string {
  if (!devProcessing || devQueue.length === 0) return "";
  const elapsed = Date.now() - devProcessingStartedAt;
  const stepDuration = DEV_ORDER_DURATION_MS / DEV_STEPS.length;
  const stepIndex = Math.min(
    Math.floor(elapsed / stepDuration),
    DEV_STEPS.length - 1,
  );
  return DEV_STEPS[stepIndex];
}

// --------------- Lazy SDK loader ---------------

let sdkCache: {
  createViamClient: typeof import("@viamrobotics/sdk").createViamClient;
  GenericServiceClient: typeof import("@viamrobotics/sdk").GenericServiceClient;
  CameraClient: typeof import("@viamrobotics/sdk").CameraClient;
  Cookies: typeof import("js-cookie").default;
} | null = null;

async function loadSDK() {
  if (sdkCache) return sdkCache;
  const [viamSdk, cookies] = await Promise.all([
    import("@viamrobotics/sdk"),
    import("js-cookie"),
  ]);
  sdkCache = {
    createViamClient: viamSdk.createViamClient,
    GenericServiceClient: viamSdk.GenericServiceClient,
    CameraClient: viamSdk.CameraClient,
    Cookies: cookies.default,
  };
  return sdkCache;
}

// --------------- Public API ---------------

const COFFEE_SERVICE_NAME = "coffee-lifecycle";
const CUSTOMER_DETECTOR_SERVICE_NAME = "customer-detector";

/**
 * Issue a DoCommand against a generic service on the machine. The SDK is
 * imported lazily (loadSDK), so every call has to build its client from the
 * loaded module rather than holding one.
 *
 * The backend returns plain JSON maps, which the SDK types only as `unknown`;
 * callers name the shape they expect via T.
 */
async function doCommand<T>(
  conn: ViamConnection,
  serviceName: string,
  command: Record<string, JsonValue>,
  timeoutMs = MACHINE_CALL_TIMEOUT_MS,
): Promise<T> {
  const sdk = await loadSDK();
  const svc = new sdk.GenericServiceClient(conn.robotClient, serviceName);
  const label = `${serviceName} ${Object.keys(command).join(",")}`;
  return (await withTimeout(svc.doCommand(command), timeoutMs, label)) as unknown as T;
}

export async function connectToViam(partId: string): Promise<ViamConnection> {
  if (isDevMode()) {
    console.log("[dev] using mock Viam connection");
    return {
      viamClient: {} as ViamClient,
      robotClient: {} as RobotClient,
      machineId: "dev-machine",
      hostname: "localhost",
      isDev: true,
    };
  }

  if (!partId) {
    throw new Error("connectToViam: partId is required");
  }

  const sdk = await loadSDK();

  const raw = sdk.Cookies.get("userToken");
  if (!raw) {
    throw new Error('No "userToken" cookie found');
  }
  const { access_token } = JSON.parse(raw) as { access_token: string };

  const viamClient = await sdk.createViamClient({
    credentials: {
      type: "access-token",
      payload: access_token,
    },
  });

  const partResp = await viamClient.appClient.getRobotPart(partId);
  const part = partResp.part;
  if (!part) {
    throw new Error(`getRobotPart(${partId}) returned no part`);
  }
  const hostname = part.fqdn;
  const machineId = part.robot;

  const robotClient = await viamClient.connectToMachine({
    host: hostname,
  });

  return { viamClient, robotClient, machineId, hostname, isDev: false };
}

/** Read a key from the machine's user-defined metadata. */
export async function getMachineMetadataKey(
  conn: ViamConnection,
  key: string,
): Promise<string | undefined> {
  if (isDevMode()) return "dev-mock-key";

  const metadata = await conn.viamClient.appClient.getRobotMetadata(
    conn.machineId,
  );
  const value = metadata[key];
  return typeof value === "string" ? value : undefined;
}

/** Get the human-readable machine name from the Viam app. */
export async function getMachineName(conn: ViamConnection): Promise<string> {
  const robot = await conn.viamClient.appClient.getRobot(conn.machineId);
  return robot?.name ?? "";
}

export interface StepEntry {
  step: string;
  started_at: string;
}

export type Fulfillment = "pickup" | "delivery";

export interface QueueOrder {
  id: string;
  /** Decaf espresso and lungo still arrive as the legacy ids "decaf" / "decaf_lungo" (see splitDrink). */
  drink: string;
  /** The beans the drink is made from. Absent from older modules. */
  beans?: string;
  customer_name: string;
  /** Absent from callers that don't misspell, and from older modules. */
  modified_customer_name?: string;
  /**
   * How the customer receives the drink. Optional so dashboards can still
   * talk to machines running older module versions that don't send it;
   * treat absent as "pickup" (the backend default).
   */
  fulfillment?: Fulfillment;
  /** The milk for a milk drink; empty or absent otherwise, and from older modules. */
  milk?: string;
  /** The spice dashed over the drink; empty or absent for none, and from older modules. */
  spice?: string;
  enqueued_at: string;
  raw_step: string;
  step_history: StepEntry[];
  /**
   * RFC3339 timestamp set by the backend when the espresso routine for this
   * order finished. Empty string means the order is still pending. The
   * backend keeps completed orders visible for ~15s after this timestamp,
   * then prunes them automatically.
   */
  completed_at: string;
  /**
   * Whether `cancelOrder` would be accepted for this order: true for orders
   * still waiting, false for the one being made and for completed ones. The
   * backend owns the rule — the front order is not "being made" while the
   * queue is paused or idle. Optional so the kiosk still works against
   * machines running older module versions that don't send it.
   */
  cancellable?: boolean;
}

export interface QueueStatus {
  count: number;
  orders: QueueOrder[];
  is_paused: boolean;
  is_busy: boolean;
  current_step: string;
  /** Every beans the machine grinds, regular included. Absent from older modules (see beanOptionsOf). */
  bean_options?: string[];
  can_serve_decaf?: boolean;
  /**
   * The milks an iced latte can be ordered with (the machine's milk_options),
   * the default first. Absent from older modules.
   */
  milk_options?: string[];
  /**
   * Seconds a new order would wait for the drinks ahead of it, estimated from
   * recent drinks' durations. Absent until the machine has made a drink, and
   * from older modules.
   */
  expected_wait_sec?: number;
  /**
   * Whether the ice machine answered the coffee service's last probe. Only on
   * a machine serving iced drinks; absent from older modules.
   */
  iced_available?: boolean;
  /** Why the ice machine is unavailable, for logs; "" while it is available. */
  iced_unavailable_reason?: string;
  /**
   * Whether the machine serves the mug drinks (americano, hot_water), its
   * can_serve_mug_drinks; absent from older modules.
   */
  mug_drinks_available?: boolean;
  /**
   * The spices an iced latte can be dashed with (the machine's spice_options).
   * Absent when the machine offers no spice, and from older modules.
   */
  spice_options?: string[];
  /**
   * Whether the machine records customer issue reports (its issue_sensor_name
   * is set). Absent from older modules.
   */
  issue_reports_available?: boolean;
}

/**
 * Per-machine dashboard state. Absent from the map (`undefined`) means the
 * first poll hasn't completed yet.
 *   - ok:         connected and the coffee-lifecycle service answered.
 *   - no-service: connected, but this machine isn't running coffee-lifecycle.
 *   - error:      the connection or the queue RPC failed.
 */
export type MachineQueueState =
  | { kind: "ok"; status: QueueStatus }
  | { kind: "no-service" }
  | { kind: "error" };

/**
 * Whether the coffee-lifecycle service is present on the machine. A machine can
 * be online and reachable without running it, in which case getQueue would
 * fail spuriously — the dashboard checks this first so a missing service shows
 * as a distinct state rather than a connection error.
 */
export async function hasCoffeeService(conn: ViamConnection): Promise<boolean> {
  if (isDevMode()) return true;
  const names = await withTimeout(
    conn.robotClient.resourceNames(),
    MACHINE_CALL_TIMEOUT_MS,
    "resourceNames",
  );
  // The coffee service is a generic service (type "service", subtype
  // "generic"). Match all three so a component or sensor that happens to share
  // the name can't be mistaken for the service.
  return names.some(
    (n) =>
      n.name === COFFEE_SERVICE_NAME &&
      n.type === "service" &&
      n.subtype === "generic",
  );
}

export async function getQueue(conn: ViamConnection): Promise<QueueStatus> {
  if (isDevMode()) {
    pruneDevRecent();
    const devStep = getDevStep();
    // Recent first (most-recent-first), then pending — same shape as the
    // real backend's List() / Status() output.
    const recentOrders: QueueOrder[] = [...devRecent].reverse().map((r) => ({
      id: r.id,
      drink: r.drink,
      beans: r.beans,
      customer_name: r.name,
      fulfillment: "pickup" as const,
      enqueued_at: new Date(r.completedAt).toISOString(),
      raw_step: r.rawStep,
      step_history: [],
      completed_at: new Date(r.completedAt).toISOString(),
      cancellable: false,
    }));
    const pendingOrders: QueueOrder[] = devQueue.map((o, i) => ({
      id: o.id,
      drink: o.drink,
      beans: o.beans,
      customer_name: o.name,
      fulfillment: "pickup" as const,
      enqueued_at: new Date().toISOString(),
      raw_step: i === 0 ? devStep : "",
      step_history:
        i === 0 && devStep
          ? [{ step: devStep, started_at: new Date().toISOString() }]
          : [],
      completed_at: "",
      cancellable: !isDevOrderInFlight(i),
    }));
    return {
      count: devQueue.length,
      orders: [...recentOrders, ...pendingOrders],
      is_paused: false,
      is_busy: devQueue.length > 0,
      current_step: devStep,
      // Cappuccina's grinders, so the bean picker shows in dev mode.
      bean_options: ["regular", "light_roast", "decaf"],
      // Stand-in for a machine's milk_options so the kiosk's milk choice
      // renders in dev mode.
      milk_options: ["whole", "oat"],
      // A flat two minutes per queued drink, so the wait label renders.
      expected_wait_sec: devQueue.length * 120,
      iced_available: true,
      // So the mug drinks render orderable in dev mode.
      mug_drinks_available: true,
      spice_options: ["cinnamon", "nutmeg"],
      issue_reports_available: true,
    };
  }

  const sdk = await loadSDK();
  const coffeeService = new sdk.GenericServiceClient(
    conn.robotClient,
    COFFEE_SERVICE_NAME,
  );
  // getStatus, not doCommand — the queue is served off the service's Status().
  return (await withTimeout(
    coffeeService.getStatus(),
    MACHINE_CALL_TIMEOUT_MS,
    `${COFFEE_SERVICE_NAME} getStatus`,
  )) as unknown as QueueStatus;
}

export async function prepareOrder(
  conn: ViamConnection,
  opts: {
    drink: string;
    /** Omitted or "regular" for the regular beans. */
    beans?: string;
    drinkLabel: string;
    /** The name the customer gave; what aggregation groups on. */
    customerName: string;
    /** The misspelling to show and speak. Omitted, the backend uses customerName. */
    modifiedName?: string;
    customerEmail?: string;
    pronunciation?: string;
    /** Defaults to "pickup" on the backend when omitted. */
    fulfillment?: Fulfillment;
    /** The milk for a milk drink (one of the machine's milk_options). Omitted,
     * the backend uses its first milk. */
    milk?: string;
    /** The spice to dash over a drink that takes one (one of the machine's
     * spice_options). Omitted for none. */
    spice?: string;
  },
): Promise<{ status: string; queue_position?: number; order_id?: string }> {
  if (isDevMode()) {
    if (opts.customerName) {
      const id = `dev-${++devOrderCounter}`;
      devQueue.push({
        id,
        name: opts.modifiedName || opts.customerName,
        drink: opts.drink,
        beans: opts.beans || "regular",
      });
      startDevProcessing();
      console.log(
        "[dev] order queued:",
        opts.customerName,
        "id:",
        id,
        "queue:",
        devQueue.map((o) => o.name),
      );
    }
    return {
      status: "queued",
      order_id: `dev-${devOrderCounter}`,
      queue_position: devQueue.length,
    };
  }

  const greeting = opts.pronunciation
    ? `One ${opts.drinkLabel} coming right up!`
    : undefined;

  const result = await doCommand<{ status: string }>(
    conn,
    COFFEE_SERVICE_NAME,
    {
      prepare_order: {
        drink: opts.drink,
        ...(opts.beans && opts.beans !== "regular" && { beans: opts.beans }),
        customer_name: opts.customerName,
        ...(opts.modifiedName && { modified_customer_name: opts.modifiedName }),
        ...(opts.customerEmail && { customer_email: opts.customerEmail }),
        ...(greeting && { initial_greeting: greeting }),
        ...(opts.fulfillment && { fulfillment: opts.fulfillment }),
        ...(opts.milk && { milk: opts.milk }),
        ...(opts.spice && { spice: opts.spice }),
      },
    },
  );
  console.log("[viamClient] prepareOrder result:", result);
  return result;
}

/**
 * Drop a still-waiting order from the queue. Rejects (throws) when the order
 * is the one being made, has already been made, or is gone — the backend is
 * the authority on that, so callers render the thrown message rather than
 * pre-judging it from a stale poll.
 */
export async function cancelOrder(
  conn: ViamConnection,
  orderId: string,
): Promise<{
  status: string;
  order_id: string;
  customer_name: string;
  drink: string;
  remaining: number;
}> {
  if (isDevMode()) {
    const i = devQueue.findIndex((o) => o.id === orderId);
    if (i < 0) throw new Error("no such order in the queue");
    if (isDevOrderInFlight(i)) {
      throw new Error("order is already being made");
    }
    const [removed] = devQueue.splice(i, 1);
    console.log("[dev] order cancelled:", removed.name, "id:", removed.id);
    return {
      status: "cancelled",
      order_id: removed.id,
      customer_name: removed.name,
      drink: removed.drink,
      remaining: devQueue.length,
    };
  }

  return doCommand(conn, COFFEE_SERVICE_NAME, { cancel_order: orderId });
}

/** An order a customer can report an issue with. */
export interface RecentOrder {
  id: string;
  drink: string;
  beans: string;
  customerName: string;
  /** When it was ordered, while being made; when it ended, once finished. */
  at: Date;
  /** "finished" is a just-finished order whose outcome has not synced yet. */
  status: "making" | "finished" | "done" | "failed";
}

/** How many days back the report screen offers finished orders from. */
export const RECENT_ORDERS_DAYS = 7;
const RECENT_ORDERS_WINDOW_MS = RECENT_ORDERS_DAYS * 24 * 60 * 60 * 1000;
// A busy week stays well under this; it only bounds the read.
const RECENT_ORDERS_LIMIT = 1000;

/**
 * This machine's most recently finished orders, newest first, read from its
 * order-events tabular data. An order shows up once the data manager has
 * synced its reading, so the one that just finished may lag behind.
 */
export async function getRecentOrders(
  conn: ViamConnection,
): Promise<RecentOrder[]> {
  if (isDevMode()) return devFinished.slice(0, RECENT_ORDERS_LIMIT);

  const { BSON } = await import("bson");
  const since = new Date(Date.now() - RECENT_ORDERS_WINDOW_MS);
  const stages = [
    {
      $match: {
        robot_id: conn.machineId,
        component_name: RESOURCE_NAME,
        time_received: { $gte: since },
      },
    },
    { $sort: { time_received: -1 } },
    { $limit: RECENT_ORDERS_LIMIT },
    {
      $project: {
        _id: 0,
        "data.readings.order_id": 1,
        "data.readings.drink": 1,
        "data.readings.beans": 1,
        "data.readings.decaf": 1,
        "data.readings.customer_name": 1,
        "data.readings.end_time": 1,
        "data.readings.order_ok": 1,
      },
    },
  ].map((st) => BSON.serialize(st));
  const rows = (await conn.viamClient.dataClient.tabularDataByMQL(
    ORG_ID,
    stages as unknown as Parameters<
      typeof conn.viamClient.dataClient.tabularDataByMQL
    >[1],
  )) as {
    data?: {
      readings?: {
        order_id?: string;
        drink?: string;
        beans?: string;
        decaf?: boolean;
        customer_name?: string;
        end_time?: string;
        order_ok?: boolean;
      };
    };
  }[];
  return rows
    .map((r) => r.data?.readings ?? {})
    .filter((x) => x.order_id)
    .map((x) => ({
      id: x.order_id!,
      drink: x.drink ?? "",
      beans: x.beans || (x.decaf ? "decaf" : "regular"),
      customerName: x.customer_name ?? "",
      at: x.end_time ? new Date(x.end_time) : new Date(0),
      status: x.order_ok ? ("done" as const) : ("failed" as const),
    }));
}

/**
 * Record a customer's issue with an order. A suggested issue carries its own
 * severity, so severity is only sent for a freeform ("other") report.
 */
export async function reportIssue(
  conn: ViamConnection,
  report: {
    orderId: string;
    issue: string;
    description?: string;
    severity?: string;
  },
): Promise<{ reported: boolean; order_id: string; severity: string }> {
  if (isDevMode()) {
    console.log("[dev] issue reported:", report);
    return {
      reported: true,
      order_id: report.orderId,
      severity: report.severity ?? "",
    };
  }
  return doCommand(conn, COFFEE_SERVICE_NAME, {
    report_issue: {
      order_id: report.orderId,
      issue: report.issue,
      ...(report.description && { description: report.description }),
      ...(report.severity && { severity: report.severity }),
    },
  });
}

// --- Customer Detector ---

export interface CustomerIdentification {
  identified: boolean;
  name?: string;
  email?: string;
  confidence?: number;
  message?: string;
}

/**
 * Stages one face capture for `pose`; a retake of the same pose replaces it.
 * Nothing is enrolled until `finishRegistration`.
 */
export async function registerCustomerFace(
  conn: ViamConnection,
  name: string,
  email: string,
  pose: number,
): Promise<{ registered: string; name: string; image_path: string }> {
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, {
    register_customer: { name, email, pose },
  });
}

/** Discards the customer's staged captures; safe to call more than once. */
export async function cancelRegistration(
  conn: ViamConnection,
  email: string,
): Promise<{ cancelled: string; discarded: number }> {
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, {
    cancel_registration: email,
  });
}

export async function finishRegistration(
  conn: ViamConnection,
  email: string,
): Promise<{ email: string; name: string; face_images: number }> {
  return doCommand(
    conn,
    CUSTOMER_DETECTOR_SERVICE_NAME,
    { finish_registration: email },
    FINISH_REGISTRATION_TIMEOUT_MS,
  );
}

/** One registered face photo, as the detector's `list_faces` returns it. */
export interface RegisteredFace {
  /** The photo's file name; what `deleteFace` takes. */
  file: string;
  mime: string;
  /** Base64 image bytes. */
  image: string;
}

export interface FaceProfile {
  email: string;
  /** False when no customer record exists for the email. */
  registered: boolean;
  /** The name on the customer's record; absent unless `registered`. */
  name?: string;
  faces: RegisteredFace[];
  /** True when the customer has more photos than one response carries. */
  truncated: boolean;
}

// Dev mode has no detector, so the profile page runs against a dozen drawn
// placeholders (enough to need scrolling) held here for the session.
const DEV_FACE_COLORS = [
  "#d4a373",
  "#a98467",
  "#6c584c",
  "#b08968",
  "#7f5539",
  "#9c6644",
  "#ddb892",
  "#ede0d4",
  "#e6ccb2",
  "#bc8a5f",
  "#8a5a44",
  "#c9ada7",
];
let devFaces: RegisteredFace[] = DEV_FACE_COLORS.map((c, i) => ({
  file: `face_dev_${i + 1}.jpeg`,
  mime: "image/svg+xml",
  image: btoa(
    `<svg xmlns="http://www.w3.org/2000/svg" width="160" height="160"><rect width="160" height="160" fill="${c}"/><circle cx="80" cy="70" r="34" fill="#fff" opacity=".7"/></svg>`,
  ),
}));

/** The photos registered under `email`, and the name on their record. */
export async function listFaces(
  conn: ViamConnection,
  email: string,
): Promise<FaceProfile> {
  if (isDevMode()) {
    return {
      email,
      registered: true,
      name: "Dev Customer",
      faces: [...devFaces],
      truncated: false,
    };
  }
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, { list_faces: email });
}

/** Deletes one registered photo; the machine retrains on what is left. */
export async function deleteFace(
  conn: ViamConnection,
  email: string,
  file: string,
): Promise<{ deleted: string; email: string; remaining: number }> {
  if (isDevMode()) {
    devFaces = devFaces.filter((f) => f.file !== file);
    return { deleted: file, email, remaining: devFaces.length };
  }
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, {
    delete_face: { email, file },
  });
}

export async function identifyCustomer(
  conn: ViamConnection,
): Promise<CustomerIdentification> {
  if (isDevMode()) {
    return { identified: false, message: "dev mode" };
  }
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, {
    identify_customer: true,
  });
}

/**
 * One order a customer places often: its drink, beans and fulfillment together.
 * drink may be a legacy decaf id (see splitDrink); beans is absent from older
 * modules.
 */
export interface UsualOrder {
  drink: string;
  beans?: string;
  fulfillment: Fulfillment;
}

/**
 * Every order the customer has placed at least 25% of the time, most-frequent
 * first (just their most-frequent when none reaches that), or an empty list
 * when they have no history. Older modules answer with a single drink instead
 * of a list; that is read as one pickup usual.
 */
export async function getUsualOrders(
  conn: ViamConnection,
  email: string,
): Promise<UsualOrder[]> {
  if (!email) return [];
  // Dev mode has no detector; give a link's email two sample usuals so the
  // welcome screen can be tried without a machine.
  if (isDevMode()) {
    return [
      { drink: "espresso", beans: "regular", fulfillment: "pickup" },
      { drink: "lungo", beans: "regular", fulfillment: "delivery" },
    ];
  }
  type Wire = { drink?: string; beans?: string; fulfillment?: string };
  const res = await doCommand<
    Wire & { has_usual?: boolean; usuals?: Wire[] }
  >(conn, CUSTOMER_DETECTOR_SERVICE_NAME, { get_usual: email });
  if (!res.has_usual) return [];
  const list = res.usuals ?? [res];
  return list.flatMap((u) =>
    u.drink
      ? [
          {
            drink: u.drink,
            beans: u.beans,
            fulfillment: u.fulfillment === "delivery" ? "delivery" : "pickup",
          },
        ]
      : [],
  );
}

export async function getCustomerDetectorInfo(
  conn: ViamConnection,
): Promise<{ camera_name: string }> {
  if (isDevMode()) {
    // No customer-detector in dev; let the caller's catch path skip face
    // registration rather than stranding it on an empty camera stream.
    throw new Error("dev mode: customer detector unavailable");
  }
  return doCommand(conn, CUSTOMER_DETECTOR_SERVICE_NAME, { get_info: true });
}

// --- CRM (loyalty) ---

const CRM_SERVICE_NAME = "crm";

export interface RewardContributor {
  email: string;
  points: number;
}

export interface Reward {
  id: string;
  name: string;
  description: string;
  points_required: number;
  contributed: number;
  remaining: number;
  funded: boolean;
  /** RFC3339; empty unless funded. */
  funded_at: string;
  /** Largest contribution first. */
  contributors: RewardContributor[];
}

export interface LoyaltyAccount {
  email: string;
  /** Available to contribute. */
  points: number;
  earned: number;
  contributed: number;
}

export interface RewardsState {
  rewards: Reward[];
  account: LoyaltyAccount;
}

let devLoyalty: { balance: number; rewards: Reward[] } | null = null;

function devLoyaltyState() {
  devLoyalty ??= {
    balance: 12,
    rewards: [
      {
        id: "grinder",
        name: "Better grinder",
        description: "Burrs that don't squeak.",
        points_required: 50,
        contributed: 18,
        remaining: 32,
        funded: false,
        funded_at: "",
        contributors: [
          { email: "grace@example.com", points: 10 },
          { email: "ada@example.com", points: 8 },
        ],
      },
      {
        id: "oat-milk",
        name: "Oat milk",
        description: "",
        points_required: 20,
        contributed: 20,
        remaining: 0,
        funded: true,
        funded_at: new Date().toISOString(),
        contributors: [{ email: "grace@example.com", points: 20 }],
      },
    ],
  };
  return devLoyalty;
}

function devRewardsState(email: string): RewardsState {
  const s = devLoyaltyState();
  return {
    rewards: structuredClone(s.rewards),
    account: {
      email,
      points: s.balance,
      earned: 30,
      contributed: 30 - s.balance,
    },
  };
}

/**
 * The signed-in Viam user's email, read from their access token: the identity
 * the rewards page shows and spends. User tokens carry it as `email`, or under
 * `rpc_auth_md` where viam-server's own auth layer reads it; failing both, the
 * token's subject (the user ID) is looked up among the members of the user's
 * organizations.
 *
 * The CRM trusts the email it is sent, so this only decides whose points the
 * page acts on; it is not access control.
 */
export async function getCurrentUserEmail(
  conn: ViamConnection,
): Promise<string> {
  if (isDevMode()) return "dev@example.com";

  const sdk = await loadSDK();
  const raw = sdk.Cookies.get("userToken");
  if (!raw) throw new Error('No "userToken" cookie found');
  const { access_token } = JSON.parse(raw) as { access_token: string };
  const claims = decodeJwtPayload(access_token);

  const authMd = claims.rpc_auth_md as Record<string, unknown> | undefined;
  for (const email of [claims.email, authMd?.email]) {
    if (typeof email === "string" && email) return email.toLowerCase();
  }

  const userId = typeof claims.sub === "string" ? claims.sub : "";
  if (!userId) throw new Error("access token carries neither email nor sub");
  for (const org of await conn.viamClient.appClient.listOrganizations()) {
    const { members } = await conn.viamClient.appClient.listOrganizationMembers(
      org.id,
    );
    const me = members.find((m) => m.userId === userId);
    if (me?.emails[0]) return me.emails[0].toLowerCase();
  }
  throw new Error(
    "could not find your email among your organizations' members",
  );
}

/** Decodes a JWT's claims without verifying it; the browser has no key to. */
function decodeJwtPayload(token: string): Record<string, unknown> {
  const payload = token.split(".")[1];
  if (!payload) throw new Error("access token is not a JWT");
  const b64 = payload.replace(/-/g, "+").replace(/_/g, "/");
  const padded = b64.padEnd(b64.length + ((4 - (b64.length % 4)) % 4), "=");
  return JSON.parse(atob(padded));
}

/** Every reward's progress, plus the given customer's account. */
export async function getRewards(
  conn: ViamConnection,
  email: string,
): Promise<RewardsState> {
  if (isDevMode()) return devRewardsState(email);
  return doCommand(conn, CRM_SERVICE_NAME, { get_rewards: { email } });
}

/**
 * Put a customer's points toward a reward. The backend takes only what the
 * reward still needs, so `contributed` in the result can be less than
 * `points`.
 */
export async function contributePoints(
  conn: ViamConnection,
  email: string,
  rewardId: string,
  points: number,
): Promise<{
  contributed: number;
  account: LoyaltyAccount;
  reward: Reward;
  funded: boolean;
}> {
  if (isDevMode()) {
    const s = devLoyaltyState();
    const r = s.rewards.find((x) => x.id === rewardId);
    if (!r) throw new Error(`unknown reward "${rewardId}"`);
    if (r.funded) throw new Error("reward is already fully funded");
    if (points > s.balance) throw new Error("not enough points");
    const applied = Math.min(points, r.remaining);
    s.balance -= applied;
    r.contributed += applied;
    r.remaining -= applied;
    r.funded = r.remaining === 0;
    if (r.funded) r.funded_at = new Date().toISOString();
    const mine = r.contributors.find((c) => c.email === email);
    if (mine) mine.points += applied;
    else r.contributors.push({ email, points: applied });
    r.contributors.sort((a, b) => b.points - a.points);
    const state = devRewardsState(email);
    return {
      contributed: applied,
      account: state.account,
      reward: state.rewards.find((x) => x.id === rewardId)!,
      funded: r.funded,
    };
  }
  return doCommand(conn, CRM_SERVICE_NAME, {
    contribute_points: { email, reward_id: rewardId, points },
  });
}

// --- Live frame poses ---

/**
 * Where the machine currently believes the named frame is, in world
 * coordinates — the same reading as `viam robot part motion get-pose`. The
 * calibration view polls this so an operator can jog the arm and copy the
 * result straight into a pose, instead of transcribing it from the CLI.
 */
export async function getFramePose(
  conn: ViamConnection,
  frame: string,
): Promise<PoseValue> {
  if (isDevMode()) return devFramePose(frame);

  const pif = await withTimeout(
    conn.robotClient.getPose(frame, "world", []),
    MACHINE_CALL_TIMEOUT_MS,
    `getPose ${frame}`,
  );
  const p = pif.pose;
  if (!p) throw new Error(`no pose returned for ${frame}`);
  // Rounded at the source so the page can serialize once and use that single
  // string for both the on-screen preview and the clipboard — a reading shown
  // at one precision and copied at another is the bug this view exists to stop.
  return round({
    x: p.x,
    y: p.y,
    z: p.z,
    o_x: p.oX,
    o_y: p.oY,
    o_z: p.oZ,
    theta: p.theta,
  });
}

const POSE_DECIMALS = 4;

function round(pose: PoseValue): PoseValue {
  return Object.fromEntries(
    Object.entries(pose).map(([k, v]) => [k, Number(v.toFixed(POSE_DECIMALS))]),
  ) as unknown as PoseValue;
}

// A slowly drifting pose, so dev mode shows the reading is live rather than a
// frozen constant.
function devFramePose(frame: string): PoseValue {
  const seed = [...frame].reduce((n, c) => n + c.charCodeAt(0), 0);
  const drift = Math.sin(Date.now() / 2000 + seed) * 5;
  return round({
    x: 400 + seed / 10 + drift,
    y: -120 + drift * 2,
    z: 210 + drift,
    o_x: 0.67,
    o_y: -0.74,
    o_z: 0.03,
    theta: -180,
  });
}

export interface CameraSource {
  /** Stable id for this browser; the component's lease is keyed on it. */
  sourceId: string;
  /** The component's `source_token`, if it has one. */
  token?: string;
}

function sourceFields({
  sourceId,
  token,
}: CameraSource): Record<string, string> {
  return token === undefined
    ? { source_id: sourceId }
    : { source_id: sourceId, token };
}

/**
 * Push one JPEG frame to a `viam:beanjamin:ipad-camera` component, which serves
 * the latest frame as an ordinary camera. `jpegBase64` is the bare base64 body
 * (no `data:` prefix). Dev mode drops the frame so the kiosk can run the
 * camera hook without a machine.
 */
export async function pushCameraFrame(
  conn: ViamConnection,
  cameraName: string,
  jpegBase64: string,
  source: CameraSource,
): Promise<void> {
  if (isDevMode()) return;

  const sdk = await loadSDK();
  const cam = new sdk.CameraClient(conn.robotClient, cameraName);
  await cam.doCommand({ push_frame: jpegBase64, ...sourceFields(source) });
}

/**
 * Takes or keeps the component's lease without sending a frame. A browser that
 * gave way to another source calls this to find out when it can take over
 * again, without opening its camera to find out.
 */
export async function claimCamera(
  conn: ViamConnection,
  cameraName: string,
  source: CameraSource,
): Promise<void> {
  if (isDevMode()) return;

  const sdk = await loadSDK();
  const cam = new sdk.CameraClient(conn.robotClient, cameraName);
  await cam.doCommand({ claim: true, ...sourceFields(source) });
}
