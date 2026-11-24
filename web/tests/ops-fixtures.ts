import type { OpsBlockedState, OpsEventPage, OpsReceipt, OpsRightsPage, OpsView } from "../src/lib/ops-contract";

export const opsFixtureID = "11111111-1111-4111-8111-111111111111";
export const opsOtherFixtureID = "22222222-2222-4222-8222-222222222222";

export const opsBlockedFixtures = [
  { status: "loading" }, { status: "unknown" }, { status: "held" }, { status: "denied" },
] as const satisfies readonly OpsBlockedState[];

export const opsEventFixture = {
  status: "ready", source: "fixture",
  data: { items: [{ occurred_at: "2026-01-01T10:00:00Z", domain: "privacy", outcome: "held" }], has_more: true },
} as const satisfies OpsView<OpsEventPage>;

export const opsRightsFixture = {
  status: "ready", source: "fixture",
  data: { items: [{ kind: "deletion", state: "requested", created_at: "2026-01-01T10:00:00Z", categories: [
    { category: "profile", original_inventory_complete: false, item_count: null, held_decisions: 1, approved_decisions: 0 },
    { category: "leads", original_inventory_complete: true, item_count: 0, held_decisions: 0, approved_decisions: 1 },
  ] }], has_more: false, processing: "held" },
} as const satisfies OpsView<OpsRightsPage>;

export function opsReceiptFixture(status: OpsReceipt["status"]): OpsView<OpsReceipt> {
  return { status: "ready", source: "fixture", data: { operation_id: opsFixtureID, status } };
}
