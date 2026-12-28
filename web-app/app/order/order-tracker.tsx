"use client";

import {
  useEffect,
  useEffectEvent,
  useState,
  useRef,
  useCallback,
  type ReactNode,
  type PointerEvent as ReactPointerEvent,
} from "react";
import {
  getQueue,
  cancelOrder,
  type ViamConnection,
  type QueueOrder,
} from "../lib/viamClient";
import { orderLabel } from "./drinks";
import { DrinkName } from "./drink-name";
import {
  endedWithoutDrink,
  isBeingMade,
  isCompleted,
  isReadyDuringCleanup,
} from "./order-state";

const READY_LABEL = "Ready to pick up";
const DONE_LABEL = "Ready!";
const FAILED_LABEL = "Sorry, this one didn't work out";
const CANCELLED_LABEL = "Cancelled";
const QUEUED_LABEL = "Making...";

const GREEN_CARD_CLASSES =
  "anim-slide-in rounded-2xl bg-white border-2 border-emerald-300 px-5 py-4";
const RED_CARD_CLASSES =
  "anim-slide-in rounded-2xl bg-white border-2 border-red-300 px-5 py-4";
const NORMAL_CARD_CLASSES =
  "anim-slide-in rounded-2xl bg-white border border-neutral-200 px-5 py-4";

const CANCEL_PANE_WIDTH = 104;
const SNAP_THRESHOLD = CANCEL_PANE_WIDTH / 2;
const DRAG_SLOP = 6;

const ERROR_DISMISS_MS = 4000;
const CANCEL_HIDE_MS = 3000;

function isCancellable(
  order: QueueOrder,
  index: number,
  firstPendingIdx: number,
): boolean {
  if (order.cancellable !== undefined) return order.cancellable;
  return !isCompleted(order) && index !== firstPendingIdx;
}

function cancelErrorMessage(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err);
  if (raw.includes("already being made")) {
    return "Too late — that one's already being made.";
  }
  if (raw.includes("already been made")) {
    return "That drink is already done.";
  }
  if (raw.includes("no such order")) {
    return "That order has already left the queue.";
  }
  return "Couldn't cancel that order. Try again.";
}

interface OrderTrackerProps {
  viamConn: ViamConnection | null;
  onEmpty: () => void;
  // When true, stay mounted on an empty queue (and suppress onEmpty). Used by
  // the manual "View queue" takeover so it doesn't auto-dismiss.
  persistent?: boolean;
  // Optional × button in the header.
  onClose?: () => void;
}

export function OrderTracker({ viamConn, onEmpty, persistent, onClose }: OrderTrackerProps) {
  const [orders, setOrders] = useState<QueueOrder[]>([]);
  const [paused, setPaused] = useState(false);
  const [cancelling, setCancelling] = useState<Map<string, number>>(new Map());
  const [openId, setOpenId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const hasSeenOrders = useRef(false);

  const poll = useCallback(async () => {
    if (!viamConn) return;
    try {
      const q = await getQueue(viamConn);
      setOrders(q.orders);
      setPaused(q.is_paused);
      setCancelling((prev) => {
        if (prev.size === 0) return prev;
        const cutoff = Date.now() - CANCEL_HIDE_MS;
        const next = new Map([...prev].filter(([, sentAt]) => sentAt > cutoff));
        return next.size === prev.size ? prev : next;
      });
      if (q.orders.length > 0) {
        hasSeenOrders.current = true;
      }
    } catch (err) {
      console.error("[order-tracker] poll failed:", err);
    }
  }, [viamConn]);

  useEffect(() => {
    if (!viamConn) return;
    // poll() is async: setOrders runs after `await getQueue`, so it is not the
    // synchronous in-effect setState (cascading render) this rule guards against.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    poll();
    const interval = setInterval(poll, 1000);
    return () => clearInterval(interval);
  }, [viamConn, poll]);

  useEffect(() => {
    if (!error) return;
    const t = setTimeout(() => setError(null), ERROR_DISMISS_MS);
    return () => clearTimeout(t);
  }, [error]);

  const handleCancel = useCallback(
    async (order: QueueOrder) => {
      if (!viamConn) return;
      setOpenId(null);
      setCancelling((prev) => new Map(prev).set(order.id, Date.now()));
      try {
        await cancelOrder(viamConn, order.id);
        setError(null);
        await poll();
      } catch (err) {
        console.error("[order-tracker] cancel failed:", err);
        setError(cancelErrorMessage(err));
        setCancelling((prev) => {
          const next = new Map(prev);
          next.delete(order.id);
          return next;
        });
      }
    },
    [viamConn, poll],
  );

  const visible = orders.filter((o) => !cancelling.has(o.id));

  const notifyEmpty = useEffectEvent(() => onEmpty());
  useEffect(() => {
    if (persistent) return;
    if (hasSeenOrders.current && visible.length === 0) {
      notifyEmpty();
    }
  }, [visible.length, persistent]);

  if (visible.length === 0 && !persistent) return null;

  const pendingCount = visible.filter((o) => !isCompleted(o)).length;
  const firstPendingIdx = visible.findIndex((o) => !isCompleted(o));

  return (
    <div className="h-full flex flex-col bg-neutral-50 p-6">
      <div className="flex items-center justify-between mb-6">
        <h2 className="text-sm font-mono font-semibold text-neutral-400 uppercase tracking-widest">
          Orders
          <span className="ml-2 inline-flex items-center justify-center w-6 h-6 rounded-full bg-neutral-200 text-neutral-600 text-xs font-bold">
            {pendingCount}
          </span>
        </h2>
        {onClose && (
          <button
            onClick={onClose}
            aria-label="Close queue"
            className="text-neutral-400 hover:text-neutral-700 text-xl leading-none px-2"
          >
            ×
          </button>
        )}
      </div>

      {error && (
        <p
          role="status"
          className="mb-3 rounded-xl bg-red-50 border border-red-200 px-4 py-2 text-xs font-mono text-red-600"
        >
          {error}
        </p>
      )}

      {paused && (
        <p
          role="status"
          className="mb-3 rounded-xl bg-amber-50 border border-amber-200 px-4 py-2 text-xs font-mono text-amber-700"
        >
          I&apos;m paused. Waiting orders keep their place and start once
          I&apos;m back.
        </p>
      )}

      {visible.length === 0 ? (
        <div className="flex-1 flex items-center justify-center">
          <p className="text-sm font-mono text-neutral-400 uppercase tracking-widest">
            No active orders
          </p>
        </div>
      ) : (
        <div className="flex-1 overflow-y-auto space-y-3">
          {visible.map((order, i) => {
            const card = renderCard(order, i, firstPendingIdx, paused);
            if (!isCancellable(order, i, firstPendingIdx)) {
              return <div key={order.id}>{card}</div>;
            }
            return (
              <SwipeToCancel
                key={order.id}
                open={openId === order.id}
                onOpenChange={(open) => setOpenId(open ? order.id : null)}
                onCancel={() => handleCancel(order)}
                label={`Cancel ${order.customer_name || "order"}`}
              >
                {card}
              </SwipeToCancel>
            );
          })}
        </div>
      )}
    </div>
  );
}

function renderCard(
  order: QueueOrder,
  i: number,
  firstPendingIdx: number,
  paused: boolean,
): ReactNode {
  if (endedWithoutDrink(order)) {
    return (
      <OrderCard
        order={order}
        cardClass={RED_CARD_CLASSES}
        statusKind="failed"
        label={
          order.outcome === "cancelled" ? CANCELLED_LABEL : FAILED_LABEL
        }
      />
    );
  }
  if (isCompleted(order)) {
    return (
      <OrderCard
        order={order}
        cardClass={GREEN_CARD_CLASSES}
        statusKind="ready"
        label={DONE_LABEL}
      />
    );
  }
  if (isReadyDuringCleanup(order)) {
    return (
      <OrderCard
        order={order}
        cardClass={GREEN_CARD_CLASSES}
        statusKind="ready"
        label={READY_LABEL}
      />
    );
  }
  if (isBeingMade(order, i === firstPendingIdx, paused)) {
    return (
      <OrderCard
        order={order}
        cardClass={NORMAL_CARD_CLASSES}
        statusKind="making"
        label={order.raw_step || QUEUED_LABEL}
      />
    );
  }
  return (
    <OrderCard
      order={order}
      cardClass={NORMAL_CARD_CLASSES}
      statusKind="queued"
      label={`In queue · #${i - firstPendingIdx + 1}`}
    />
  );
}

interface SwipeToCancelProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCancel: () => void;
  label: string;
  children: ReactNode;
}

function SwipeToCancel({
  open,
  onOpenChange,
  onCancel,
  label,
  children,
}: SwipeToCancelProps) {
  const [dragOffset, setDragOffset] = useState<number | null>(null);
  const drag = useRef<{ x: number; from: number; claimed: boolean } | null>(null);
  const swallowClick = useRef(false);

  const offset = dragOffset ?? (open ? CANCEL_PANE_WIDTH : 0);

  const handlePointerDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    drag.current = { x: e.clientX, from: offset, claimed: false };
  };

  const handlePointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    const dx = d.x - e.clientX;
    if (!d.claimed) {
      if (Math.abs(dx) < DRAG_SLOP) return;
      d.claimed = true;
      e.currentTarget.setPointerCapture(e.pointerId);
    }
    setDragOffset(Math.min(CANCEL_PANE_WIDTH, Math.max(0, d.from + dx)));
  };

  const endDrag = () => {
    const d = drag.current;
    drag.current = null;
    setDragOffset(null);
    if (!d?.claimed) return;
    swallowClick.current = true;
    onOpenChange(offset > SNAP_THRESHOLD);
  };

  const handleClick = () => {
    if (swallowClick.current) {
      swallowClick.current = false;
      return;
    }
    if (open) onOpenChange(false);
  };

  return (
    <div className="relative overflow-hidden rounded-2xl">
      <button
        type="button"
        onClick={onCancel}
        aria-label={label}
        tabIndex={open ? 0 : -1}
        className="absolute inset-y-0 right-0 flex items-center justify-center bg-red-500 text-white text-xs font-mono font-semibold uppercase tracking-widest active:bg-red-600"
        style={{ width: CANCEL_PANE_WIDTH }}
      >
        Cancel
      </button>
      <div
        onPointerDown={handlePointerDown}
        onPointerMove={handlePointerMove}
        onPointerUp={endDrag}
        onPointerCancel={endDrag}
        onClick={handleClick}
        className="relative"
        style={{
          transform: `translateX(-${offset}px)`,
          transition:
            dragOffset === null
              ? "transform 200ms cubic-bezier(0.23, 1, 0.32, 1)"
              : "none",
          touchAction: "pan-y",
        }}
      >
        {children}
      </div>
    </div>
  );
}

interface OrderCardProps {
  order: QueueOrder;
  cardClass: string;
  statusKind: "ready" | "failed" | "making" | "queued";
  label: string;
}

function OrderCard({ order, cardClass, statusKind, label }: OrderCardProps) {
  const drink = orderLabel(order.drink, order.beans, order.milk, order.spice);
  return (
    <div className={cardClass}>
      <div className="flex items-baseline justify-between gap-2">
        <p
          className="text-lg text-neutral-900 truncate"
          style={{ fontFamily: "var(--font-just-me), cursive" }}
        >
          {order.modified_customer_name || order.customer_name}
        </p>
        <span className="text-[10px] font-mono text-neutral-300 shrink-0">
          {order.id.slice(0, 8)}
        </span>
      </div>
      {drink && (
        <p className="text-xs font-mono text-neutral-500 mt-0.5">
          <DrinkName
            drink={order.drink}
            beans={order.beans}
            milk={order.milk}
            spice={order.spice}
          />
        </p>
      )}
      {statusKind === "ready" ? (
        <div className="flex items-center gap-2 mt-1">
          <span className="text-emerald-500 text-sm">&#10003;</span>
          <span className="text-xs font-mono font-medium text-emerald-600 uppercase tracking-wider">
            {label}
          </span>
        </div>
      ) : statusKind === "failed" ? (
        <div className="flex items-center gap-2 mt-1">
          <span className="text-red-500 text-sm">&#10005;</span>
          <span className="text-xs font-mono font-medium text-red-600 uppercase tracking-wider">
            {label}
          </span>
        </div>
      ) : statusKind === "making" ? (
        <div className="flex items-center gap-2 mt-1">
          <span className="pulse-making inline-block w-2 h-2 rounded-full bg-amber-500" />
          <span className="text-xs font-mono font-medium text-amber-600 uppercase tracking-wider">
            {label}
          </span>
        </div>
      ) : (
        <div className="flex items-center justify-between gap-2 mt-1">
          <p className="text-xs font-mono text-neutral-400 uppercase tracking-wider">
            {label}
          </p>
          {order.cancellable && (
            <span
              aria-hidden
              className="text-[10px] font-mono text-neutral-300 tracking-tighter shrink-0"
            >
              ‹ swipe
            </span>
          )}
        </div>
      )}
    </div>
  );
}
