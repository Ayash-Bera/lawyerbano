"use client";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { AnnouncementClient } from "@/lib/announcements-api";
import {
  announcementScopeSchema,
  type AnnouncementScope,
  type Announcement,
  type AnnouncementReceipt,
  type PublicationCategory,
  publicationCategorySchema,
} from "@/lib/announcements-contract";
import { SessionGate, RequestError } from "./account";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import {
  useProductIdentity,
  useProductCommand,
  ProductFeedback,
  ProductPages,
  ProductTextForm,
} from "./discussions-controls";
type Props = {
  space: "student" | "instructor" | "staff";
  client: AnnouncementClient;
};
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
  const queries = useQueryClient();
  const command = useProductCommand<AnnouncementReceipt>(() =>
    queries.invalidateQueries({ queryKey: ["announcements"] }),
  );
  const [scope, setScope] = useState<AnnouncementScope>({
    kind: "platform",
    id: "",
  });
  return (
    <section className="space-y-6">
      <h2 className="text-2xl font-semibold">Publish announcements</h2>
      <p>
        Choose the audience. Course audiences include eligible purchased
        batches. Publication records the recipients; external delivery remains
        pending.
      </p>
      <ScopeForm
        disabled={command.busy}
        onSelect={(value) => {
          if (!command.busy) setScope(value);
        }}
      />
      <AnnouncementDrafts
        key={`${scope.kind}:${scope.id}`}
        client={client}
        scope={scope}
        command={command}
      />
    </section>
  );
}
function ScopeForm({
  onSelect,
  disabled,
}: {
  onSelect: (scope: AnnouncementScope) => void;
  disabled: boolean;
}) {
  const [kind, setKind] = useState("platform"),
    [id, setID] = useState(""),
    [invalid, setInvalid] = useState(false);
  return (
    <form
      className="space-y-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (disabled) return;
        const parsed = announcementScopeSchema.safeParse({
          kind,
          id: kind === "platform" ? "" : id.trim(),
        });
        setInvalid(!parsed.success);
        if (parsed.success) onSelect(parsed.data);
      }}
    >
      <Label htmlFor="announcement-scope">Audience</Label>
      <select
        id="announcement-scope"
        className="block w-full rounded-md border bg-background p-2"
        value={kind}
        disabled={disabled}
        onChange={(e) => setKind(e.target.value)}
      >
        <option value="platform">Platform</option>
        <option value="course">Course</option>
        <option value="batch">Batch</option>
      </select>
      {kind !== "platform" && (
        <>
          <Label htmlFor="announcement-scope-id">
            {kind === "course" ? "Course" : "Batch"} reference
          </Label>
          <Input
            id="announcement-scope-id"
            value={id}
            required
            disabled={disabled}
            onChange={(e) => setID(e.target.value)}
          />
          <p className="text-sm text-muted-foreground">
            Use the reference from the course or batch record you manage.
          </p>
        </>
      )}
      <Button variant="outline" type="submit" disabled={disabled}>
        Load audience drafts
      </Button>
      {invalid && <p role="alert">Enter a valid course or batch reference.</p>}
    </form>
  );
}
function AnnouncementDrafts({
  client,
  scope,
  command,
}: {
  client: AnnouncementClient;
  scope: AnnouncementScope;
  command: ReturnType<typeof useProductCommand<AnnouncementReceipt>>;
}) {
  const { controller, identity } = useProductIdentity();
  const [cursor, setCursor] = useState<string>();
  const q = useQuery({
    queryKey: ["announcements", identity, "drafts", scope, cursor],
    queryFn: () => controller.request(() => client.list(scope, { cursor })),
  });
  const receipt = command.receipt;
  const message = receipt?.publication
    ? `Publication saved as ${receipt.publication.category} for ${receipt.publication.recipient_count} recipients. ${receipt.publication.delivery_status === "held_unclassified" ? "Delivery is held because this legacy publication is unclassified." : "Delivery is pending."}`
    : receipt
      ? `Draft revision ${receipt.revision} saved.`
      : undefined;
  return (
    <div className="space-y-5">
      <p>
        Selected audience: {scope.kind}
        {scope.id ? ` (${scope.id})` : ""}
      </p>
      <Button
        variant="outline"
        disabled={q.isFetching || command.working}
        onClick={() => void q.refetch()}
      >
        Refresh drafts
      </Button>
      <ProductFeedback command={command} message={message} />
      {q.isFetching ? (
        <p role="status">Loading drafts...</p>
      ) : q.isError ? (
        <RequestError error={q.error} />
      ) : (
        q.data && (
          <>
            <div className="rounded-lg border p-5">
              <h3 className="mb-4 font-semibold">New announcement</h3>
              <ProductTextForm
                key={receipt?.id ?? "new"}
                id="announcement-new"
                submit="Save draft"
                disabled={command.busy}
                onSave={(v) =>
                  command.run((csrf, key) => client.create(scope, v, csrf, key))
                }
              />
            </div>
            {q.data.items.map((item) => (
              <AnnouncementEditor
                key={`${item.id}:${item.revision}`}
                item={item}
                client={client}
                busy={command.busy}
                publish={(category) =>
                  command.run((csrf, key) =>
                    client.publish(
                      item.id,
                      item.scope,
                      item.revision,
                      category,
                      csrf,
                      key,
                    ),
                  )
                }
                edit={(v) =>
                  command.run((csrf, key) =>
                    client.edit(
                      item.id,
                      item.scope,
                      item.revision,
                      v,
                      csrf,
                      key,
                    ),
                  )
                }
              />
            ))}
            {!q.data.items.length && <p>No drafts on this page.</p>}
            <ProductPages
              cursor={cursor}
              next={q.data.next_cursor}
              onChange={setCursor}
            />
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
  publish,
  edit,
}: {
  item: Announcement;
  client: AnnouncementClient;
  busy: boolean;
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
            value={category}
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
