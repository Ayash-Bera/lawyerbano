import { createHash } from "node:crypto";
import { lstat, readFile } from "node:fs/promises";
import { expect } from "@playwright/test";
import { z } from "zod";
import type { AssessmentAttempt, AssessmentChoice, AssessmentOffer } from "../src/lib/assessments-contract";

export const workbookQAInfoSchema = z.object({
  source: z.literal("private_workbook_content_qa_copy"), source_sha256: z.string().regex(/^[a-f0-9]{64}$/),
  review_approval: z.literal("SIMULATED TEST FIXTURE"), original_review_status: z.literal("Pending"),
  questions: z.literal(215), options: z.literal(860), pending_publication_denials: z.literal(8),
});
type Question = AssessmentAttempt["questions"][number] & { correct_option_id: string; topic_id: string; review_status: string };
export type WorkbookBank = { id: string; subject_id: string; questions: Question[] };
type Package = { drafts: { bank?: WorkbookBank; offer?: AssessmentOffer; choice?: AssessmentChoice }[]; publications: unknown[] };
function ordered(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(ordered);
  if (value && typeof value === "object") return Object.fromEntries(Object.entries(value).sort(([left], [right]) => left.localeCompare(right)).map(([key, item]) => [key, ordered(item)]));
  return value;
}
export const contentDigest = (value: unknown) => createHash("sha256").update(JSON.stringify(ordered(value))).digest("hex");
const route = (offer: AssessmentOffer) => `${offer.quiz?.audience}/${offer.quiz?.advocate_field ?? ""}`;

export async function loadWorkbookQA(path: string, expectedHash: string, offers: AssessmentOffer[], choices: AssessmentChoice[]) {
  const file = await lstat(path);
  expect(file.isFile() && (file.mode & 0o077) === 0 && file.size <= 4 * 1024 * 1024, "Private QA source permissions and size").toBe(true);
  const raw = await readFile(path);
  expect(createHash("sha256").update(raw).digest("hex"), "Private QA source hash").toBe(expectedHash);
  let source: Package;
  try { source = JSON.parse(raw.toString("utf8")) as Package; } catch { throw new Error("Invalid private QA package"); }
  expect(source.drafts.length).toBe(24);
  expect(source.publications.length).toBe(0);
  const banks = source.drafts.flatMap(draft => draft.bank ? [draft.bank] : []);
  const originals = source.drafts.flatMap(draft => draft.offer ? [draft.offer] : []);
  const originalChoices = source.drafts.flatMap(draft => draft.choice ? [draft.choice] : []);
  expect([banks.length, originals.length, originalChoices.length]).toEqual([8, 8, 8]);
  expect(banks.reduce((count, bank) => count + bank.questions.length, 0)).toBe(215);
  expect(banks.flatMap(bank => bank.questions).every(question => question.review_status === "Pending")).toBe(true);
  const originalIDs = new Set([...banks.flatMap(bank => [bank.id, bank.subject_id]), ...originals.map(offer => offer.id), ...originalChoices.map(choice => choice.id)]);
  expect(offers.every(offer => !originalIDs.has(offer.id) && !originalIDs.has(offer.bank_id) && !originalIDs.has(offer.subject_id)), "Distinct QA offer, bank and subject identities").toBe(true);
  expect(choices.every(choice => !originalIDs.has(choice.id)), "Distinct QA choice identities").toBe(true);
  const byOffer = new Map<string, WorkbookBank>();
  for (const offer of offers) {
    const original = originals.find(candidate => route(candidate) === route(offer));
    if (!original) throw new Error("Private QA route mismatch");
    expect(contentDigest({ title: offer.title, quiz: offer.quiz }), "Exact source quiz and certificate metadata").toBe(contentDigest({ title: original.title, quiz: original.quiz }));
    const bank = banks.find(candidate => candidate.id === original.bank_id);
    if (!bank) throw new Error("Private QA bank missing");
    byOffer.set(offer.id, bank);
  }
  return { byOffer, verifyUnchanged: async () => {
    expect(createHash("sha256").update(await readFile(path)).digest("hex"), "Original Pending package remains unchanged").toBe(expectedHash);
  } };
}

export function checkWorkbookSelection(attempt: AssessmentAttempt, bank: WorkbookBank) {
  expect(new Set(attempt.questions.map(question => question.id)).size).toBe(15);
  const topics = new Map<string, number>();
  for (const question of attempt.questions) {
    const original = bank.questions.find(candidate => candidate.id === question.id);
    if (!original) throw new Error("Selected question missing from the private source");
    expect(contentDigest(question), "Exact selected question and original option order").toBe(contentDigest({ id: original.id, prompt: original.prompt, options: original.options }));
    topics.set(original.topic_id, (topics.get(original.topic_id) ?? 0) + 1);
  }
  expect([...topics.values()].sort()).toEqual([3, 3, 3, 3, 3]);
}

export function answerIndex(question: AssessmentAttempt["questions"][number], correct: boolean, bank?: WorkbookBank) {
  const key = bank ? bank.questions.find(candidate => candidate.id === question.id)?.correct_option_id : "square";
  if (!key) throw new Error("Private QA answer mapping missing");
  const index = question.options.findIndex(option => (option.id === key) === correct);
  if (index < 0) throw new Error("Private QA answer mapping invalid");
  return index;
}
