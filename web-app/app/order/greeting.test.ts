import { test } from "node:test";
import assert from "node:assert/strict";
import { SWITCH_MARGIN, nextGreeting, type Greeting } from "./greeting";

const HOLD = 10_000;
const jack = (confidence: number) => ({
  identified: true,
  name: "Jack",
  email: "jack@x.com",
  confidence,
});
const ann = (confidence: number) => ({
  identified: true,
  name: "Ann",
  email: "ann@x.com",
  confidence,
});
const NOBODY = { identified: false };
const held: Greeting = {
  email: "jack@x.com",
  name: "Jack",
  confidence: 0.62,
  lastSeen: 0,
};

test("a first match greets", () => {
  const r = nextGreeting(null, jack(0.62), 0, HOLD);
  assert.equal(r.changed, true);
  assert.deepEqual(r.greeting, held);
});

test("the same person refreshes the hold without changing the greeting", () => {
  const r = nextGreeting(held, jack(0.7), 5000, HOLD);
  assert.equal(r.changed, false);
  assert.deepEqual(r.greeting, { ...held, confidence: 0.7, lastSeen: 5000 });
});

test("misses keep the greeting until the hold runs out", () => {
  const kept = nextGreeting(held, NOBODY, HOLD - 1, HOLD);
  assert.equal(kept.changed, false);
  assert.deepEqual(kept.greeting, held);
  const released = nextGreeting(held, NOBODY, HOLD, HOLD);
  assert.equal(released.changed, true);
  assert.equal(released.greeting, null);
});

test("a slightly stronger match from someone else does not take over", () => {
  const r = nextGreeting(held, ann(0.62 + SWITCH_MARGIN - 0.01), 1000, HOLD);
  assert.equal(r.changed, false);
  assert.deepEqual(r.greeting, held);
});

test("a match stronger by the margin takes over", () => {
  const r = nextGreeting(held, ann(0.72), 1000, HOLD);
  assert.equal(r.changed, true);
  assert.equal(r.greeting?.email, "ann@x.com");
  assert.equal(r.greeting?.lastSeen, 1000);
});

test("a weaker match from someone else does not refresh the hold", () => {
  let g: Greeting | null = held;
  for (let t = 1000; t < HOLD; t += 1000) g = nextGreeting(g, ann(0.65), t, HOLD).greeting;
  const r = nextGreeting(g, ann(0.65), HOLD, HOLD);
  assert.equal(r.changed, true);
  assert.equal(r.greeting?.email, "ann@x.com");
});

test("a match without a name or email is a miss", () => {
  const r = nextGreeting(null, { identified: true, email: "x@x.com" }, 0, HOLD);
  assert.equal(r.changed, false);
  assert.equal(r.greeting, null);
});
