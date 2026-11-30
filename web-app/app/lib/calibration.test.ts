import { test } from "node:test";
import assert from "node:assert/strict";
import { formatCapture, manifestAge, selectManifest } from "./calibration";
import { MANIFEST } from "./calibrationManifest";

const manifest = MANIFEST[0];
const byName = new Map(manifest.frames.map((f) => [f.switch, f]));
const frame = (switchName: string) => byName.get(switchName)!;

test("frames are listed per switch, in brew order", () => {
  assert.deepEqual(
    manifest.frames.map((f) => [f.frame, f.switch]),
    [
      ["filter", "filter-poses-switch"],
      ["grip-point", "claws-position-switch"],
      ["cam", "camera-observation-switch"],
      ["cam", "glass-observe-switch"],
    ],
  );
});

test("poses you set are separated from poses that follow a baseline", () => {
  const filter = frame("filter-poses-switch");
  assert.deepEqual(filter.configure, [
    "cleaning_brush_active",
    "cleaning_scrapper_active",
    "coffee_in",
    "decaf_grinder_activate",
    "grinder_activate",
    "home",
    "purge_approach",
    "tamper_activate",
  ]);
  assert.deepEqual(
    filter.derived.find((d) => d.pose === "grinder_approach"),
    { pose: "grinder_approach", baseline: "grinder_activate" },
  );
});

test("no pose appears in both lists", () => {
  for (const f of manifest.frames) {
    const derived = new Set(f.derived.map((d) => d.pose));
    assert.ok(f.configure.every((p) => !derived.has(p)));
  }
});

test("every baseline names a pose on the same switch", () => {
  for (const f of manifest.frames) {
    const known = new Set([...f.configure, ...f.derived.map((d) => d.pose)]);
    for (const d of f.derived) {
      assert.ok(known.has(d.baseline), `${f.switch}: ${d.baseline} not found`);
    }
  }
});

test("poses come from the fragment, not from machine-level overrides", () => {
  const filter = frame("filter-poses-switch");
  const all = [...filter.configure, ...filter.derived.map((d) => d.pose)];
  assert.ok(all.includes("purge_approach"));
  assert.ok(all.includes("purge_press"));
});

test("switches the fragment does not define fall back to the machine", () => {
  assert.equal(frame("camera-observation-switch").frame, "cam");
  assert.ok(frame("camera-observation-switch").configure.length > 0);
});

test("both observe switches move the cam frame", () => {
  assert.equal(frame("camera-observation-switch").frame, "cam");
  assert.equal(frame("glass-observe-switch").frame, "cam");
  assert.deepEqual(frame("camera-observation-switch").derived, []);
});

test("age escalates but never reports the list as trustworthy", () => {
  const at = "2026-01-01T00:00:00.000Z";
  const day = (n: number) => Date.parse(at) + n * 86_400_000;
  assert.deepEqual(manifestAge(at, day(0)), { days: 0, level: "warn" });
  assert.deepEqual(manifestAge(at, day(29)), { days: 29, level: "warn" });
  assert.deepEqual(manifestAge(at, day(30)), { days: 30, level: "stale" });
});

test("an unreadable timestamp reads as stale", () => {
  assert.equal(manifestAge("not a date").level, "stale");
});

test("capture text carries both the time and how long ago it was", () => {
  const at = "2026-01-01T00:00:00.000Z";
  const day = (n: number) => Date.parse(at) + n * 86_400_000;
  assert.match(formatCapture(at, manifestAge(at, day(0))), / · today$/);
  assert.match(formatCapture(at, manifestAge(at, day(1))), / · 1 day ago$/);
  assert.match(formatCapture(at, manifestAge(at, day(5))), / · 5 days ago$/);
  assert.equal(
    formatCapture("nope", manifestAge("nope")),
    "at an unreadable date",
  );
});

test("the checked-in manifest carries a parseable timestamp", () => {
  assert.ok(!Number.isNaN(Date.parse(manifest.generatedAt)));
});

test("an unknown part ID selects no manifest rather than another machine's", () => {
  assert.equal(selectManifest(MANIFEST, "not-a-known-part"), undefined);
  assert.equal(selectManifest([], "not-a-known-part"), undefined);
});

test("a known part ID selects its own manifest, and none requested selects the first", () => {
  for (const m of MANIFEST) {
    assert.equal(selectManifest(MANIFEST, m.partId), m);
  }
  assert.equal(selectManifest(MANIFEST, null), MANIFEST[0]);
});
