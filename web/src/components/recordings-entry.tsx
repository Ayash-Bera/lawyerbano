"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { recordingRoute } from "@/lib/app-routes";
import type { RecordingScope } from "@/lib/media-contract";
import type { Role } from "@/lib/identity-contract";
import { RequestError, SessionGate } from "./account";
import Link from "./document-policy-link";
import { Recordings } from "./recordings";
import { UnavailableFeature } from "./staff";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";

const roles: Record<RecordingScope, Role[]> = { learn: ["student"], teach: ["instructor"], staff: ["admin", "super_admin"] };

export function RecordingsEntry({ scope, section }: { scope: RecordingScope; section: string[] }) {
  const route = recordingRoute(scope, section);
  if (!route) return <UnavailableFeature title="This recording page is unavailable." description="Choose Recordings in your workspace to open a current recording." />;
  return <SessionGate roles={roles[scope]} returnTo={`/${scope}/${section.join("/")}`}>
    {route.kind === "choose-batch" ? <RecordingBatchChooser /> : <>
      <p role="status" className="mb-5 text-sm text-muted-foreground">Recording playback is currently unavailable. Current recording details can be viewed when access is verified.</p>
      <Recordings scope={scope} {...(route.kind === "detail" ? { recordingId: route.recordingId } : { batchId: route.batchId })} playerOrigin={null} networkEnabled={false} />
    </>}
  </SessionGate>;
}

function RecordingBatchChooser() {
  const { identity, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching) return <p role="status">Checking recording batch availability...</p>;
  if (capabilities.isError) return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.coursework) return <UnavailableFeature title="Recording batch selection is not available yet." description="Your current purchased batches will appear when their protected service is ready." />;
  return <RecordingBatches key={identity} identity={identity} />;
}

function RecordingBatches({ identity }: { identity: string }) {
  const { controller } = useSession();
  const [pages, setPages] = useState<(string | undefined)[]>([undefined]);
  const cursor = pages.at(-1);
  const query = useQuery({
    queryKey: ["coursework-batches", identity, cursor],
    queryFn: () => controller.request(() => controller.client.coursework.batches(cursor)),
  });
  return <section className="space-y-6">
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div><h2 className="text-2xl font-semibold">Choose a batch for recordings</h2><p className="mt-2 text-sm text-muted-foreground">Recording access is checked when you open each batch or recording.</p></div>
      <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh recording batches</Button>
    </div>
    {query.isError ? <RequestError error={query.error} retry={() => void query.refetch()} /> : query.isPending || query.isFetching ? <p role="status">Loading current recording batches...</p> : <>
      {query.data.batches.length === 0 ? <p>No current batches are available for recording selection.</p> : <div className="grid gap-4 sm:grid-cols-2">{query.data.batches.map(batch => <article key={batch.id} className="surface space-y-3 p-5">
        <p className="text-sm text-muted-foreground">{batch.course_title}</p><h3 className="text-lg font-semibold">{batch.title}</h3>
        {batch.access_state === "active" ? <Link className="text-link" href={`/learn/recordings/batches/${batch.id}`}>View batch recordings</Link> : <p className="text-sm text-muted-foreground">Current recording access is unavailable for this batch.</p>}
      </article>)}</div>}
      <nav aria-label="Recording batch pages" className="flex gap-3">
        {pages.length > 1 && <Button variant="outline" onClick={() => setPages(value => value.slice(0, -1))}>Previous batches</Button>}
        {query.data.next_cursor && <Button variant="outline" onClick={() => setPages(value => [...value, query.data.next_cursor!])}>Next batches</Button>}
      </nav>
    </>}
  </section>;
}
