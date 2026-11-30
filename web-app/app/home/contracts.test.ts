import { test } from "node:test";
import assert from "node:assert/strict";
import planTags from "../../../testdata/contracts/plan_tags.json";
import {
  MOTION_TAG_PREFIX,
  PLANNING_SUCCESS_TAG,
  STEP_TAG_PREFIX,
  planTimeLabel,
} from "./data";

test("plan tag names match what the coffee service writes", () => {
  assert.equal(STEP_TAG_PREFIX, planTags.stepTagPrefix);
  assert.equal(MOTION_TAG_PREFIX, planTags.motionTagPrefix);
  assert.equal(PLANNING_SUCCESS_TAG, planTags.planningSuccessTag);
});

test("the plan stamp the coffee service writes parses to its clock time", () => {
  assert.equal(
    planTimeLabel(`${planTags.stamp.formatted}_move.json`),
    planTags.stamp.clock
  );
});
