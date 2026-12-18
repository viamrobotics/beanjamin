"use client";

import { useState, useEffect, useCallback, useRef } from "react";
import { useSearchParams } from "next/navigation";
import Image from "next/image";
import Link from "next/link";
import {
  DRINKS,
  REGULAR_BEANS,
  beanOptionsOf,
  brewsCoffee,
  hasMilkChoice,
  hasSpiceChoice,
  spokenOrder,
  splitDrink,
  unavailableDrinksOf,
  type DrinkChoice,
} from "./order/drinks";
import { ChooseDrink } from "./order/choose-drink";
import { waitTimeLabel } from "./order/wait-time";
import { DrinkName } from "./order/drink-name";
import { EnterName } from "./order/enter-name";
import dynamic from "next/dynamic";
const FaceRegister = dynamic(
  () =>
    import("./order/face-register").then((m) => ({ default: m.FaceRegister })),
  { ssr: false },
);
import { OrderConfirmation } from "./order/order-confirmation";
import { Profile } from "./order/profile";
import { NotMe } from "./order/not-me";
import { dismiss, noDismissals, observe } from "./order/dismissals";
import { ReportIssue } from "./order/report-issue";
import { Refills } from "./order/refills";
import { OrderTracker } from "./order/order-tracker";
import { CamFeed } from "./order/cam-feed";
import {
  getMachineMetadataKey,
  getMachineName,
  prepareOrder,
  getUsualOrders,
  type UsualOrder,
  identifyCustomer,
  reportMisidentification,
  resolveMisidentification,
  getQueue,
  type Fulfillment,
} from "./lib/viamClient";
import { useViamConnection } from "./lib/useViamConnection";
import { useRefillCounters } from "./lib/useRefillCounters";
import { misspellName } from "./lib/misspell";

type Usual = DrinkChoice & { fulfillment: Fulfillment };

function toUsuals(found: UsualOrder[]): Usual[] {
  return found.map((u) => ({
    ...splitDrink(u.drink, u.beans),
    fulfillment: u.fulfillment,
  }));
}

type Step =
  | "welcome"
  | "drink"
  | "name"
  | "face-register"
  | "confirmation"
  | "profile"
  | "report"
  | "refills"
  | "not-me";

type TrackerMode = "hidden" | "auto" | "manual";

const TRACKER_PANEL_WIDTH = "w-[min(560px,45vw)]";

const DEFAULT_IDENTIFY_INTERVAL_MS = 1000;
const MIN_IDENTIFY_INTERVAL_MS = 250;
const DEFAULT_CLEAR_AFTER_SEC = 2;

const LOST_CONNECTION_MSG =
  "Lost connection to the machine. Please wait for it to reconnect and try again.";

export function Kiosk() {
  const searchParams = useSearchParams();
  const partId = searchParams.get("partId") ?? "";
  const kioskMode = searchParams.get("kiosk") === "1";
  const prefillName = searchParams.get("name") ?? "";
  const prefillEmail = searchParams.get("email") ?? "";
  const clearAfterParam = Number(searchParams.get("clearAfterSec"));
  const clearAfterSec =
    clearAfterParam > 0 ? clearAfterParam : DEFAULT_CLEAR_AFTER_SEC;
  const intervalParam = Number(searchParams.get("identifyIntervalMs"));
  const identifyIntervalMs =
    intervalParam > 0
      ? Math.max(intervalParam, MIN_IDENTIFY_INTERVAL_MS)
      : DEFAULT_IDENTIFY_INTERVAL_MS;
  const missesToClear = Math.max(
    1,
    Math.ceil((clearAfterSec * 1000) / identifyIntervalMs),
  );

  // iOS Safari doesn't shrink the layout viewport (dvh/vh) when the on-screen
  // keyboard opens — only the visual viewport. Mirror visualViewport.height into
  // --app-height so the full-height wrappers track the keyboard and centered
  // content lifts above it. Falls back to 100dvh when unavailable (SSR/no JS).
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const apply = () =>
      document.documentElement.style.setProperty(
        "--app-height",
        `${vv.height}px`,
      );
    apply();
    vv.addEventListener("resize", apply);
    vv.addEventListener("scroll", apply);
    return () => {
      vv.removeEventListener("resize", apply);
      vv.removeEventListener("scroll", apply);
    };
  }, []);

  const [step, setStep] = useState<Step>("welcome");
  const [name, setName] = useState(prefillName);
  const [email, setEmail] = useState(prefillEmail);
  const [unavailableDrinks, setUnavailableDrinks] = useState<readonly string[]>(
    unavailableDrinksOf({}),
  );
  const [selectedDrink, setSelectedDrink] = useState<string | null>(null);
  const drinkScreenPick =
    selectedDrink && !unavailableDrinks.includes(selectedDrink)
      ? selectedDrink
      : null;
  const [selectedBeans, setSelectedBeans] = useState(REGULAR_BEANS);
  const [beanOptions, setBeanOptions] = useState<string[]>([REGULAR_BEANS]);
  const chosenBeans = beanOptions.includes(selectedBeans)
    ? selectedBeans
    : REGULAR_BEANS;
  const [fulfillment, setFulfillment] = useState<Fulfillment>("pickup");
  const [milkOptions, setMilkOptions] = useState<string[]>([]);
  const [milk, setMilk] = useState("");
  const chosenMilk = milkOptions.includes(milk) ? milk : (milkOptions[0] ?? "");
  const [expectedWaitSec, setExpectedWaitSec] = useState<number | undefined>();
  const waitLabel = waitTimeLabel(expectedWaitSec);
  const [spiceOptions, setSpiceOptions] = useState<string[]>([]);
  const [spice, setSpice] = useState("");
  const [issueReportsAvailable, setIssueReportsAvailable] = useState(false);
  const chosenSpice = spiceOptions.includes(spice) ? spice : "";
  const [misspelled, setMisspelled] = useState("");
  const [loading, setLoading] = useState(false);
  const [welcomeBack, setWelcomeBack] = useState<string | null>(null);
  const [welcomeConfidence, setWelcomeConfidence] = useState<
    number | undefined
  >();
  const dismissalsRef = useRef(noDismissals());
  const reportIdRef = useRef<string | null>(null);
  // Bumped whenever a "Not me" visit ends, so a report reply that arrives late
  // isn't kept for whoever comes next.
  const reportVisitRef = useRef(0);
  const [faceStepEmail, setFaceStepEmail] = useState<string | null>(null);
  const [usuals, setUsuals] = useState<Usual[]>([]);
  const orderableUsuals = usuals.filter(
    (u) =>
      (DRINKS.find((d) => d.id === u.drink)?.available ?? true) &&
      !unavailableDrinks.includes(u.drink) &&
      beanOptions.includes(u.beans),
  );
  const [machineName, setMachineName] = useState<string | null>(null);
  const [camName, setCamName] = useState<string | undefined>(undefined);
  const [trackerMode, setTrackerMode] = useState<TrackerMode>("hidden");

  const {
    conn: viamConn,
    connected,
    error: connectionError,
  } = useViamConnection(partId);
  const [appError, setAppError] = useState<string | null>(null);
  const refills = useRefillCounters(viamConn, connected);
  const refillsDue =
    refills.counters?.filter((c) => c.state === "due").length ?? 0;
  const refillsNear =
    refills.counters?.filter((c) => c.state === "near").length ?? 0;
  const viamError = connectionError ?? appError;

  useEffect(() => {
    if (viamError) setMachineName((m) => m ?? "Beanjamin");
  }, [viamError]);

  useEffect(() => {
    if (!connected || !viamConn) return;
    let cancelled = false;
    (async () => {
      try {
        const name = await getMachineName(viamConn);
        if (!cancelled) setMachineName(name || "Beanjamin");
      } catch (err) {
        console.log("[app] failed to fetch machine name:", err);
        if (!cancelled) setMachineName("Beanjamin");
      }

      const configuredCam = await getMachineMetadataKey(viamConn, "cam_name");
      if (!cancelled && configuredCam) setCamName(configuredCam);
    })();
    return () => {
      cancelled = true;
    };
  }, [connected, viamConn]);

  useEffect(() => {
    if (!connected || !viamConn) return;
    let cancelled = false;

    const tick = async () => {
      try {
        const q = await getQueue(viamConn);
        if (cancelled) return;
        const options = beanOptionsOf(q);
        setBeanOptions((prev) =>
          prev.join() === options.join() ? prev : options,
        );
        const milks = q.milk_options ?? [];
        setMilkOptions((prev) => (prev.join() === milks.join() ? prev : milks));
        setExpectedWaitSec(q.expected_wait_sec);
        setIssueReportsAvailable(q.issue_reports_available === true);
        setUnavailableDrinks(unavailableDrinksOf(q));
        const spices = q.spice_options ?? [];
        setSpiceOptions((prev) =>
          prev.join() === spices.join() ? prev : spices,
        );
        if (q.orders.length > 0) {
          setTrackerMode((m) => (m === "hidden" ? "auto" : m));
        }
      } catch (err) {
        console.error("[app] queue visibility poll failed:", err);
      }
    };
    tick();
    const interval = setInterval(tick, 2000);

    return () => {
      cancelled = true;
      clearInterval(interval);
    };
  }, [connected, viamConn]);

  useEffect(() => {
    if (step !== "welcome" || !connected || !viamConn) return;
    if (prefillEmail.trim()) return;
    let cancelled = false;
    let greeted: string | null = null;
    let misses = 0;
    (async () => {
      while (!cancelled) {
        try {
          const id = await identifyCustomer(viamConn);
          if (cancelled) return;
          const o = observe(
            dismissalsRef.current,
            id,
            Date.now(),
            missesToClear,
          );
          dismissalsRef.current = o.dismissals;
          if (o.suppressed) {
            // Someone said "Not me" to this match and is still here.
          } else if (id.identified && id.name) {
            misses = 0;
            if (greeted !== id.name) {
              greeted = id.name;
              setName(id.name);
              setEmail(id.email ?? "");
              setWelcomeBack(id.name);
              setWelcomeConfidence(id.confidence);
              setUsuals([]);
              console.log("[app] welcome back:", id.name);
              const who = id.name;
              getUsualOrders(viamConn, id.email ?? "")
                .then((found) => {
                  if (!cancelled && greeted === who) setUsuals(toUsuals(found));
                })
                .catch((err) =>
                  console.log("[app] usuals lookup skipped:", err),
                );
            }
          } else if (greeted && ++misses >= missesToClear) {
            console.log("[app] customer left, clearing greeting");
            greeted = null;
            misses = 0;
            setName(prefillName);
            setEmail(prefillEmail);
            setWelcomeBack(null);
            setWelcomeConfidence(undefined);
            setUsuals([]);
          }
        } catch (err) {
          console.log("[app] identify skipped:", err);
        }
        await new Promise((resolve) => setTimeout(resolve, identifyIntervalMs));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [
    step,
    connected,
    viamConn,
    prefillName,
    prefillEmail,
    identifyIntervalMs,
    missesToClear,
  ]);

  useEffect(() => {
    if (step !== "welcome" || !connected || !viamConn) return;
    if (!prefillEmail.trim()) return;
    let cancelled = false;
    getUsualOrders(viamConn, prefillEmail.trim())
      .then((found) => {
        if (!cancelled) setUsuals(toUsuals(found));
      })
      .catch((err) => console.log("[app] usuals lookup skipped:", err));
    return () => {
      cancelled = true;
    };
  }, [step, connected, viamConn, prefillEmail]);

  function handleDrinkNext() {
    if (!drinkScreenPick) return;
    setStep("name");
  }

  async function placeOrder(
    misspelledName: string,
    drink = selectedDrink,
    beans = chosenBeans,
    fulfillmentOverride?: Fulfillment,
  ): Promise<void> {
    console.log("[app] placing order for:", misspelledName);
    setMisspelled(misspelledName);
    setAppError(null);

    const rewindToNameAfterFailure = () => {
      if (step === "face-register") setFaceStepEmail(email.trim());
      setStep("name");
    };

    if (!connected || !viamConn) {
      setAppError(LOST_CONNECTION_MSG);
      rewindToNameAfterFailure();
      return;
    }

    try {
      await prepareOrder(viamConn, {
        drink: drink!,
        beans: brewsCoffee(drink!) ? beans : REGULAR_BEANS,
        drinkLabel: spokenOrder(drink!, beans, chosenMilk, chosenSpice),
        customerName: name.trim(),
        modifiedName: misspelledName,
        customerEmail: email.trim(),
        pronunciation: undefined,
        fulfillment: fulfillmentOverride ?? fulfillment,
        ...(hasMilkChoice(drink!) && chosenMilk && { milk: chosenMilk }),
        ...(hasSpiceChoice(drink!) && chosenSpice && { spice: chosenSpice }),
      });
      setStep("confirmation");
      setTrackerMode("auto");
    } catch (err) {
      console.error("prepare_order failed:", err);
      const msg = err instanceof Error ? err.message : String(err);
      setAppError(`Could not place order: ${msg}`);
      rewindToNameAfterFailure();
    }
  }

  async function orderUsual(usual: Usual) {
    if (loading) return;
    if (!name.trim()) {
      setSelectedDrink(usual.drink);
      setSelectedBeans(usual.beans);
      setFulfillment(usual.fulfillment);
      setStep("name");
      return;
    }
    setLoading(true);
    setSelectedDrink(usual.drink);
    setSelectedBeans(usual.beans);
    setFulfillment(usual.fulfillment);
    try {
      await placeOrder(
        misspellName(name.trim()) || name,
        usual.drink,
        usual.beans,
        usual.fulfillment,
      );
    } finally {
      setLoading(false);
    }
  }

  async function handleSubmit() {
    if (!name.trim() || !selectedDrink) return;
    if (fulfillment === "delivery" && !email.trim()) {
      setAppError(
        "Delivery orders need an email so we know who to deliver to.",
      );
      return;
    }
    setLoading(true);

    try {
      const misspelledName = misspellName(name.trim()) || name;
      setMisspelled(misspelledName);

      const fromLink = !!prefillEmail.trim();
      const faceStepDone = faceStepEmail === email.trim();
      console.log("[app] handleSubmit:", {
        email: email.trim(),
        welcomeBack,
        faceStepDone,
        fromLink,
        name,
      });
      if (email.trim() && !welcomeBack && !faceStepDone && !fromLink) {
        console.log("[app] routing to face-register");
        setStep("face-register");
      } else {
        console.log(
          "[app] skipping face-register:",
          !email.trim()
            ? "no email"
            : fromLink
              ? "personal link"
              : faceStepDone
                ? "face step already done"
                : "returning customer",
        );
        await placeOrder(misspelledName);
      }
    } catch (err) {
      console.error("Order submit error:", err);
      await placeOrder(name);
    } finally {
      setLoading(false);
    }
  }

  function leaveProfile() {
    forgetReport();
    setStep("welcome");
    setName(prefillName);
    setEmail(prefillEmail);
    setWelcomeBack(null);
    setWelcomeConfidence(undefined);
    setFaceStepEmail(null);
    setUsuals([]);
  }

  // The welcome card (or the profile page) greeted the wrong person and they
  // said "Not me": record it, stop greeting that match while they stay, and
  // forget the greeting. The step is the caller's to choose.
  function handleNotMe() {
    const matched = email.trim();
    if (viamConn && matched) {
      const visit = reportVisitRef.current;
      reportMisidentification(viamConn, matched, welcomeConfidence)
        .then((r) => {
          if (reportVisitRef.current === visit) reportIdRef.current = r.id;
        })
        .catch((err) =>
          console.log("[app] misidentification report skipped:", err),
        );
    }
    if (matched) {
      dismissalsRef.current = dismiss(dismissalsRef.current, matched, Date.now());
    }
    setName(prefillName);
    setEmail(prefillEmail);
    setWelcomeBack(null);
    setWelcomeConfidence(undefined);
    setFaceStepEmail(null);
    setUsuals([]);
  }

  // The visit that said "Not me" is over, so no later email belongs to it.
  function forgetReport() {
    reportVisitRef.current += 1;
    reportIdRef.current = null;
  }

  // Someone who said "Not me" has told us who they really are.
  function confirmActualEmail(actual: string) {
    const id = reportIdRef.current;
    if (!id || !viamConn) return;
    reportIdRef.current = null;
    resolveMisidentification(viamConn, id, actual).catch((err) =>
      console.log("[app] misidentification resolve skipped:", err),
    );
  }

  function startOrder() {
    setSelectedDrink(null);
    setSelectedBeans(REGULAR_BEANS);
    setFulfillment("pickup");
    setMilk("");
    setSpice("");
    setStep("drink");
  }

  function leaveReport() {
    setStep("welcome");
  }

  function handleConfirmationDismiss() {
    forgetReport();
    setStep("welcome");
    setName(prefillName);
    setEmail(prefillEmail);
    setSelectedDrink(null);
    setSelectedBeans(REGULAR_BEANS);
    setFulfillment("pickup");
    setMilk("");
    setSpice("");
    setWelcomeBack(null);
    setWelcomeConfidence(undefined);
    setFaceStepEmail(null);
    setUsuals([]);
    setAppError(null);
  }

  function handleTrackerEmpty() {
    setTrackerMode("hidden");
  }

  const handleTrackerClose = useCallback(async () => {
    if (!viamConn) {
      setTrackerMode("hidden");
      return;
    }
    try {
      const q = await getQueue(viamConn);
      setTrackerMode(q.orders.length > 0 ? "auto" : "hidden");
    } catch {
      setTrackerMode("hidden");
    }
  }, [viamConn]);

  useEffect(() => {
    if (trackerMode !== "manual") return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") handleTrackerClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [trackerMode, handleTrackerClose]);

  function renderStep() {
    if (step === "refills") {
      return (
        <Refills
          counters={refills.counters}
          error={refills.error}
          connected={connected}
          onRefill={refills.refill}
          onBack={() => setStep("welcome")}
        />
      );
    }

    if (step === "report") {
      return (
        <ReportIssue
          viamConn={viamConn}
          connected={connected}
          onBack={leaveReport}
        />
      );
    }

    if (step === "not-me") {
      return (
        <NotMe
          onTeach={() => setStep("profile")}
          onJustOrder={startOrder}
          onBack={() => {
            forgetReport();
            setStep("welcome");
          }}
        />
      );
    }

    if (step === "profile") {
      return (
        <Profile
          viamConn={viamConn}
          connected={connected}
          recognizedName={welcomeBack}
          recognizedEmail={email}
          onBack={leaveProfile}
          onNotMe={handleNotMe}
          onEmailConfirmed={confirmActualEmail}
        />
      );
    }

    if (step === "face-register") {
      return (
        <FaceRegister
          name={name}
          email={email.trim()}
          viamConn={viamConn}
          onBack={() => setStep("name")}
          onComplete={() => placeOrder(misspelled)}
          onSkip={() => placeOrder(misspelled)}
        />
      );
    }

    if (step === "confirmation") {
      return (
        <OrderConfirmation
          misspelled={misspelled}
          actualName={name}
          drink={selectedDrink ?? ""}
          beans={chosenBeans}
          milk={chosenMilk}
          spice={hasSpiceChoice(selectedDrink ?? "") ? chosenSpice : ""}
          onDismiss={handleConfirmationDismiss}
          showBack={!kioskMode}
        />
      );
    }

    if (step === "name") {
      return (
        <EnterName
          name={name}
          email={email}
          emailRequired={fulfillment === "delivery"}
          loading={loading}
          connected={connected}
          error={appError}
          onNameChange={(n) => {
            setName(n);
            if (appError) setAppError(null);
          }}
          onEmailChange={(e) => {
            setEmail(e);
            if (appError) setAppError(null);
          }}
          onBack={() => setStep("drink")}
          onSubmit={handleSubmit}
        />
      );
    }

    if (step === "drink") {
      return (
        <ChooseDrink
          selectedDrink={drinkScreenPick}
          beanOptions={beanOptions}
          selectedBeans={chosenBeans}
          fulfillment={fulfillment}
          milk={chosenMilk}
          milkOptions={milkOptions}
          waitLabel={waitLabel}
          unavailableDrinks={unavailableDrinks}
          spice={chosenSpice}
          spiceOptions={spiceOptions}
          connected={connected}
          onSelect={setSelectedDrink}
          onBeansChange={setSelectedBeans}
          onFulfillmentChange={setFulfillment}
          onMilkChange={setMilk}
          onSpiceChange={setSpice}
          onBack={() => setStep("welcome")}
          onNext={handleDrinkNext}
        />
      );
    }

    return (
      <main className="relative h-full bg-white flex flex-col items-center justify-center p-8 font-sans">
        {!kioskMode && (
          <Link
            href="/"
            className="absolute top-4 left-4 text-sm text-neutral-500 hover:text-neutral-900 transition-colors"
          >
            ← Back to Fleet Dashboard
          </Link>
        )}
        {!prefillEmail.trim() && (
          <button
            type="button"
            onClick={() => {
              forgetReport();
              setStep("profile");
            }}
            disabled={!connected}
            aria-label="Edit my profile"
            title="Edit my profile"
            className="anim-in absolute bottom-6 left-6 h-11 w-11 rounded-full border border-neutral-200 bg-white text-neutral-900 transition-colors hover:bg-neutral-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-400 disabled:text-neutral-300 disabled:hover:bg-white disabled:cursor-not-allowed"
            style={{ animationDelay: "1400ms" }}
          >
            <svg
              aria-hidden="true"
              viewBox="0 0 24 24"
              className="mx-auto h-5 w-5"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
            >
              <circle cx="12" cy="8" r="4" />
              <path d="M4 21v-1a6 6 0 0 1 6-6h4a6 6 0 0 1 6 6v1" />
            </svg>
          </button>
        )}
        {refills.counters && (
          <button
            type="button"
            onClick={() => setStep("refills")}
            disabled={!connected}
            aria-label={`Refills: ${refillsDue} to refill now, ${refillsNear} running low`}
            className="anim-in absolute top-4 right-4 flex items-center gap-2 h-11 px-4 rounded-full border border-neutral-200 bg-white text-sm text-neutral-700 transition-colors hover:bg-neutral-50 hover:text-neutral-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-400 disabled:text-neutral-300 disabled:hover:bg-white disabled:cursor-not-allowed"
            style={{ animationDelay: "1400ms" }}
          >
            <svg
              aria-hidden="true"
              viewBox="0 0 24 24"
              className="h-4 w-4"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
            >
              <path d="M12 3s-6 6.5-6 11a6 6 0 0 0 12 0c0-4.5-6-11-6-11z" />
            </svg>
            Refills
            {(refillsDue > 0 || refillsNear > 0) && (
              <span
                aria-hidden="true"
                className="absolute -top-2 -right-2 flex gap-1"
              >
                {refillsDue > 0 && (
                  <span className="min-w-5 h-5 px-1.5 rounded-full bg-red-500 text-white text-xs font-semibold leading-5 text-center tabular-nums">
                    {refillsDue}
                  </span>
                )}
                {refillsNear > 0 && (
                  <span className="min-w-5 h-5 px-1.5 rounded-full bg-amber-500 text-white text-xs font-semibold leading-5 text-center tabular-nums">
                    {refillsNear}
                  </span>
                )}
              </span>
            )}
          </button>
        )}
        {issueReportsAvailable && (
          <button
            type="button"
            onClick={() => setStep("report")}
            disabled={!connected}
            className="anim-in absolute bottom-6 right-6 flex items-center gap-2 h-11 px-4 rounded-full border border-neutral-200 bg-white text-sm text-neutral-700 transition-colors hover:bg-neutral-50 hover:text-neutral-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-400 disabled:text-neutral-300 disabled:hover:bg-white disabled:cursor-not-allowed"
            style={{ animationDelay: "1400ms" }}
          >
            <svg
              aria-hidden="true"
              viewBox="0 0 24 24"
              className="h-4 w-4"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
            >
              <path d="M4 22V4a1 1 0 0 1 1-1h12l-2 5 2 5H5" />
            </svg>
            Report a problem
          </button>
        )}
        <Image
          src="/beans.png"
          alt="coffee beans"
          width={280}
          height={280}
          priority
          className="anim-pop w-[min(280px,40vw)] h-auto mb-6"
        />

        <h1
          className={`anim-in-hero text-3xl sm:text-4xl font-mono font-bold text-neutral-900 mb-4 text-center break-words max-w-full ${machineName ? "" : "invisible"}`}
          style={{ animationDelay: "500ms" }}
        >
          Hi, I&apos;m {machineName ?? "Beanjamin"}
        </h1>
        <p
          className="anim-in-hero text-neutral-500 text-center mb-10 text-lg"
          style={{ animationDelay: "800ms" }}
        >
          Freshly brewed coffee, questionable spelling
        </p>
        {waitLabel && (
          <p
            className="anim-in-hero -mt-6 mb-10 text-sm font-mono font-semibold uppercase tracking-wider text-neutral-500 text-center"
            style={{ animationDelay: "900ms" }}
            aria-live="polite"
          >
            {waitLabel}
          </p>
        )}

        {welcomeBack && (
          <div
            className="anim-in-hero w-full max-w-sm bg-neutral-50 border-2 border-neutral-200 rounded-2xl px-6 py-5 text-center mb-8"
            style={{ animationDelay: "1000ms" }}
          >
            <p className="text-2xl font-semibold text-neutral-900">
              Welcome back, {welcomeBack}! 👋
            </p>
            <p className="text-neutral-500 text-sm mt-1">
              {
                [
                  "Nice to see you again ☕",
                  "Couldn't stay away, huh? ☕",
                  "Back so soon? We're flattered ☕",
                  "Oh look who it is! Your usual? 👀",
                  "At this point, we should charge rent 💅",
                ][Math.floor(Math.random() * 5)]
              }
            </p>
            {!prefillEmail.trim() && (
              <button
                type="button"
                onClick={() => {
                  handleNotMe();
                  setStep("not-me");
                }}
                className="mt-3 text-sm text-neutral-500 underline underline-offset-4 hover:text-neutral-900 transition-colors"
              >
                Not {welcomeBack}?
              </button>
            )}
          </div>
        )}

        {(welcomeBack || prefillEmail.trim()) && orderableUsuals.length > 0 && (
          <div className="w-full max-w-sm mb-4 flex flex-col gap-2">
            {orderableUsuals.length > 1 && (
              <p
                className="anim-in-hero text-sm text-neutral-500 text-center"
                style={{ animationDelay: "1200ms" }}
              >
                Your usuals
              </p>
            )}
            {orderableUsuals.map((u, i) => (
              <button
                key={`${u.drink}-${u.beans}-${u.fulfillment}`}
                onClick={() => orderUsual(u)}
                disabled={!connected || loading}
                className="anim-in-hero press w-full px-6 py-4 text-lg font-medium bg-white text-neutral-900 border-2 border-neutral-900 rounded-full transition-colors hover:bg-neutral-100 disabled:opacity-50 disabled:cursor-not-allowed"
                style={{ animationDelay: `${1200 + i * 100}ms` }}
              >
                {orderableUsuals.length === 1 ? "Your usual: " : ""}
                <DrinkName drink={u.drink} beans={u.beans} /> &middot;{" "}
                {u.fulfillment === "delivery" ? "Delivery" : "Pickup"}
              </button>
            ))}
          </div>
        )}

        {viamError && (
          <p className="text-red-500 text-sm text-center mb-4 max-w-md">
            {viamError}
          </p>
        )}

        {!connected && !viamError && (
          <p className="text-neutral-500 text-sm text-center mb-4">
            Connecting to the machine…
          </p>
        )}

        <button
          onClick={startOrder}
          disabled={!connected}
          className="anim-in-hero press px-12 sm:px-20 py-4 text-lg font-medium whitespace-nowrap bg-neutral-900 text-white rounded-full transition-colors hover:bg-neutral-800 disabled:bg-neutral-300 disabled:cursor-not-allowed disabled:hover:bg-neutral-300"
          style={{ animationDelay: welcomeBack ? "1400ms" : "1200ms" }}
        >
          Place an order
        </button>

        {trackerMode === "hidden" && (
          <button
            onClick={() => setTrackerMode("manual")}
            disabled={!connected}
            className="anim-in-hero mt-6 text-sm font-mono text-neutral-400 uppercase tracking-widest hover:text-neutral-600 transition-colors disabled:text-neutral-300 disabled:cursor-not-allowed disabled:hover:text-neutral-300"
            style={{ animationDelay: welcomeBack ? "1600ms" : "1400ms" }}
          >
            View queue
          </button>
        )}
      </main>
    );
  }

  if (trackerMode === "manual") {
    return (
      <div className="flex h-[var(--app-height,100dvh)]">
        <div className="flex-1 min-w-0 h-full bg-neutral-900">
          <CamFeed viamConn={viamConn} cameraName={camName} fill />
        </div>
        <div
          className={`${TRACKER_PANEL_WIDTH} shrink-0 border-l border-neutral-200`}
        >
          <OrderTracker
            viamConn={viamConn}
            onEmpty={handleTrackerEmpty}
            persistent
            onClose={handleTrackerClose}
          />
        </div>
      </div>
    );
  }

  return (
    <div className="flex h-[var(--app-height,100dvh)]">
      <div className="flex-1 min-w-0 relative transition-all duration-500">
        {renderStep()}
      </div>

      {trackerMode === "auto" && (
        <div
          className={`${TRACKER_PANEL_WIDTH} shrink-0 border-l border-neutral-200 flex flex-col`}
        >
          <CamFeed
            viamConn={viamConn}
            cameraName={camName}
            onExpand={() => setTrackerMode("manual")}
          />
          <div className="flex-1 min-h-0">
            <OrderTracker viamConn={viamConn} onEmpty={handleTrackerEmpty} />
          </div>
        </div>
      )}
    </div>
  );
}
