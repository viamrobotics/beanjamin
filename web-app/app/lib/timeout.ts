/**
 * Reject if `p` doesn't settle within `ms`. The timer is always cleared once
 * `p` settles, so a winning promise doesn't leave a dangling timeout alive
 * until `ms` elapses (this runs on every heartbeat, dial and machine call).
 *
 * The underlying call is not aborted: a hung RPC keeps its promise pending,
 * and only the caller stops waiting on it.
 */
export function withTimeout<T>(
  p: Promise<T>,
  ms: number,
  label: string
): Promise<T> {
  let timer: ReturnType<typeof setTimeout>;
  const timeout = new Promise<T>((_, reject) => {
    timer = setTimeout(
      () => reject(new Error(`${label} timed out after ${ms}ms`)),
      ms
    );
  });
  return Promise.race([p, timeout]).finally(() => clearTimeout(timer));
}
