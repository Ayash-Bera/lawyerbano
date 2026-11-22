"use client";
import { useQuery } from "@tanstack/react-query";
import type { TeachingClient } from "@/lib/teaching-client";
import { canonicalIdSchema } from "@/lib/identifiers";
import Link from "../document-policy-link";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { TeachingError, TeachingPages, useTeachingIdentity, useTeachingPages } from "./controls";

type Props = { client: TeachingClient; batchId: string; classId?: string };
export function TeachingRoster(props: Props) {
  const { account, identity } = useTeachingIdentity();
  const valid = canonicalIdSchema.safeParse(props.batchId).success &&
    (props.classId === undefined || canonicalIdSchema.safeParse(props.classId).success);
  return <SessionGate roles={["instructor", "admin", "super_admin"]} returnTo="/teach">
    {!valid ? <p role="alert">This roster address is invalid.</p> : account &&
      <RosterContent key={`${identity}:${props.batchId}:${props.classId ?? ""}`} {...props} />}
  </SessionGate>;
}
function RosterContent({ client, batchId, classId }: Props) {
  const { controller, identity } = useTeachingIdentity(), pages = useTeachingPages();
  const q = useQuery({
    queryKey: ["teaching", identity, "roster", batchId, classId, pages.cursor],
    queryFn: ({ signal }) => controller.request(() => classId ?
      client.classRoster(batchId, classId, { cursor: pages.cursor }, signal) :
      client.batchRoster(batchId, { cursor: pages.cursor }, signal)),
    refetchOnWindowFocus: true, refetchInterval: 30_000,
  });
  return <section className="space-y-5">
    <Link className="underline" href="/teach">Teaching overview</Link>
    <h1 className="text-3xl font-semibold">{classId ? "Class roster" : "Batch roster"}</h1>
    <p>Currently enrolled learners. Names and learner references are shown for teaching use.</p>
    <Button variant="outline" disabled={q.isFetching} onClick={() => void q.refetch()}>Refresh roster</Button>
    {q.isFetching ? <p role="status">Checking current roster access...</p> : q.isError ?
      <TeachingError error={q.error} retry={() => void q.refetch()} /> : q.data && <>
        {!q.data.items.length && <p>No current learners on this page.</p>}
        <ul className="grid gap-3 sm:grid-cols-2">{q.data.items.map((learner) => <li key={learner.account_id} className="rounded-lg border p-4">
          <h2 className="font-semibold">{learner.name}</h2>
          <p className="mt-2 break-all text-sm text-muted-foreground">Learner reference: {learner.account_id}</p>
        </li>)}</ul>
        <TeachingPages pages={pages} next={q.data.next_cursor} busy={q.isFetching} />
      </>}
  </section>;
}
