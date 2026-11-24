"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { defineCommandChannel, type CommandBinding } from "@/lib/account-commands";
import type { NotificationClient, NotificationItem, NotificationPreferencesValue } from "@/lib/notifications-client";
import type { Notice } from "@/lib/announcements-contract";
import { useSession } from "../session-provider";
import { useAccountCommand } from "../account-commands";
import { useProductIdentity } from "../discussions-controls";
import { SessionGate } from "../account";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Label } from "../ui/label";

type Props = { client?: NotificationClient };
function NotificationError({ error }: { error?: unknown }) {
  const forbidden = error instanceof ApiError && [401, 403, 404].includes(error.status ?? 0);
  return <p role="alert">{forbidden ? "This notification is no longer available to your current account." : "Notifications are temporarily unavailable. Please try again."}</p>;
}
function useClient(provided?: NotificationClient) {
  const { controller } = useSession();
  return provided ?? (controller.client as typeof controller.client & { notifications?: NotificationClient }).notifications;
}
export function NotificationInbox({ client: provided }: Props) {
  const client = useClient(provided);
  const { account, identity } = useProductIdentity();
  return <SessionGate returnTo="/notifications">{account && (client
    ? <Inbox key={identity} client={client} /> : <NotificationError />)}</SessionGate>;
}
function Inbox({ client }: { client: NotificationClient }) {
  const { controller, identity, current } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const [preview, setPreview] = useState<{ item: NotificationItem; announcement?: Notice }>();
  const [error, setError] = useState<unknown>();
  const [opening, setOpening] = useState(false);
  const [reading, setReading] = useState<string>();
  const readLock = useRef(false);
  const serial = useRef(0);
  const invalidateDetail = useCallback((clearError = true) => {
    serial.current++;
    setPreview(undefined); setOpening(false);
    if (clearError) setError(undefined);
    return serial.current;
  }, []);
  const q = useQuery({
    queryKey: ["notifications", identity, cursor],
    queryFn: () => {
      invalidateDetail(false);
      return controller.request(() => client.list({ cursor }), current);
    },
    refetchInterval: () => document.visibilityState === "visible" ? 20_000 : false,
    refetchIntervalInBackground: false,
  });
  const refresh = q.refetch;
  useEffect(() => {
    const foreground = () => {
      if (document.visibilityState === "visible") {
        invalidateDetail();
        void refresh();
      }
    };
    window.addEventListener("focus", foreground);
    document.addEventListener("visibilitychange", foreground);
    return () => { window.removeEventListener("focus", foreground); document.removeEventListener("visibilitychange", foreground); };
  }, [refresh, invalidateDetail]);
  async function open(listed: NotificationItem) {
    const version = invalidateDetail();
    setOpening(true);
    try {
      const item = await controller.request(() => client.get(listed.id), current);
      if (!current() || version !== serial.current) return;
      if (item.id !== listed.id || item.category !== listed.category || item.title !== listed.title ||
        item.created_at !== listed.created_at || item.resource.kind !== listed.resource.kind || item.resource.id !== listed.resource.id)
        throw new ApiError("resource_unavailable", 503);
      const announcement = item.resource.kind === "announcement"
        ? await controller.request(() => client.announcement(item.resource.id), current) : undefined;
      if (announcement && (announcement.category !== item.category || announcement.event_id !== item.resource.id))
        throw new ApiError("resource_unavailable", 503);
      if (current() && version === serial.current) setPreview({ item, announcement });
    } catch (e) { if (current() && version === serial.current) { setError(e); void q.refetch(); } }
    finally { if (current() && version === serial.current) setOpening(false); }
  }
  async function markRead(id: string) {
    if (readLock.current || !current()) return;
    readLock.current = true;
    setReading(id);
    invalidateDetail();
    try {
      const key = crypto.randomUUID();
      await controller.request((csrf) => client.markRead(id, csrf, key), current);
      if (current()) { invalidateDetail(); await q.refetch(); }
    } catch (e) {
      if (current()) {
        invalidateDetail(); setError(e);
        if (e instanceof ApiError && [401, 403, 404].includes(e.status)) void q.refetch();
      }
    } finally {
      readLock.current = false;
      if (current()) setReading(undefined);
    }
  }
  return <section className="space-y-6" aria-label="Your notifications">
    <div className="flex flex-wrap items-center gap-4">
      <Button variant="outline" disabled={q.isFetching} onClick={() => { invalidateDetail(); void q.refetch(); }}>Refresh notifications</Button>
      <Link className="underline" href="/notifications/preferences">Notification preferences</Link>
    </div>
    {q.isFetching ? <p role="status">Loading notifications...</p> : q.isError ? <NotificationError error={q.error} /> : q.data && <>
      {q.data.items.length === 0 ? <p>No notifications yet.</p> : <ul className="space-y-3">{q.data.items.map((item) => <li key={item.id} className="space-y-3 rounded-lg border p-5">
        <p className="font-semibold">{item.title}</p>
        <p className="text-sm">{item.category === "operational" ? "Operational" : "Promotional"}</p>
        <p className="text-sm text-muted-foreground">{item.read_at ? "Marked read" : "Unread"} · <time dateTime={item.created_at}>{new Date(item.created_at).toLocaleString()}</time></p>
        <div className="flex gap-3"><Button variant="outline" onClick={() => void open(item)}>Open notification</Button>
          {!item.read_at && <Button variant="ghost" disabled={reading !== undefined} onClick={() => void markRead(item.id)}>{reading === item.id ? "Marking read..." : "Mark read"}</Button>}</div>
      </li>)}</ul>}
      <div className="flex gap-3">{cursor && <Button variant="outline" onClick={() => { invalidateDetail(); setCursor(undefined); }}>Newest notifications</Button>}
        {q.data.next_cursor && <Button variant="outline" onClick={() => { invalidateDetail(); setCursor(q.data.next_cursor ?? undefined); }}>Older notifications</Button>}</div>
    </>}
    {opening && <p role="status">Checking current access...</p>}
    {error !== undefined && <NotificationError error={error} />}
    {!q.isError && !q.isFetching && preview && q.data?.items.some((item) => item.id === preview.item.id) && <section className="space-y-3 rounded-lg border p-5" aria-label="Notification details">
      <h2 className="font-semibold">{preview.announcement?.title ?? preview.item.title}</h2>
      {preview.announcement ? <p className="whitespace-pre-wrap">{preview.announcement.body}</p>
        : <Link className="underline" href={`/orders/${preview.item.resource.id}`}>View purchase</Link>}
      <Button variant="ghost" onClick={() => setPreview(undefined)}>Close details</Button>
    </section>}
  </section>;
}

export function NotificationPreferences({ client: provided }: Props) {
  const client = useClient(provided);
  const { account, identity } = useProductIdentity();
  return <SessionGate returnTo="/notifications/preferences">{account && (client
    ? <Preferences key={identity} client={client} /> : <NotificationError />)}</SessionGate>;
}
type PreferenceBinding = CommandBinding & Readonly<{ promotionsInApp: boolean; expectedRevision: number }>;
const preferenceChannel = defineCommandChannel<PreferenceBinding, NotificationPreferencesValue>("notifications.preferences", "notification-preferences");
const preferenceResource = "own-notification-preferences";
function usePreferenceCommand() { return useAccountCommand(preferenceChannel); }
function Preferences({ client }: { client: NotificationClient }) {
  const { controller, identity, current } = useProductIdentity();
  const command = usePreferenceCommand();
  const settled = command.status === "succeeded" || command.status === "rejected";
  const [read, setRead] = useState({ key: command.key ?? null, settled });
  const key = command.key ?? read.key;
  if ((command.key || settled) && (key !== read.key || settled !== read.settled)) {
    setRead({ key, settled });
  }
  // Settlement must not reuse an initial read that began before the write completed.
  // Clearing private command data must also preserve the current read or denial.
  const q = useQuery({
    queryKey: ["notification-preferences", identity, read.key, read.settled],
    queryFn: () => controller.request(() => client.preferences(), current),
  });
  const refresh = q.refetch;
  useEffect(() => {
    const foreground = () => {
      if (document.visibilityState === "visible") void refresh();
    };
    window.addEventListener("focus", foreground);
    document.addEventListener("visibilitychange", foreground);
    return () => { window.removeEventListener("focus", foreground); document.removeEventListener("visibilitychange", foreground); };
  }, [refresh]);
  const { clearAuthority } = command;
  useEffect(() => {
    if (q.error instanceof ApiError && [401, 403, 404].includes(q.error.status)) clearAuthority(preferenceResource);
  }, [q.error, clearAuthority]);
  return <section className="space-y-6">
    <p>Purchase confirmations and operational announcements remain in your inbox. Promotional notifications are optional, with at most one promotional event per rolling 24 hours.</p>
    <p>Push notifications are unavailable in this version. Your in-app inbox remains available.</p>
    {q.isFetching ? <p role="status">Loading preferences...</p> : q.isError ? <><NotificationError error={q.error} /><Button onClick={() => void q.refetch()}>Reload preferences</Button></>
      : q.data && <PreferenceForm key={q.data.revision} value={q.data} client={client} command={command} />}
    <Link className="underline" href="/notifications">Back to notifications</Link>
  </section>;
}
function PreferenceForm({ value, client, command }: { value: NotificationPreferencesValue; client: NotificationClient; command: ReturnType<typeof usePreferenceCommand> }) {
  const [promotions, setPromotions] = useState(value.promotions_in_app);
  function save() {
    if (command.working) return;
    if (command.held) { void command.retryOriginal(); return; }
    command.run({ resourceIdentity: preferenceResource, destination: "/notifications/preferences", label: "Change notification preferences", promotionsInApp: promotions, expectedRevision: value.revision },
      (csrf, key, original) => client.changePreferences(original.promotionsInApp, original.expectedRevision, csrf, key));
  }
  return <form className="space-y-5" onSubmit={(e) => { e.preventDefault(); void save(); }}>
    <div className="flex items-center gap-3"><Input id="notification-promotions" type="checkbox" className="h-4 w-4" checked={command.busy ? command.binding?.promotionsInApp ?? promotions : promotions} disabled={command.busy} onChange={(e) => setPromotions(e.target.checked)} />
      <Label htmlFor="notification-promotions">Promotional notifications</Label></div>
    {command.error instanceof ApiError && command.error.status === 409
      ? <p role="alert">Your preferences changed elsewhere. Review the current choice before saving again.</p>
      : command.error !== undefined && <NotificationError error={command.error} />}
    <Button type="submit" disabled={command.working}>{command.working ? "Saving preferences..." : command.held ? "Retry save" : "Save preferences"}</Button>
  </form>;
}
