"use client";

import { useEffect, useState } from "react";
import {
  getRefillCounters,
  markRefilled,
  type RefillCounter,
  type RefillState,
  type ViamConnection,
} from "../lib/viamClient";

const REFRESH_MS = 5_000;
const CONFIRM_WINDOW_MS = 4_000;

const STATE_STYLE: Record<
  RefillState,
  { chip: string; bar: string; text: string }
> = {
  fresh: {
    chip: "border-green-200 bg-green-50 text-green-800",
    bar: "bg-green-500",
    text: "Just refilled",
  },
  ok: {
    chip: "border-neutral-200 bg-neutral-50 text-neutral-600",
    bar: "bg-neutral-900",
    text: "OK",
  },
  near: {
    chip: "border-amber-200 bg-amber-50 text-amber-800",
    bar: "bg-amber-500",
    text: "Running low",
  },
  due: {
    chip: "border-red-200 bg-red-50 text-red-700",
    bar: "bg-red-500",
    text: "Refill now",
  },
  unknown: {
    chip: "border-neutral-200 bg-neutral-50 text-neutral-400",
    bar: "bg-neutral-300",
    text: "No reading",
  },
};

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

function RefillButton({
  label,
  disabled,
  onRefill,
}: {
  label: string;
  disabled: boolean;
  onRefill: () => Promise<void>;
}) {
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!confirming) return;
    const timer = setTimeout(() => setConfirming(false), CONFIRM_WINDOW_MS);
    return () => clearTimeout(timer);
  }, [confirming]);

  const click = async () => {
    if (!confirming) {
      setConfirming(true);
      setError(null);
      return;
    }
    setConfirming(false);
    setBusy(true);
    try {
      await onRefill();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col items-end gap-1 shrink-0">
      <button
        type="button"
        onClick={click}
        disabled={disabled || busy}
        aria-label={
          confirming ? `Confirm ${label} refilled` : `Mark ${label} refilled`
        }
        className={`press px-5 py-3 text-base font-medium rounded-full whitespace-nowrap transition-colors disabled:bg-neutral-300 disabled:cursor-not-allowed ${
          confirming
            ? "bg-red-600 text-white hover:bg-red-500"
            : "bg-neutral-900 text-white hover:bg-neutral-800"
        }`}
      >
        {busy ? "Resetting…" : confirming ? "Tap to confirm" : "Mark refilled"}
      </button>
      {error && <span className="text-xs text-red-500">{error}</span>}
    </div>
  );
}

function CounterRow({
  counter,
  connected,
  onRefill,
}: {
  counter: RefillCounter;
  connected: boolean;
  onRefill: () => Promise<void>;
}) {
  const style = STATE_STYLE[counter.state];
  const known = counter.state !== "unknown";
  const pct =
    known && counter.threshold > 0
      ? Math.min(100, (counter.value / counter.threshold) * 100)
      : 0;

  return (
    <li className="flex items-center gap-4 px-5 py-4 border-2 border-neutral-200 rounded-2xl bg-white">
      <div className="flex-1 min-w-0">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 mb-2">
          <span className="text-lg font-semibold text-neutral-900">
            {counter.label}
          </span>
          <span
            className={`px-2 py-0.5 rounded-full border text-xs font-mono uppercase tracking-wider ${style.chip}`}
          >
            {style.text}
          </span>
          <span className="ml-auto font-mono tabular-nums text-neutral-700">
            {known ? counter.value : "—"}
            {counter.threshold > 0 && ` / ${counter.threshold}`}
          </span>
        </div>
        {counter.threshold > 0 && (
          <div className="h-2 rounded-full bg-neutral-100 overflow-hidden">
            <div
              className={`h-full rounded-full ${style.bar}`}
              style={{ width: `${pct}%` }}
            />
          </div>
        )}
      </div>
      <RefillButton
        label={counter.label}
        disabled={!connected}
        onRefill={onRefill}
      />
    </li>
  );
}

export function Refills({
  viamConn,
  connected,
  onBack,
}: {
  viamConn: ViamConnection | null;
  connected: boolean;
  onBack: () => void;
}) {
  const [counters, setCounters] = useState<RefillCounter[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!viamConn) return;
    let cancelled = false;
    const read = async () => {
      try {
        const next = await getRefillCounters(viamConn);
        if (cancelled) return;
        setCounters(next);
        setError(null);
      } catch (e) {
        if (!cancelled) setError(errorText(e));
      }
    };
    read();
    const timer = setInterval(() => {
      if (!document.hidden) read();
    }, REFRESH_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [viamConn]);

  const refill = async (name: string) => {
    if (!viamConn) return;
    await markRefilled(viamConn, name);
    setCounters(await getRefillCounters(viamConn));
  };

  return (
    <main className="relative h-full bg-white flex flex-col items-center overflow-y-auto p-4 pt-20 pb-10 font-sans">
      <button
        type="button"
        onClick={onBack}
        aria-label="Go back"
        className="anim-in absolute left-6 top-6 h-11 w-11 rounded-full border border-neutral-200 bg-white text-neutral-900 transition-colors hover:bg-neutral-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-neutral-400"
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
          <path d="M15 18l-6-6 6-6" />
        </svg>
      </button>

      <div className="w-full max-w-[640px] flex flex-col gap-6">
        <div className="anim-in text-center">
          <h1 className="text-3xl tracking-tight font-semibold text-neutral-900 mb-2">
            Refills
          </h1>
          <p className="text-neutral-500">
            Used since the last refill. Refilled something? Mark it here.
          </p>
        </div>

        {error && <p className="text-red-500 text-sm text-center">{error}</p>}

        {counters === null && !error && (
          <p className="text-neutral-500 text-center">Loading…</p>
        )}

        {counters && (
          <ul
            className="anim-in flex flex-col gap-3"
            style={{ animationDelay: "80ms" }}
          >
            {counters.map((c) => (
              <CounterRow
                key={c.name}
                counter={c}
                connected={connected}
                onRefill={() => refill(c.name)}
              />
            ))}
          </ul>
        )}
      </div>
    </main>
  );
}
