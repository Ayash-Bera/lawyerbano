"use client";

import { courseworkRoles, courseworkRoute } from "@/lib/coursework-route";
import { RequestError, SessionGate } from "./account";
import { CourseworkAssignmentsWorkspace } from "./coursework-assignments";
import { CourseworkMaterialsWorkspace } from "./coursework-materials";
import { CourseworkBatchChooser, type CourseworkSpace } from "./coursework-overview";
import { UnavailableFeature } from "./staff";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";

const bases = { student: "/learn", instructor: "/teach", staff: "/staff" };

export function CourseworkRoute({ space, section }: { space: CourseworkSpace; section: string[] }) {
  const route = courseworkRoute(section);
  if (!route) return <UnavailableFeature title="This coursework page is unavailable." description="Choose Materials or Assignments from your workspace to open a current batch." />;
  return <SessionGate returnTo={`${bases[space]}/${section.join("/")}`} roles={courseworkRoles(space)}>
    <CurrentCourseworkRoute space={space} {...route} />
  </SessionGate>;
}

function CurrentCourseworkRoute({ space, resource, batchId }: { space: CourseworkSpace; resource: "materials" | "assignments"; batchId?: string }) {
  const { controller, identity, capabilities } = useWorkspaceCapabilities();
  const title = resource === "materials" ? "Materials" : "Assignments";
  if (capabilities.isPending || capabilities.isFetching) return <p role="status">Checking {title.toLowerCase()} availability...</p>;
  if (capabilities.isError) return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.coursework || (resource === "assignments" && !capabilities.data.assignments)) {
    return <UnavailableFeature title={`${title} are not available yet.`} description="Current batch resources will appear when their protected service is ready." />;
  }
  if (!batchId) return <CourseworkBatchChooser key={`${identity}:${space}:${resource}`} space={space} client={controller.client.coursework} resource={resource} />;
  const key = `${identity}:${space}:${resource}:${batchId}`;
  if (resource === "assignments") return <CourseworkAssignmentsWorkspace key={key} space={space} client={controller.client.coursework} batchId={batchId} />;
  return <div className="space-y-5">
    <p role="status" className="text-sm text-muted-foreground">File uploads, downloads and material publishing are currently unavailable. Material details can be viewed when current access is verified.</p>
    <CourseworkMaterialsWorkspace key={key} space={space} client={controller.client.coursework} batchId={batchId} availability={{ upload: false, download: false, publish: false }} />
  </div>;
}
