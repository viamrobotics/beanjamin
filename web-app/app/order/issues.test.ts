import { test } from "node:test";
import assert from "node:assert/strict";
import issueKinds from "../../../testdata/contracts/issue_kinds.json";
import { ISSUE_KINDS } from "./issues";

test("the kiosk's issue catalog matches the coffee service's", () => {
  assert.deepEqual(ISSUE_KINDS, issueKinds);
});
