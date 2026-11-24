import { expect, it } from "vitest";
import { recordingRoute } from "./app-routes";

const id = "11111111-1111-4111-8111-111111111111";
it("requires a selected learner batch while keeping private staff list routes", () => {
  expect(recordingRoute("learn", ["recordings"])).toEqual({ kind: "choose-batch" });
  expect(recordingRoute("teach", ["recordings"])).toEqual({ kind: "list" });
  expect(recordingRoute("staff", ["recordings"])).toEqual({ kind: "list" });
  expect(recordingRoute("learn", ["recordings", "batches", id])).toEqual({ kind: "list", batchId: id });
});
it.each(["learn", "teach", "staff"] as const)("resolves exact %s recording details", scope => {
  expect(recordingRoute(scope, ["recordings", id])).toEqual({ kind: "detail", recordingId: id });
});
it.each([[], ["recordings", ""], ["recordings", "bad-id"], ["recordings", id, "extra"], ["recordings", "batches", id, "extra"], ["recordings", "batches", "00000000-0000-0000-0000-000000000000"]].map(section => ({ section })))("refuses malformed recording route $section", ({ section }) => {
  expect(recordingRoute("learn", section)).toBeNull();
});
