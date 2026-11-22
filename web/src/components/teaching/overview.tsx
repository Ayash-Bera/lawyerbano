"use client";
import { useQuery } from "@tanstack/react-query";
import type { TeachingClient } from "@/lib/teaching-client";
import Link from "../document-policy-link";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { TeachingError, TeachingPages, useTeachingIdentity, useTeachingPages } from "./controls";

type Props = { client: TeachingClient; links?: { materials?: boolean; assignments?: boolean; purchases?: boolean } };
export function TeachingOverview(props: Props) {
  const { account, identity } = useTeachingIdentity();
  return <SessionGate roles={["instructor", "admin", "super_admin"]} returnTo="/teach">
    {account && <OverviewContent key={identity} {...props} />}
  </SessionGate>;
}
function OverviewContent({ client, links = {} }: Props) {
  const { account } = useTeachingIdentity();
  return <section className="space-y-8">
    <header className="space-y-2">
      <h1 className="text-3xl font-semibold">Teaching overview</h1>
      <p>Open your current batch or class scope to view its learners.</p>
      {links.purchases && (account?.role === "admin" || account?.role === "super_admin") &&
        <Link className="underline" href="/staff/purchases">Staff purchases</Link>}
    </header>
    <BatchList client={client} links={links} />
    <ClassList client={client} />
  </section>;
}
function BatchList({ client, links = {} }: Props) {
  const { controller, identity } = useTeachingIdentity(), pages = useTeachingPages();
  const q = useQuery({
    queryKey: ["teaching", identity, "batches", pages.cursor],
    queryFn: ({ signal }) => controller.request(() => client.batches({ cursor: pages.cursor }, signal)),
    refetchOnWindowFocus: true, refetchInterval: 30_000,
  });
  return <section className="space-y-4" aria-labelledby="teaching-batches">
    <h2 id="teaching-batches" className="text-2xl font-semibold">Batch rosters</h2>
    <Button variant="outline" disabled={q.isFetching} onClick={() => void q.refetch()}>Refresh batches</Button>
    {q.isFetching ? <p role="status">Checking batch access...</p> : q.isError ?
      <TeachingError error={q.error} retry={() => void q.refetch()} /> : q.data && <>
        {!q.data.items.length && <p>No current batch assignments on this page.</p>}
        <ul className="space-y-3">{q.data.items.map((b) => <li key={b.id} className="space-y-3 rounded-lg border p-4">
          <h3 className="font-semibold">{b.title}</h3>
          <div className="flex flex-wrap gap-4">
            <Link className="underline" href={`/teach/batches/${b.id}/roster`}>View batch roster</Link>
            {links.materials && <Link className="underline" href={`/teach/materials/${b.id}`}>Study materials</Link>}
            {links.assignments && <Link className="underline" href={`/teach/assignments/${b.id}`}>Assignments</Link>}
          </div>
        </li>)}</ul>
        <TeachingPages pages={pages} next={q.data.next_cursor} busy={q.isFetching} />
      </>}
  </section>;
}
function ClassList({ client }: Pick<Props, "client">) {
  const { controller, identity } = useTeachingIdentity(), pages = useTeachingPages();
  const q = useQuery({
    queryKey: ["teaching", identity, "classes", pages.cursor],
    queryFn: ({ signal }) => controller.request(() => client.classes({ cursor: pages.cursor }, signal)),
    refetchOnWindowFocus: true, refetchInterval: 30_000,
  });
  return <section className="space-y-4" aria-labelledby="teaching-classes">
    <h2 id="teaching-classes" className="text-2xl font-semibold">Class rosters</h2>
    <p>Substitute access is limited to the assigned class and effective teaching period.</p>
    <Button variant="outline" disabled={q.isFetching} onClick={() => void q.refetch()}>Refresh classes</Button>
    {q.isFetching ? <p role="status">Checking class access...</p> : q.isError ?
      <TeachingError error={q.error} retry={() => void q.refetch()} /> : q.data && <>
        {!q.data.items.length && <p>No current class assignments on this page.</p>}
        <ul className="space-y-3">{q.data.items.map((c) => <li key={c.id} className="space-y-2 rounded-lg border p-4">
          <h3 className="font-semibold">{c.title}</h3>
          <p>{new Date(c.starts_at).toLocaleString("en-IN", { timeZone: "Asia/Kolkata", dateStyle: "medium", timeStyle: "short" })} IST</p>
          <Link className="underline" href={`/teach/batches/${c.batch_id}/classes/${c.id}/roster`}>View class roster</Link>
        </li>)}</ul>
        <TeachingPages pages={pages} next={q.data.next_cursor} busy={q.isFetching} />
      </>}
  </section>;
}
