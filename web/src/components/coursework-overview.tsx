"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { CourseworkClient } from "@/lib/coursework-api";
import type { CourseworkBatch } from "@/lib/coursework-contract";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";
import DocumentPolicyLink from "./document-policy-link";

export type CourseworkSpace = "student" | "instructor" | "staff";
export type CourseworkResource = "materials" | "questions" | "assignments";
export type CourseworkResources = Partial<Record<CourseworkResource, boolean>>;
type Props = { space: CourseworkSpace; client: Pick<CourseworkClient, "batches"> };
const base = { student: "/learn", instructor: "/teach", staff: "/staff" };
const names = { materials: "Materials", questions: "Questions", assignments: "Assignments" };
const access: Record<string, string> = { active: "Access active", assigned: "Current assignment or staff access", expired: "Access expired", revoked: "Access revoked", unavailable: "Access unavailable" };

export function CourseworkOverview({ space, client, resources = {} }: Props & { resources?: CourseworkResources }) {
  return <CurrentBatches space={space} client={client} resources={resources} />;
}
export function CourseworkBatchChooser({ space, client, resource }: Props & { resource: CourseworkResource }) {
  return <CurrentBatches space={space} client={client} resources={{ [resource]: true }} resource={resource} />;
}
function CurrentBatches(props: Props & { resources: CourseworkResources; resource?: CourseworkResource }) {
  const { state } = useSession();
  if (state.status !== "authenticated") return <p role="status">Sign in to see your batches.</p>;
  const account = state.me.account;
  const allowed = account.profile_complete && (props.space === "student" ? account.role === "student" : props.space === "instructor" ? account.role === "instructor" : account.role === "admin" || account.role === "super_admin");
  if (!allowed) return <p role="alert">This workspace is unavailable for your current account.</p>;
  const identity = `${account.id}:${account.role}:${account.revision}`;
  return <BatchPage key={`${identity}:${props.space}:${props.resource ?? "overview"}`} {...props} identity={identity} />;
}
function BatchPage({ space, client, resources, resource, identity }: Props & { resources: CourseworkResources; resource?: CourseworkResource; identity: string }) {
  const { controller } = useSession();
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const cursor = pages.at(-1);
  const query = useQuery({ queryKey: ["coursework-batches", identity, cursor], queryFn: () => controller.request(() => client.batches(cursor)) });
  const title = resource ? `Choose a batch for ${names[resource].toLowerCase()}` : space === "student" ? "Your purchased batches" : space === "instructor" ? "Your assigned batches" : "Batch workspaces";
  return <section className="space-y-6">
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div><h1 className="text-2xl font-semibold">{title}</h1><p className="mt-2 text-sm text-muted-foreground">Choose a batch to open its learning resources. Access is checked whenever you open or change a resource.</p></div>
      <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh batches</Button>
    </div>
    {query.isError ? <p role="alert">Your batches could not be verified. Refresh to check current access.</p> : query.isPending ? <p role="status">Loading current batches...</p> : <>
      {query.data.batches.length === 0 ? <p>{space === "student" ? "No purchased batches are available." : "No currently authorized batches are available."}</p> : <div className="grid gap-4 sm:grid-cols-2">{query.data.batches.map(batch => <BatchCard key={batch.id} batch={batch} space={space} resources={resources} />)}</div>}
      <nav aria-label="Batch pages" className="flex gap-3">
        {pages.length > 1 && <Button variant="outline" onClick={() => setPages(current => current.slice(0, -1))}>Previous batches</Button>}
        {query.data.next_cursor && <Button variant="outline" onClick={() => setPages(current => [...current, query.data.next_cursor!])}>Next batches</Button>}
      </nav>
    </>}
  </section>;
}
function BatchCard({ batch, space, resources }: { batch: CourseworkBatch; space: CourseworkSpace; resources: CourseworkResources }) {
  const current = space === "student" ? batch.access_state === "active" : batch.access_state === "assigned";
  return <article className="surface space-y-3 p-5">
    <p className="text-sm text-muted-foreground">{batch.course_title}</p><h2 className="text-lg font-semibold">{batch.title}</h2>
    <p className="text-sm">{access[batch.access_state] ?? "Access unavailable"}</p>
    {current && space !== "student" && batch.can_upload && <p className="text-sm text-muted-foreground">Materials upload permitted</p>}
    {current && <nav aria-label={`${batch.title} resources`} className="flex flex-wrap gap-4">{(Object.keys(names) as CourseworkResource[]).filter(key => resources[key]).map(key => <DocumentPolicyLink key={key} className="text-link" href={`${base[space]}/${key}/${batch.id}`}>{names[key]}</DocumentPolicyLink>)}</nav>}
  </article>;
}
