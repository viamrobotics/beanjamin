import { test } from "node:test";
import assert from "node:assert/strict";
import { makeCaptureDiscarder } from "./capture-discard";

function recorder() {
  const calls: [string, string][] = [];
  const cancel = async (conn: string, email: string) => {
    calls.push([conn, email]);
  };
  return { calls, cancel };
}

test("leaving without confirming discards the captures", () => {
  const { calls, cancel } = recorder();
  const d = makeCaptureDiscarder(cancel, () => {});
  d.discard("conn", "ada@example.com");
  assert.deepEqual(calls, [["conn", "ada@example.com"]]);
});

test("leaving after confirming keeps the captures", () => {
  const { calls, cancel } = recorder();
  const d = makeCaptureDiscarder(cancel, () => {});
  d.commit();
  d.discard("conn", "ada@example.com");
  assert.deepEqual(calls, []);
});

test("without a connection there is nothing to discard", () => {
  const { calls, cancel } = recorder();
  const d = makeCaptureDiscarder<string>(cancel, () => {});
  d.discard(null, "ada@example.com");
  assert.deepEqual(calls, []);
});

test("a failed discard is reported, not thrown", async () => {
  const errors: unknown[] = [];
  const failure = new Error("unreachable");
  const d = makeCaptureDiscarder(
    async () => {
      throw failure;
    },
    (err) => errors.push(err),
  );
  d.discard("conn", "ada@example.com");
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(errors, [failure]);
});
