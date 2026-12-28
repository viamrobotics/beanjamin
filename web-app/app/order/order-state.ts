import type { QueueOrder } from "../lib/viamClient";

const READY_RAW_STEPS = new Set<string>([
  "Grabbing filter",
  "Unlocking portafilter",
  "Cleaning",
  "Finishing up",
]);

export function isCompleted(order: QueueOrder): boolean {
  return Boolean(order.completed_at);
}

/** The drink is on the shelf and only the cleanup is left. */
export function isReadyDuringCleanup(order: QueueOrder): boolean {
  return READY_RAW_STEPS.has(order.raw_step);
}

/**
 * Whether the order ended without a drink to pick up. One that failed during
 * the cleanup did serve its drink. Older modules send no outcome, and their
 * completed orders count as made.
 */
export function endedWithoutDrink(order: QueueOrder): boolean {
  return (
    isCompleted(order) &&
    (order.outcome === "failed" || order.outcome === "cancelled") &&
    !isReadyDuringCleanup(order)
  );
}

/**
 * Whether the arm is on this order, given the first one not yet completed. The
 * first order waits like the others while the queue is paused; `cancellable`
 * is false only for an order already on the arm.
 */
export function isBeingMade(
  order: QueueOrder,
  isFirstPending: boolean,
  paused: boolean,
): boolean {
  return isFirstPending && (!paused || order.cancellable === false);
}
