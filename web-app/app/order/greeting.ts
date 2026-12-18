// Who the welcome screen greets. Once someone is greeted, the greeting holds
// until they go unseen for `holdMs`, so a match that hovers near the threshold
// doesn't flicker the greeting (and its "Not me" link) away. Someone else takes
// over only with a match stronger by SWITCH_MARGIN; a weaker one counts as not
// seeing the greeted person.

export const SWITCH_MARGIN = 0.1;

// Confidences are floats; a match exactly SWITCH_MARGIN stronger must count.
const EPSILON = 1e-9;

export interface Greeting {
  readonly email: string;
  readonly name: string;
  /** The greeted person's latest match confidence. */
  readonly confidence: number;
  /** When the greeted person last matched, in ms. */
  readonly lastSeen: number;
}

/**
 * Folds one identify result into the greeting. `changed` is true only when
 * the greeted person changes, to someone else or to nobody.
 */
export function nextGreeting(
  held: Greeting | null,
  seen: {
    identified: boolean;
    name?: string;
    email?: string;
    confidence?: number;
  },
  now: number,
  holdMs: number,
): { greeting: Greeting | null; changed: boolean } {
  const match =
    seen.identified && seen.name && seen.email
      ? {
          email: seen.email,
          name: seen.name,
          confidence: seen.confidence ?? 0,
          lastSeen: now,
        }
      : null;

  if (held && match?.email === held.email) {
    return { greeting: match, changed: false };
  }
  if (
    held &&
    match &&
    match.confidence >= held.confidence + SWITCH_MARGIN - EPSILON
  ) {
    return { greeting: match, changed: true };
  }
  if (held && now - held.lastSeen < holdMs) {
    return { greeting: held, changed: false };
  }
  // Nothing held, or the hold ran out: greet whoever matched, if anyone.
  return { greeting: match, changed: held !== null || match !== null };
}
