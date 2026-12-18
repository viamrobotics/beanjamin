// Who the kiosk has been told "Not me" about. A customer greeted by the wrong
// name dismisses that match; the kiosk then stops greeting that email while the
// same person stays at the camera. Seeing no known face for `missesToClear`
// ticks in a row means they left, which clears every dismissal; so does
// DISMISS_TTL_MS passing, in case the camera never sees a gap.

export const DISMISS_TTL_MS = 120_000;

export interface Dismissals {
  /** When each dismissed email was dismissed, in ms. */
  readonly at: ReadonlyMap<string, number>;
  /** Consecutive identify ticks that saw no known face. */
  readonly absentTicks: number;
}

export function noDismissals(): Dismissals {
  return { at: new Map(), absentTicks: 0 };
}

export function dismiss(d: Dismissals, email: string, now: number): Dismissals {
  const at = new Map(d.at);
  at.set(email, now);
  return { at, absentTicks: d.absentTicks };
}

/**
 * Folds one identify result into the dismissals. `suppressed` is true when the
 * result names a dismissed email, which the kiosk must not greet. Such a result
 * is not an absence: the person who dismissed it is still standing there.
 */
export function observe(
  d: Dismissals,
  seen: { identified: boolean; email?: string },
  now: number,
  missesToClear: number,
): { dismissals: Dismissals; suppressed: boolean } {
  const at = new Map(
    [...d.at].filter(([, when]) => now - when < DISMISS_TTL_MS),
  );
  if (!seen.identified) {
    const absentTicks = d.absentTicks + 1;
    if (absentTicks >= missesToClear) {
      return { dismissals: noDismissals(), suppressed: false };
    }
    return { dismissals: { at, absentTicks }, suppressed: false };
  }
  return {
    dismissals: { at, absentTicks: 0 },
    suppressed: !!seen.email && at.has(seen.email),
  };
}
