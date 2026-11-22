"use client";
import { useContext, useState } from "react";
import { skipToken, useIsFetching, useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { defineCommandChannel, type CommandBinding } from "@/lib/account-commands";
import { canonicalIdSchema } from "@/lib/identifiers";
import { revisionSchema } from "@/lib/discussions-contract";
import type { AnnouncementClient } from "@/lib/announcements-api";
import {
  announcementScopeKindSchema,
  announcementScopeSchema,
  announcementTextSchema,
  type AnnouncementText,
  type AnnouncementScope,
  type Announcement,
  type AnnouncementReceipt,
  type PublicationCategory,
  publicationCategorySchema,
} from "@/lib/announcements-contract";
import { SessionGate, RequestError } from "./account";
import { AccountCommandsContext, useAccountCommand } from "./account-commands";
import Link from "./document-policy-link";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import {
  useProductIdentity,
  ProductFeedback,
  ProductPages,
  ProductTextForm,
} from "./discussions-controls";
type Props = {
  space: "student" | "instructor" | "staff";
  client: AnnouncementClient;
};
type AnnouncementChange =
  | { kind: "create"; body: AnnouncementText }
  | { kind: "edit"; id: string; revision: number; body: AnnouncementText }
  | { kind: "publish"; id: string; revision: number; category: PublicationCategory };
type AnnouncementBinding = CommandBinding & {
  scope: AnnouncementScope;
  scopeLabel: string;
  change: AnnouncementChange;
};
const announcementChannel = defineCommandChannel<AnnouncementBinding, AnnouncementReceipt>(
  "announcements", "announcements",
);
function useAnnouncementCommand(client: AnnouncementClient) {
  const command = useAccountCommand(announcementChannel);
  const { identity } = useProductIdentity();
  const fetching = useIsFetching({ queryKey: ["announcements", identity] });
  const [inputError, setInputError] = useState<unknown>();
  const settling = (command.status === "succeeded" || command.status === "rejected") && fetching > 0;
  const busy = command.busy || settling;
  return {
    ...command,
    busy,
    error: inputError ?? command.error,
    retry: command.retryOriginal,
    runChange(scope: AnnouncementScope, scopeLabel: string, change: AnnouncementChange) {
      if (busy) return;
      try {
        announcementScopeSchema.parse(scope);
        if (change.kind !== "create") {
          canonicalIdSchema.parse(change.id);
          revisionSchema.parse(change.revision);
        }
        if (change.kind === "publish") publicationCategorySchema.parse(change.category);
        else announcementTextSchema.parse(change.body);
      } catch (error) {
        setInputError(error);
        return;
      }
      setInputError(undefined);
      command.run({
        resourceIdentity: `${scopeKey(scope)}:${change.kind === "create" ? "new" : change.id}`,
        destination: "/staff/announcements",
        label: "Original announcement request",
        scope, scopeLabel, change,
      }, (csrf, key, original) => {
        const { scope, change } = original;
        switch (change.kind) {
          case "create": return client.create(scope, change.body, csrf, key);
          case "edit": return client.edit(change.id, scope, change.revision, change.body, csrf, key);
          case "publish": return client.publish(change.id, scope, change.revision, change.category, csrf, key);
        }
      });
    },
  };
}
type AnnouncementCommand = ReturnType<typeof useAnnouncementCommand>;
function useAnnouncementRead() {
  const { controller } = useProductIdentity();
  const context = useContext(AccountCommandsContext);
  if (!context) throw new Error("SessionProvider is required");
  const registry = context;
  return async function read<T>(work: () => Promise<T>, scope?: AnnouncementScope) {
    const owner = registry.getOwner();
    const original = registry.getSnapshot(announcementChannel);
    try {
      return await controller.request(work);
    } catch (error) {
      if (original.binding && error instanceof ApiError && [401, 403, 404].includes(error.status)
        && registry.getOwner() === owner
        && registry.getSnapshot(announcementChannel).key === original.key
        && (!scope || scopeKey(original.binding.scope) === scopeKey(scope))) {
        registry.clearAuthority(announcementChannel, owner, original.binding.resourceIdentity);
      }
      throw error;
    }
  };
}
export function AnnouncementWorkspace({ space, client }: Props) {
  const { account, identity } = useProductIdentity();
  return (
    <SessionGate
      returnTo={
        space === "student"
          ? "/learn/announcements"
          : space === "instructor"
            ? "/teach/announcements"
            : "/staff/announcements"
      }
      roles={space === "staff" ? ["super_admin", "admin"] : undefined}
    >
      {account && (
        <div key={identity} className="space-y-8">
          {space === "staff" && <AnnouncementAuthor client={client} />}
          <AnnouncementInbox client={client} />
        </div>
      )}
    </SessionGate>
  );
}
function AnnouncementInbox({ client }: { client: AnnouncementClient }) {
  const { controller, identity } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["announcements", identity, "inbox", cursor],
    queryFn: () => controller.request(() => client.notices({ cursor })),
  });
  return (
    <section className="space-y-5">
      <h2 className="text-2xl font-semibold">Your announcements</h2>
      <Button
        variant="outline"
        disabled={q.isFetching}
        onClick={() => void q.refetch()}
      >
        Refresh announcements
      </Button>
      {q.isFetching ? (
        <p role="status">Loading announcements...</p>
      ) : q.isError ? (
        <RequestError error={q.error} />
      ) : (
        q.data && (
          <>
            {!q.data.items.length && (
              <p>No current announcements on this page.</p>
            )}
            {q.data.items.map((v) => (
              <article
                className="space-y-3 rounded-lg border p-5"
                key={v.event_id}
              >
                <h3 className="text-xl font-semibold break-words">{v.title}</h3>
                <p className="whitespace-pre-wrap break-words">{v.body}</p>
                <p className="text-sm text-muted-foreground">
                  {v.scope.kind} announcement, revision {v.revision}
                </p>
              </article>
            ))}
            <ProductPages
              cursor={cursor}
              next={q.data.next_cursor}
              onChange={setCursor}
            />
          </>
        )
      )}
    </section>
  );
}
function AnnouncementAuthor({ client }: { client: AnnouncementClient }) {
  const { identity } = useProductIdentity();
  const read = useAnnouncementRead();
  const command = useAnnouncementCommand(client);
  const original = command.binding;
  const pending = command.working || command.held ? original : undefined;
  const [kind, setKind] = useState<AnnouncementScope["kind"]>(() => pending?.scope.kind ?? "platform");
  const [cursor, setCursor] = useState<string>();
  const [selected, setSelected] = useState<string>(() => pending ? scopeKey(pending.scope) : "");
  const choices = useQuery({
    queryKey: ["announcements", identity, "scopes", kind, cursor],
    queryFn: () => read(() => client.scopes(kind, { cursor })),
  });
  const currentChoices = choices.isSuccess && !choices.isFetching;
  // A paged chooser cannot establish access to an omitted original scope.
  const originalDrafts = useQuery({
    queryKey: ["announcements", identity, "drafts", original?.scope, undefined],
    queryFn: original
      ? () => read(() => client.list(original.scope), original.scope)
      : skipToken,
    enabled: !!original && currentChoices,
  });
  const revealOriginal = currentChoices && originalDrafts.isSuccess && !originalDrafts.isFetching;
  const items = choices.data?.items ?? [];
  const active = pending
    ? { scope: pending.scope, label: pending.scopeLabel }
    : items.find((v) => scopeKey(v.scope) === selected) ?? items[0];
  const receipt = command.receipt;
  const message = receipt?.publication
    ? `Publication saved as ${receipt.publication.category} for ${receipt.publication.recipient_count} recipients. ${receipt.publication.delivery_status === "held_unclassified" ? "Delivery is held because this legacy publication is unclassified." : "Delivery is pending."}`
    : receipt
      ? `Draft revision ${receipt.revision} saved.`
      : undefined;
  return (
    <section className="space-y-6">
      <h2 className="text-2xl font-semibold">Publish announcements</h2>
      <p>
        Choose a currently authorized audience. Course audiences include
        eligible purchased batches. Publication records recipients; external
        delivery remains pending.
      </p>
      <div className="space-y-3">
        <Label htmlFor="announcement-kind">Audience type</Label>
        <select
          id="announcement-kind"
          className="block w-full rounded-md border bg-background p-2"
          value={kind}
          disabled={command.busy}
          onChange={(e) => {
            if (!command.busy) {
              const parsed = announcementScopeKindSchema.safeParse(
                e.target.value,
              );
              if (parsed.success) {
                setKind(parsed.data);
                setCursor(undefined);
                setSelected("");
              }
            }
          }}
        >
          <option value="platform">Platform</option>
          <option value="course">Courses</option>
          <option value="batch">Batches</option>
        </select>
        <Button
          variant="outline"
          disabled={command.busy || choices.isFetching}
          onClick={() => void choices.refetch()}
        >
          Refresh audiences
        </Button>
      </div>
      {original && revealOriginal && (
        <section aria-label="Original announcement request" className="space-y-2 rounded-lg border p-4">
          <Link href={original.destination}>{original.label}</Link>
          <p>Original audience: {original.scopeLabel}</p>
          <p>
            {original.change.kind === "create" ? "Create draft" : `Original revision: ${original.change.revision}`}
            {original.change.kind === "publish" && `, category: ${original.change.category}`}
          </p>
          {original.change.kind !== "publish" && <>
            <p className="font-semibold break-words">{original.change.body.title}</p>
            <p className="whitespace-pre-wrap break-words">{original.change.body.body}</p>
          </>}
        </section>
      )}
      <ProductFeedback command={command} message={revealOriginal ? message : undefined} />
      {choices.isFetching ? (
        <p role="status">Loading authorized audiences...</p>
      ) : choices.isError ? (
        <RequestError
          error={choices.error}
          retry={() => void choices.refetch()}
        />
      ) : (
        <>
          {active ? (
            <>
              {(!pending || revealOriginal) && <>
              <Label htmlFor="announcement-scope">Audience</Label>
              <select
                id="announcement-scope"
                className="block w-full rounded-md border bg-background p-2"
                value={scopeKey(active.scope)}
                disabled={command.busy}
                onChange={(e) => {
                  if (
                    !command.busy &&
                    items.some((v) => scopeKey(v.scope) === e.target.value)
                  )
                    setSelected(e.target.value);
                }}
              >
                {pending && !items.some((v) => scopeKey(v.scope) === scopeKey(pending.scope)) && (
                  <option value={scopeKey(pending.scope)}>{pending.scopeLabel} (original request)</option>
                )}
                {items.map((v) => (
                  <option key={scopeKey(v.scope)} value={scopeKey(v.scope)}>
                    {v.label}
                  </option>
                ))}
              </select>
              </>}
              <AnnouncementDrafts
                key={scopeKey(active.scope)}
                client={client}
                scope={active.scope}
                scopeLabel={active.label}
                command={command}
              />
            </>
          ) : (
            <p>No authorized audiences on this page.</p>
          )}
          <div className="flex gap-3">
            {cursor && (
              <Button
                variant="outline"
                disabled={command.busy}
                onClick={() => {
                  if (!command.busy) {
                    setCursor(undefined);
                    setSelected("");
                  }
                }}
              >
                First audiences
              </Button>
            )}
            {choices.data?.next_cursor && (
              <Button
                variant="outline"
                disabled={command.busy}
                onClick={() => {
                  if (!command.busy) {
                    setCursor(choices.data?.next_cursor ?? undefined);
                    setSelected("");
                  }
                }}
              >
                Next audiences
              </Button>
            )}
          </div>
        </>
      )}
    </section>
  );
}
function scopeKey(scope: AnnouncementScope) {
  return `${scope.kind}:${scope.id}`;
}
function AnnouncementDrafts({
  client,
  scope,
  scopeLabel,
  command,
}: {
  client: AnnouncementClient;
  scope: AnnouncementScope;
  scopeLabel: string;
  command: AnnouncementCommand;
}) {
  const { identity } = useProductIdentity();
  const read = useAnnouncementRead();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["announcements", identity, "drafts", scope, cursor],
    queryFn: () => read(() => client.list(scope, { cursor }), scope),
  });
  const receipt = command.receipt;
  return (
    <div className="space-y-5">
      <Button
        variant="outline"
        disabled={q.isFetching || command.busy}
        onClick={() => void q.refetch()}
      >
        Refresh drafts
      </Button>
      {q.isFetching ? (
        <p role="status">Loading drafts...</p>
      ) : q.isError ? (
        <RequestError error={q.error} />
      ) : (
        q.data && (
          <>
            <p>Selected audience: {scopeLabel}</p>
            <div className="rounded-lg border p-5">
              <h3 className="mb-4 font-semibold">New announcement</h3>
              <ProductTextForm
                key={receipt?.id ?? "new"}
                id="announcement-new"
                submit="Save draft"
                disabled={command.busy}
                onSave={(v) =>
                  command.runChange(scope, scopeLabel, { kind: "create", body: v })
                }
              />
            </div>
            {q.data.items.map((item) => (
              <AnnouncementEditor
                key={`${item.id}:${item.revision}`}
                item={item}
                client={client}
                busy={command.busy}
                pendingCategory={command.busy && command.binding?.change.kind === "publish" && command.binding.change.id === item.id
                  ? command.binding.change.category : undefined}
                publish={(category) =>
                  command.runChange(item.scope, scopeLabel, { kind: "publish", id: item.id, revision: item.revision, category })
                }
                edit={(v) =>
                  command.runChange(item.scope, scopeLabel, { kind: "edit", id: item.id, revision: item.revision, body: v })
                }
              />
            ))}
            {!q.data.items.length && <p>No drafts on this page.</p>}
            <fieldset disabled={command.busy}>
              <ProductPages cursor={cursor} next={q.data.next_cursor}
                onChange={(next) => { if (!command.busy) setCursor(next); }} />
            </fieldset>
          </>
        )
      )}
    </div>
  );
}
function AnnouncementEditor({
  item,
  client,
  busy,
  pendingCategory,
  publish,
  edit,
}: {
  item: Announcement;
  client: AnnouncementClient;
  busy: boolean;
  pendingCategory?: PublicationCategory;
  publish: (category: PublicationCategory) => void;
  edit: (v: { title: string; body: string }) => void;
}) {
  const [history, setHistory] = useState(false);
  const [category, setCategory] = useState<PublicationCategory | "">("");
  return (
    <article className="space-y-4 rounded-lg border p-5">
      <h3 className="text-xl font-semibold break-words">{item.title}</h3>
      <p className="whitespace-pre-wrap break-words">{item.body}</p>
      <p>
        Revision {item.revision}
        {item.publication
          ? `, published as ${item.publication.category} for ${item.publication.recipient_count} recipients. ${item.publication.delivery_status === "held_unclassified" ? "Delivery is held because this legacy publication is unclassified." : "Delivery is pending."}`
          : ", draft"}
      </p>
      {!item.publication && (
        <div className="space-y-2">
          <Label htmlFor={`category-${item.id}`}>Publication category</Label>
          <select
            id={`category-${item.id}`}
            value={pendingCategory ?? category}
            disabled={busy}
            className="block rounded-md border p-2"
            onChange={(e) => {
              if (!busy) {
                const parsed = publicationCategorySchema.safeParse(
                  e.target.value,
                );
                setCategory(parsed.success ? parsed.data : "");
              }
            }}
          >
            <option value="">Choose a category</option>
            <option value="operational">Operational</option>
            <option value="promotional">Promotional</option>
          </select>
          <p className="text-sm">
            Operational covers course and service updates. Promotional covers
            offers and marketing. This choice stays with the published revision.
          </p>
          <Button
            disabled={busy || !category}
            onClick={() => {
              if (!busy && category) publish(category);
            }}
          >
            Publish revision {item.revision}
          </Button>
        </div>
      )}
      <details>
        <summary className="cursor-pointer">Create a new revision</summary>
        <p className="my-3 text-sm">
          Saving creates a new draft revision. Published history stays
          unchanged. Publish the new revision when ready.
        </p>
        <ProductTextForm
          key={item.revision}
          id={`announcement-${item.id}`}
          submit="Save new revision"
          disabled={busy}
          initial={item}
          onSave={edit}
        />
      </details>
      <Button variant="outline" onClick={() => setHistory(!history)}>
        {history ? "Close revision history" : "View revision history"}
      </Button>
      {history && (
        <AnnouncementHistory key={item.revision} client={client} id={item.id} />
      )}
    </article>
  );
}
function AnnouncementHistory({
  client,
  id,
}: {
  client: AnnouncementClient;
  id: string;
}) {
  const { controller, identity } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["announcements", identity, "history", id, cursor],
    queryFn: () => controller.request(() => client.history(id, { cursor })),
  });
  if (q.isFetching) return <p role="status">Loading revision history...</p>;
  if (q.isError)
    return <RequestError error={q.error} retry={() => void q.refetch()} />;
  return (
    q.data && (
      <section className="space-y-4">
        <h4 className="font-semibold">Revision history</h4>
        {q.data.items.map((v) => (
          <article className="space-y-2 rounded-lg border p-4" key={v.revision}>
            <p>
              Revision {v.revision}
              {v.publication
                ? `, published as ${v.publication.category}, ${v.publication.delivery_status === "held_unclassified" ? "delivery held for missing classification" : "delivery pending"}`
                : ", unpublished"}
            </p>
            <p className="font-semibold break-words">{v.title}</p>
            <p className="whitespace-pre-wrap break-words">{v.body}</p>
          </article>
        ))}
        <ProductPages
          cursor={cursor}
          next={q.data.next_cursor}
          onChange={setCursor}
        />
      </section>
    )
  );
}
