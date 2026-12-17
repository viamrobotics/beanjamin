import { useCallback, useEffect, useState } from "react";
import {
  getRefillCounters,
  markRefilled,
  type RefillCounter,
  type ViamConnection,
} from "./viamClient";

const REFRESH_MS = 5_000;

/**
 * Polls the refill-display service's counters while connected. `counters`
 * stays null until a first read succeeds, so a machine without the service
 * never gets one; afterwards a failed read keeps the last counters and sets
 * `error`.
 */
export function useRefillCounters(
  conn: ViamConnection | null,
  connected: boolean,
) {
  const [counters, setCounters] = useState<RefillCounter[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!connected || !conn) return;
    let cancelled = false;
    const read = async () => {
      try {
        const next = await getRefillCounters(conn);
        if (cancelled) return;
        setCounters(next);
        setError(null);
      } catch (e) {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e));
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
  }, [connected, conn]);

  const refill = useCallback(
    async (name: string) => {
      if (!conn) return;
      await markRefilled(conn, name);
      setCounters(await getRefillCounters(conn));
    },
    [conn],
  );

  return { counters, error, refill };
}
