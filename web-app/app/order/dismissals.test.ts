import { test } from "node:test";
import assert from "node:assert/strict";
import { DISMISS_TTL_MS, dismiss, noDismissals, observe } from "./dismissals";

const JACK = { identified: true, email: "jack@x.com" };
const ANN = { identified: true, email: "ann@x.com" };
const NOBODY = { identified: false, num_detections: 0 };
const STRANGER = { identified: false, num_detections: 1 };

test("a dismissed email is suppressed while it keeps matching", () => {
  let d = dismiss(noDismissals(), "jack@x.com", 0);
  for (let t = 1000; t <= 10000; t += 1000) {
    const o = observe(d, JACK, t, 3);
    assert.equal(o.suppressed, true, `suppressed at ${t}`);
    d = o.dismissals;
  }
});

test("a different person is still greeted", () => {
  const d = dismiss(noDismissals(), "jack@x.com", 0);
  assert.equal(observe(d, ANN, 1000, 3).suppressed, false);
});

test("enough ticks with no known face clear the dismissals", () => {
  let d = dismiss(noDismissals(), "jack@x.com", 0);
  for (let i = 1; i <= 3; i++) d = observe(d, NOBODY, i * 1000, 3).dismissals;
  assert.equal(observe(d, JACK, 4000, 3).suppressed, false);
});

test("a known face between absences restarts the count", () => {
  let d = dismiss(noDismissals(), "jack@x.com", 0);
  const seq = [NOBODY, NOBODY, ANN, NOBODY, NOBODY];
  seq.forEach((seen, i) => {
    d = observe(d, seen, (i + 1) * 1000, 3).dismissals;
  });
  assert.equal(observe(d, JACK, 6000, 3).suppressed, true);
});

test("a dismissal expires after DISMISS_TTL_MS", () => {
  const d = dismiss(noDismissals(), "jack@x.com", 0);
  assert.equal(observe(d, JACK, DISMISS_TTL_MS - 1, 3).suppressed, true);
  assert.equal(observe(d, JACK, DISMISS_TTL_MS, 3).suppressed, false);
});

test("dismiss and observe do not mutate their input", () => {
  const empty = noDismissals();
  const d = dismiss(empty, "jack@x.com", 0);
  assert.equal(empty.at.size, 0);
  observe(d, NOBODY, 1000, 1);
  assert.equal(d.at.size, 1);
  assert.equal(d.absentTicks, 0);
});

test("a face that matches nobody is not an absence", () => {
  let d = dismiss(noDismissals(), "jack@x.com", 0);
  for (let i = 1; i <= 5; i++) d = observe(d, STRANGER, i * 1000, 2).dismissals;
  assert.equal(observe(d, JACK, 6000, 2).suppressed, true);
});

test("a reply without a face count counts as an absence", () => {
  let d = dismiss(noDismissals(), "jack@x.com", 0);
  for (let i = 1; i <= 2; i++)
    d = observe(d, { identified: false }, i * 1000, 2).dismissals;
  assert.equal(observe(d, JACK, 3000, 2).suppressed, false);
});
