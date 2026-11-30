import { test } from "node:test";
import assert from "node:assert/strict";
import { openStream, type CameraStreams } from "./useCameraStream";

function fakeStreams(onGet?: () => void) {
  const calls: string[] = [];
  const media = {} as MediaStream;
  const streams: CameraStreams = {
    async getStream(name) {
      calls.push(`get ${name}`);
      onGet?.();
      return media;
    },
    async remove(name) {
      calls.push(`remove ${name}`);
    },
  };
  return { streams, calls, media };
}

test("a stale stream is removed before the new one opens", async () => {
  const { streams, calls, media } = fakeStreams();
  assert.equal(await openStream(streams, "cam", () => false), media);
  assert.deepEqual(calls, ["remove cam", "get cam"]);
});

test("a stream that opens after cleanup is removed again", async () => {
  let stopped = false;
  const { streams, calls } = fakeStreams(() => {
    stopped = true;
  });
  assert.equal(await openStream(streams, "cam", () => stopped), null);
  assert.deepEqual(calls, ["remove cam", "get cam", "remove cam"]);
});

test("nothing opens when stopped during the stale remove", async () => {
  const { streams, calls } = fakeStreams();
  assert.equal(await openStream(streams, "cam", () => true), null);
  assert.deepEqual(calls, ["remove cam"]);
});
