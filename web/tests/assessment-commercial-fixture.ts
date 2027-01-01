import type { AssessmentChoice } from "../src/lib/assessments-contract";
import type { AssessmentResource } from "../src/lib/assessments-commercial-contract";
import { assessmentChoiceFixture } from "./assessment-fixture";

export const commercialIds = {
  resources: ["a1111111-1111-4111-8111-111111111111", "a2222222-2222-4222-8222-222222222222", "a3333333-3333-4333-8333-333333333333"],
  grant: "b1111111-1111-4111-8111-111111111111",
  refund: "b2222222-2222-4222-8222-222222222222",
  invoice: "b3333333-3333-4333-8333-333333333333",
};
export function commercialChoiceFixture(tier: "certificate" | "resources" = "resources"): AssessmentChoice {
  const original = assessmentChoiceFixture();
  const kinds = ["legal_bundle", "dictionary", "bare_acts"] as const;
  const resources: AssessmentResource[] = kinds.map((kind, index) => ({
    id: commercialIds.resources[index], receipt_id: commercialIds.resources[index], version: 1,
    title: `TEST ${["Legal bundle", "Legal dictionary", "Bare acts"][index]}`,
    kind, filename: `test-${kind}.txt`, media_type: "text/plain", bytes: 4,
    sha256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
    nonproduction: true, amount_paise: [3400, 3300, 3300][index],
  }));
  return {
    ...original, id: tier === "resources" ? commercialIds.resources[0] : original.id, title: tier === "resources" ? "TEST assessment and resource pack" : "TEST assessment and certificate",
    kind: "single", total_paise: tier === "resources" ? 39900 : 29900,
    items: [{ ...original.items[0], amount_paise: 29900 }],
    commercial: { version: 1, tier, resources: tier === "resources" ? resources : [] },
  };
}
