import { test } from "node:test";
import assert from "node:assert/strict";
import type { QueueOrder } from "../lib/viamClient";
import { endedWithoutDrink, isBeingMade } from "./order-state";

const order = (over: Partial<QueueOrder>): QueueOrder => ({
  id: "1",
  drink: "espresso",
  customer_name: "Ada",
  enqueued_at: "2026-12-28T09:00:00Z",
  raw_step: "Finishing up",
  step_history: [],
  completed_at: "2026-12-28T09:03:00Z",
  ...over,
});

test("an order that failed or was cancelled before serving has no drink", () => {
  assert.equal(endedWithoutDrink(order({ outcome: "failed", raw_step: "Brewing" })), true);
  assert.equal(endedWithoutDrink(order({ outcome: "cancelled", raw_step: "Grinding" })), true);
});

test("a fault during the cleanup leaves the drink ready", () => {
  assert.equal(endedWithoutDrink(order({ outcome: "failed", raw_step: "Cleaning" })), false);
});

test("a finished order, or one from an older module, is ready", () => {
  assert.equal(endedWithoutDrink(order({ outcome: "done" })), false);
  assert.equal(endedWithoutDrink(order({ raw_step: "Serving" })), false);
});

test("an order still being made has not ended", () => {
  assert.equal(
    endedWithoutDrink(order({ completed_at: "", outcome: "", raw_step: "Brewing" })),
    false,
  );
});

test("the first order waits while the queue is paused, unless it is on the arm", () => {
  const waiting = order({ completed_at: "", raw_step: "", cancellable: true });
  const onArm = order({ completed_at: "", raw_step: "Brewing", cancellable: false });
  assert.equal(isBeingMade(waiting, true, false), true);
  assert.equal(isBeingMade(waiting, true, true), false);
  assert.equal(isBeingMade(onArm, true, true), true);
  assert.equal(isBeingMade(waiting, false, false), false);
});
