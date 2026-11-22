"use client";
import Link from "./document-policy-link";
import { RequestError, SessionGate } from "./account";
import { NotificationInbox, NotificationPreferences } from "./notifications/inbox";
import { UnavailableFeature } from "./staff";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";

export function NotificationNavigationLink() {
  const { state, capabilities } = useWorkspaceCapabilities();
  if (state.status !== "authenticated" || capabilities.isFetching || capabilities.isError || !capabilities.data?.notifications)
    return null;
  return <Link href="/notifications">Notifications</Link>;
}

export function NotificationWorkspace({ view }: { view: "inbox" | "preferences" }) {
  return <SessionGate returnTo={view === "inbox" ? "/notifications" : "/notifications/preferences"}>
    <AvailableNotifications view={view} />
  </SessionGate>;
}

function AvailableNotifications({ view }: { view: "inbox" | "preferences" }) {
  const { controller, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking notifications availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.notifications)
    return <UnavailableFeature title="Notifications are not available yet." description="Your inbox and preferences will appear when their protected service is ready." />;
  return view === "inbox"
    ? <NotificationInbox client={controller.client.notifications} />
    : <NotificationPreferences client={controller.client.notifications} />;
}
