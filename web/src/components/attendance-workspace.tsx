"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import Link from "./document-policy-link";
import { AttendanceWorkspace } from "./attendance";
import { RequestError } from "./account";
import { ProductPages } from "./discussions-controls";
import { TeachingError, useTeachingIdentity } from "./teaching/controls";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";
import { UnavailableFeature } from "./staff";
import { Button } from "./ui/button";

type Space = "student" | "instructor" | "staff";
const bases = { student: "/learn", instructor: "/teach", staff: "/staff" };

export function AttendanceEntry({ space, classId }: { space: Space; classId?: string }) {
  const { controller, identity, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking attendance availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.attendance)
    return <UnavailableFeature title="Attendance is not available yet." description="Attendance records will appear when their protected service is ready." />;
  return <AttendanceWorkspace
    space={space}
    client={controller.client.attendance}
    classId={classId}
    classPicker={space !== "student" && capabilities.data.instructor_roster
      ? <AttendanceClassPicker key={`${identity}:${space}`} space={space} />
      : undefined}
  />;
}

export function AttendanceNavigationLink({ space }: { space: Space }) {
  const { state, capabilities } = useWorkspaceCapabilities();
  if (state.status !== "authenticated" || capabilities.isFetching || capabilities.isError || !capabilities.data?.attendance)
    return null;
  const role = state.me.account.role;
  const allowed = space === "student" ? role === "student"
    : space === "instructor" ? role === "instructor" || role === "super_admin"
      : role === "admin" || role === "super_admin";
  return allowed ? <Link href={`${bases[space]}/attendance`}>Attendance</Link> : null;
}

function AttendanceClassPicker({ space }: { space: "instructor" | "staff" }) {
  const { controller, identity } = useTeachingIdentity();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: ["attendance-class-picker", identity, space, cursor],
    queryFn: ({ signal }) => controller.request(() => controller.client.teaching.classes({ cursor }, signal)),
    refetchOnWindowFocus: true,
    refetchInterval: 30_000,
  });
  return <section className="space-y-4">
    <h3 className="text-xl font-semibold">Current classes</h3>
    <p>Choose a class from your current teaching access. This list does not provide a complete historical attendance archive.</p>
    <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh class choices</Button>
    {query.isFetching ? <p role="status">Checking current class access...</p>
      : query.isError ? <TeachingError error={query.error} retry={() => void query.refetch()} />
        : query.data && <>
          {!query.data.items.length && <p>No current classes on this page.</p>}
          <ul className="space-y-3">{query.data.items.map((item) => <li key={item.id} className="space-y-2 rounded-lg border p-4">
            <h4 className="font-semibold">{item.title}</h4>
            <p>{new Date(item.starts_at).toLocaleString("en-IN", { timeZone: "Asia/Kolkata", dateStyle: "medium", timeStyle: "short" })} IST</p>
            <Link className="underline" href={`${bases[space]}/attendance/${item.id}`}>View class attendance</Link>
          </li>)}</ul>
          <ProductPages cursor={cursor} next={query.data.next_cursor} onChange={setCursor} />
        </>}
  </section>;
}
