import { test } from "node:test";
import assert from "node:assert/strict";
import * as VIAM from "@viamrobotics/sdk";
import {
  buildOrderFileFilter,
  startOfToday,
  tallyCustomers,
  titleCaseName,
  panelKey,
  panelTitle,
  planTimeLabel,
  unslugStep,
  VIDEO_MIME,
  PLAN_MIME,
  fetchAllBinaryPages,
} from "./data";

function fakeItems(ids: string[]): VIAM.dataApi.BinaryData[] {
  return ids.map(
    (id) =>
      new VIAM.dataApi.BinaryData({
        metadata: new VIAM.dataApi.BinaryMetadata({ binaryDataId: id }),
      })
  );
}

test("binary queries follow the cursor past a full page", async () => {
  const pages: Record<string, { data: string[]; last: string }> = {
    "": { data: ["a", "b"], last: "b" },
    b: { data: ["c", "d"], last: "d" },
    d: { data: ["e"], last: "e" },
  };
  const asked: (string | undefined)[] = [];
  const all = await fetchAllBinaryPages(async (last) => {
    asked.push(last);
    const page = pages[last ?? ""];
    return { data: fakeItems(page.data), last: page.last };
  }, 2);
  assert.deepEqual(
    all.map((d) => d.metadata?.binaryDataId),
    ["a", "b", "c", "d", "e"]
  );
  assert.deepEqual(asked, [undefined, "b", "d"]);
});

test("binary queries stop on an empty cursor", async () => {
  let calls = 0;
  const all = await fetchAllBinaryPages(async () => {
    calls++;
    return { data: fakeItems(["a", "b"]), last: "" };
  }, 2);
  assert.equal(all.length, 2);
  assert.equal(calls, 1);
});

test("the mime type is what separates clips from plan files", () => {
  assert.deepEqual(buildOrderFileFilter(["order-1"], [VIDEO_MIME]).mimeType, [
    "video/mp4",
  ]);
  assert.deepEqual(buildOrderFileFilter(["order-1"], [PLAN_MIME]).mimeType, [
    "application/json",
  ]);
});

test("order file filter matches on the order tags", () => {
  const filter = buildOrderFileFilter(["order-1", "order-2"], [VIDEO_MIME]);
  assert.deepEqual(filter.tagsFilter?.tags, ["order-1", "order-2"]);
  assert.equal(
    filter.tagsFilter?.type,
    VIAM.dataApi.TagsFilterType.MATCH_BY_OR
  );
});

test("order file filter is a real Filter message", () => {
  assert.ok(
    buildOrderFileFilter(["order-1"], [VIDEO_MIME]) instanceof
      VIAM.dataApi.Filter
  );
});

test("plan step tags read back as their step label", () => {
  assert.equal(unslugStep("step_locking_portafilter"), "Locking portafilter");
  assert.equal(unslugStep("step_brewing"), "Brewing");
});

test("plan filenames yield their capture time", () => {
  assert.equal(planTimeLabel("20260917_094831.007_move.json"), "09:48:31.007");
  assert.equal(planTimeLabel("not-a-plan-file.json"), "");
});

test("plan filenames sort lexically into plan order", () => {
  const names = [
    "20260917_094833.812_move.json",
    "20260917_094831.007_move.json",
    "20260917_100002.100_carry.json",
    "20260917_094825.903_carry.json",
  ];
  assert.deepEqual([...names].sort((a, b) => a.localeCompare(b)), [
    "20260917_094825.903_carry.json",
    "20260917_094831.007_move.json",
    "20260917_094833.812_move.json",
    "20260917_100002.100_carry.json",
  ]);
});

test("startOfToday is midnight local time", () => {
  const d = startOfToday();
  assert.equal(d.getHours(), 0);
  assert.equal(d.getMinutes(), 0);
  assert.equal(d.getSeconds(), 0);
  assert.equal(d.getMilliseconds(), 0);
  assert.equal(d.toDateString(), new Date().toDateString());
});

test("today panel has its own key and title", () => {
  assert.equal(panelKey({ kind: "today" }), "today");
  assert.notEqual(panelKey({ kind: "today" }), panelKey({ kind: "errors" }));
  assert.equal(panelTitle({ kind: "today" }), "Today · all machines");
});

test("customer names are title cased", () => {
  assert.equal(titleCaseName("  nicolas   PALPACUER "), "Nicolas Palpacuer");
  assert.equal(titleCaseName("o'brien-smith"), "O'Brien-Smith");
  assert.equal(titleCaseName("élodie"), "Élodie");
});

test("names differing only by casing share one tally", () => {
  const entries = tallyCustomers([
    { name: "nico", email: null, value: 2 },
    { name: "Nico", email: "nico@example.com", value: 3 },
    { name: "NICO ", email: "", value: 1 },
    { name: "Ada", email: null, value: 4 },
    { name: "  ", email: null, value: 9 },
    { name: null, email: null, value: 9 },
  ]);
  assert.deepEqual(entries, [
    { name: "Nico", count: 6, email: "nico@example.com" },
    { name: "Ada", count: 4 },
  ]);
});

test("a merged customer carries their most used email", () => {
  const [entry] = tallyCustomers([
    { name: "sam", email: "old@example.com", value: 1 },
    { name: "Sam", email: "new@example.com", value: 3 },
  ]);
  assert.equal(entry.email, "new@example.com");
});
