import { test } from "node:test";
import assert from "node:assert/strict";
import { getFramePose, type ViamConnection } from "./viamClient";

test("getFramePose returns a pose already rounded for display and copying", async () => {
  const conn = {
    robotClient: {
      getPose: async () => ({
        pose: {
          x: 412.123456789,
          y: -120.98765,
          z: 210.00004999,
          oX: 0.6712345,
          oY: -0.7400049,
          oZ: 0.0300001,
          theta: -179.99995,
        },
      }),
    },
  } as unknown as ViamConnection;

  assert.deepEqual(await getFramePose(conn, "grip-point"), {
    x: 412.1235,
    y: -120.9877,
    z: 210,
    o_x: 0.6712,
    o_y: -0.74,
    o_z: 0.03,
    theta: -180,
  });
});
