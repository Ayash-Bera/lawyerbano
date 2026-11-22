"use client";
import { useState, type ReactNode } from "react";
import { useIsFetching, useQuery } from "@tanstack/react-query";
import type { FollowupClient } from "@/lib/followup-api";
import {
  followupQuerySchema,
  type FollowupQuery,
  type FollowupScope,
  type ContactExport,
  type StaffEvent,
} from "@/lib/followup-contract";
import { useProductIdentity } from "./discussions-controls";
import {
  FollowupCommandFeedback,
  useFollowupCommands,
  useFollowupRead,
} from "./followup-commands";
import { RequestError } from "./account";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { Input } from "./ui/input";

type View = "leads" | "purchases" | "events";
type Filters = Pick<
  FollowupQuery,
  "q" | "source" | "state" | "type" | "severity" | "unread"
>;
const labels: Record<string, string> = {
  callback_interest: "Callback interest",
  no_captured_purchase: "No confirmed capture",
  pending: "Pending",
  unknown: "Unknown",
  review_required: "Review required",
  captured: "Historical capture",
  provider_intake: "Provider intake",
  financial_application: "Financial application",
  security_application: "Security application",
  processing_failure: "Processing failure",
  outbox_intent: "Outbox intent",
};
function label(v: string) {
  return labels[v] ?? v.replaceAll("_", " ");
}
function scopeKey(s: FollowupScope) {
  return `${s.kind}:${s.id ?? ""}`;
}
function money(v: number | undefined) {
  return v === undefined
    ? "Unknown"
    : new Intl.NumberFormat("en-IN", {
        style: "currency",
        currency: "INR",
      }).format(v / 100);
}

export function FollowupWorkspace({
  client,
  view,
}: {
  client: FollowupClient;
  view: View;
}) {
  const { account, identity } = useProductIdentity();
  if (
    !account ||
    !["super_admin", "admin", "instructor"].includes(account.role)
  )
    return <p role="alert">Staff access is required.</p>;
  return <FollowupArea key={identity} client={client} view={view} />;
}
function FollowupArea({
  client,
  view,
}: {
  client: FollowupClient;
  view: View;
}) {
  const { identity, current } = useProductIdentity();
  const read = useFollowupRead();
  const commands = useFollowupCommands(client);
  const [downloadError, setDownloadError] = useState<unknown>();
  const { exportCommand, readCommand } = commands;
  const refreshing = useIsFetching({ queryKey: ["followup", identity] }) > 0;
  const settled = [exportCommand.status, readCommand.status].some(
    (status) => status === "succeeded" || status === "rejected",
  );
  const busy = exportCommand.busy || readCommand.busy || (settled && refreshing);
  const retainedScope = exportCommand.binding?.query.scope;
  const exactScope = retainedScope?.kind === "batch" ? retainedScope : undefined;
  const capabilities = useQuery({
    queryKey: ["followup", identity, "scopes", exactScope, exactScope ? exportCommand.key : undefined],
    queryFn: () => read({ kind: "scopes", exportKey: exactScope ? exportCommand.key : undefined }, () => client.scopes(exactScope)),
  });
  const [appliedFilters, setAppliedFilters] = useState<
    Partial<Record<View, Filters>>
  >({});
  const filters = appliedFilters[view] ?? {};
  const activeFilters: Filters =
    view === "events"
      ? {
          q: filters.q,
          type: filters.type,
          severity: filters.severity,
          unread: filters.unread,
        }
      : {
          q: filters.q,
          source: view === "leads" ? filters.source : undefined,
          state: filters.state,
        };
  return (
    <section className="space-y-6">
      <h2 className="text-2xl font-semibold">
        {view === "leads"
          ? "Follow-up contacts"
          : view === "purchases"
            ? "Staff purchases"
            : "Staff events"}
      </h2>
      <p>
        {view === "leads"
          ? "Callback interest and profile contacts are separate sources. Matching contact details do not prove a shared account or a purchase."
          : view === "purchases"
            ? "Historical captures, refunds and recorded enrolment are separate facts. Learning access is evaluated separately."
            : "Intake receipts, confirmed applications and pending delivery are separate states. Read markers belong to your account."}
      </p>
      {commands.admissionError && <p role="alert">{commands.admissionError}</p>}
      {downloadError !== undefined && <RequestError error={downloadError} />}
      <FollowupCommandFeedback
        command={exportCommand}
        message={
          exportCommand.receipt
            ? `Contact export saved: ${exportCommand.receipt.row_count} rows.`
            : undefined
        }
      />
      <FollowupCommandFeedback command={readCommand} />
      {capabilities.isFetching ? (
        <p role="status">Loading current staff access...</p>
      ) : capabilities.isError ? (
        <RequestError
          error={capabilities.error}
          retry={() => void capabilities.refetch()}
        />
      ) : capabilities.data ? (
        <>
          <FiltersForm
            key={view}
            view={view}
            disabled={busy}
            initial={filters}
            onApply={(value) =>
              setAppliedFilters((current) => ({ ...current, [view]: value }))
            }
          />
          {(
            view === "events"
              ? capabilities.data.events
              : capabilities.data.read.length > 0
          ) ? (
            <ScopePicker
              client={client}
              action={view === "events" ? "events" : "read"}
              disabled={busy}
            >
              {(scope, scopeLabel) => (
                <FollowupRows
                  key={`${view}:${scopeKey(scope)}:${JSON.stringify(activeFilters)}`}
                  client={client}
                  view={view}
                  query={{ scope, ...activeFilters, limit: 25 }}
                  disabled={busy}
                  mark={(q, e) => commands.markRead(q, e, scopeLabel)}
                />
              )}
            </ScopePicker>
          ) : (
            <p>This account has no access to this staff view.</p>
          )}
          {view === "leads" && capabilities.data.export.length > 0 && (
            <section className="space-y-4 rounded-lg border p-4">
              <h3 className="text-xl font-semibold">Audited contact export</h3>
              <p>
                Choose an export scope separately. The current search and
                contact filters apply. Exports contain at most{" "}
                {capabilities.data.export_max_rows} contacts and expire after 24
                hours.
              </p>
              <ScopePicker client={client} action="export" disabled={busy}>
                {(scope, scopeLabel) => (
                  <Button
                    disabled={busy}
                    onClick={() => {
                      setDownloadError(undefined);
                      commands.createExport(
                        { scope, ...activeFilters, limit: 100 },
                        scopeLabel,
                      );
                    }}
                  >
                    Create contact export
                  </Button>
                )}
              </ScopePicker>
            </section>
          )}
          {exportCommand.receipt && (
            <section className="space-y-2 rounded-lg border p-4">
              <p>
                Snapshot taken{" "}
                {new Date(exportCommand.receipt.as_of).toLocaleString()}.
                Expires{" "}
                {new Date(exportCommand.receipt.expires_at).toLocaleString()}.
              </p>
              <p>
                Scope: {exportCommand.receipt.query.scope.kind}. Source rows:{" "}
                {exportCommand.receipt.row_count}.
              </p>
              <ContactDownload
                client={client}
                receipt={exportCommand.receipt}
                disabled={busy}
                reportError={(error) => {
                  if (current()) setDownloadError(error);
                }}
              />
            </section>
          )}
        </>
      ) : null}
    </section>
  );
}

function FiltersForm({
  view,
  disabled,
  initial,
  onApply,
}: {
  view: View;
  disabled: boolean;
  initial: Filters;
  onApply: (v: Filters) => void;
}) {
  const [text, setText] = useState(initial.q ?? "");
  const [source, setSource] = useState(initial.source ?? "");
  const [state, setState] = useState(initial.state ?? "");
  const [type, setType] = useState(initial.type ?? "");
  const [severity, setSeverity] = useState(initial.severity ?? "");
  const [unread, setUnread] = useState(initial.unread ?? false);
  function select(
    name: string,
    value: string,
    set: (v: string) => void,
    options: string[],
  ) {
    return (
      <div>
        <Label htmlFor={`followup-${name}`}>{name}</Label>
        <select
          id={`followup-${name}`}
          className="block rounded border bg-background p-2"
          value={value}
          disabled={disabled}
          onChange={(e) => set(e.target.value)}
        >
          <option value="">All</option>
          {options.map((v) => (
            <option key={v} value={v}>
              {label(v)}
            </option>
          ))}
        </select>
      </div>
    );
  }
  return (
    <form
      className="flex flex-wrap items-end gap-4"
      onSubmit={(e) => {
        e.preventDefault();
        if (disabled) return;
        const parsed = followupQuerySchema.safeParse({
          scope: { kind: "platform" },
          limit: 25,
          q: text || undefined,
          ...(view === "events"
            ? {
                type: type || undefined,
                severity: severity || undefined,
                unread,
              }
            : {
                source: view === "leads" ? source || undefined : undefined,
                state: state || undefined,
              }),
        });
        if (parsed.success) {
          const v = parsed.data;
          onApply({
            q: v.q,
            source: v.source,
            state: v.state,
            type: v.type,
            severity: v.severity,
            unread: v.unread,
          });
        }
      }}
    >
      <div>
        <Label htmlFor="followup-search">Search</Label>
        <Input
          id="followup-search"
          value={text}
          maxLength={120}
          disabled={disabled}
          onChange={(e) => setText(e.target.value)}
        />
      </div>
      {view === "events" ? (
        <>
          {select("Type", type, setType, [
            "provider_intake",
            "financial_application",
            "security_application",
            "processing_failure",
            "outbox_intent",
          ])}
          {select("Severity", severity, setSeverity, [
            "info",
            "warning",
            "error",
          ])}
          <label className="flex gap-2">
            <input
              type="checkbox"
              checked={unread}
              disabled={disabled}
              onChange={(e) => setUnread(e.target.checked)}
            />
            Unread only
          </label>
        </>
      ) : (
        <>
          {view === "leads" &&
            select("Source", source, setSource, ["callback", "account"])}
          {select(
            "State",
            state,
            setState,
            view === "leads"
              ? [
                  "callback_interest",
                  "no_captured_purchase",
                  "pending",
                  "unknown",
                  "review_required",
                ]
              : ["captured", "pending", "unknown", "review_required"],
          )}
        </>
      )}
      <Button disabled={disabled} type="submit">
        Apply filters
      </Button>
    </form>
  );
}

function ScopePicker({
  client,
  action,
  disabled,
  children,
}: {
  client: FollowupClient;
  action: "read" | "export" | "events";
  disabled: boolean;
  children: (s: FollowupScope, label: string) => ReactNode;
}) {
  const { identity } = useProductIdentity();
  const read = useFollowupRead();
  const [kind, setKind] = useState<FollowupScope["kind"]>("platform");
  const [cursor, setCursor] = useState<string>();
  const [selected, setSelected] = useState<string>();
  const q = useQuery({
    queryKey: ["followup", identity, "choices", action, kind, cursor],
    queryFn: () =>
      read({ kind: "choices" }, () => client.choices(action, kind, cursor)),
  });
  const items = q.data?.items ?? [];
  const active = items.find((v) => scopeKey(v.scope) === selected) ?? items[0];
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap gap-3">
        <div>
          <Label htmlFor={`${action}-scope-kind`}>
            {action === "export" ? "Export scope type" : "Scope type"}
          </Label>
          <select
            id={`${action}-scope-kind`}
            className="block rounded border bg-background p-2"
            value={kind}
            disabled={disabled}
            onChange={(e) => {
              if (disabled) return;
              const v = e.target.value;
              if (v === "platform" || v === "course" || v === "batch") {
                setKind(v);
                setCursor(undefined);
                setSelected(undefined);
              }
            }}
          >
            <option value="platform">Platform</option>
            <option value="course">Courses</option>
            <option value="batch">Batches</option>
          </select>
        </div>
        <Button
          variant="outline"
          disabled={disabled || q.isFetching}
          onClick={() => void q.refetch()}
        >
          Refresh {action === "export" ? "export scopes" : "scopes"}
        </Button>
      </div>
      {q.isFetching ? (
        <p role="status">Loading current scopes...</p>
      ) : q.isError ? (
        <RequestError error={q.error} retry={() => void q.refetch()} />
      ) : (
        <>
          {active ? (
            <>
              <Label htmlFor={`${action}-scope`}>
                {action === "export" ? "Export scope" : "Scope"}
              </Label>
              <select
                id={`${action}-scope`}
                className="block rounded border bg-background p-2"
                value={scopeKey(active.scope)}
                disabled={disabled}
                onChange={(e) => {
                  if (
                    !disabled &&
                    items.some((v) => scopeKey(v.scope) === e.target.value)
                  )
                    setSelected(e.target.value);
                }}
              >
                {items.map((v) => (
                  <option key={scopeKey(v.scope)} value={scopeKey(v.scope)}>
                    {v.label}
                  </option>
                ))}
              </select>
              {children(active.scope, active.label)}
            </>
          ) : (
            <p>No current scopes for this action.</p>
          )}
          <div className="flex gap-3">
            {cursor && (
              <Button
                variant="outline"
                disabled={disabled}
                onClick={() => {
                  if (!disabled) {
                    setCursor(undefined);
                    setSelected(undefined);
                  }
                }}
              >
                First scopes
              </Button>
            )}
            {q.data?.next_cursor && (
              <Button
                variant="outline"
                disabled={disabled}
                onClick={() => {
                  if (!disabled) {
                    setCursor(q.data?.next_cursor ?? undefined);
                    setSelected(undefined);
                  }
                }}
              >
                Next scopes
              </Button>
            )}
          </div>
        </>
      )}
    </div>
  );
}

function FollowupRows({
  client,
  view,
  query,
  disabled,
  mark,
}: {
  client: FollowupClient;
  view: View;
  query: FollowupQuery;
  disabled: boolean;
  mark: (q: FollowupQuery, e: StaffEvent) => void;
}) {
  const { identity } = useProductIdentity();
  const read = useFollowupRead();
  const [after, setAfter] = useState<string>();
  const current = { ...query, after };
  const q = useQuery({
    queryKey: ["followup", identity, view, current],
    queryFn: () =>
      read(view === "events" ? { kind: "events", scope: current.scope } : { kind: view }, async () =>
        view === "leads"
          ? { kind: "leads" as const, page: await client.leads(current) }
          : view === "purchases"
            ? {
                kind: "purchases" as const,
                page: await client.purchases(current),
              }
            : { kind: "events" as const, page: await client.events(current) },
      ),
  });
  if (q.isFetching) return <p role="status">Loading current records...</p>;
  if (q.isError)
    return <RequestError error={q.error} retry={() => void q.refetch()} />;
  if (!q.data) return null;
  const data = q.data;
  return (
    <div className="space-y-4">
      <p className="text-sm text-muted-foreground">
        As of {new Date(data.page.as_of).toLocaleString()}
      </p>
      {data.kind !== "events" && data.page.finance_proof === "unverified" && (
        <p role="status">
          Financial proof is unavailable. Unknown records are not confirmed
          unpaid contacts or confirmed sales.
        </p>
      )}
      {data.kind === "leads" ? (
        <>
          {data.page.leads.length === 0 && <p>No matching contacts.</p>}
          {data.page.leads.map((v) => (
            <article
              key={v.source_id}
              className="space-y-2 rounded-lg border p-4"
            >
              <h3 className="font-semibold break-words">{v.name}</h3>
              <p>{label(v.state)}</p>
              <p className="break-words">
                {v.phone}
                {v.email ? ` | ${v.email}` : ""}
              </p>
              <p>{v.contact_purpose}</p>
              <p className="text-sm">Source: {v.source_id}</p>
              {v.related_sources.length > 0 && (
                <p>
                  {v.related_sources.length} other callback requests on this
                  page share these contact details.
                </p>
              )}
            </article>
          ))}
        </>
      ) : data.kind === "purchases" ? (
        <>
          {data.page.purchases.length === 0 && <p>No matching purchases.</p>}
          {data.page.purchases.map((v) => (
            <article key={v.id} className="space-y-2 rounded-lg border p-4">
              <h3 className="font-semibold">{label(v.state)}</h3>
              <p className="break-words">{v.account_name}</p>
              <p className="break-words">
                {v.course_title}: {v.batch_title}
              </p>
              <p className="break-words">Order: {v.id}</p>
              <p>
                Order state: {label(v.order_state)}. Payment state:{" "}
                {label(v.payment_state)}.
              </p>
              <p>
                Captured: {money(v.captured_paise)}. Refunded:{" "}
                {money(v.refunded_paise)}.
              </p>
              <p>
                Recorded enrolment state:{" "}
                {v.enrollment_state ? label(v.enrollment_state) : "Unknown"}.
                Evidence: {label(v.reconciliation_state)}.
              </p>
              {v.captured_at && (
                <p>
                  Capture confirmed {new Date(v.captured_at).toLocaleString()}
                </p>
              )}
              {v.review_reasons.length > 0 && (
                <p>Review: {v.review_reasons.map(label).join(", ")}</p>
              )}
            </article>
          ))}
        </>
      ) : (
        <>
          <p>Unread in this filter: {data.page.unread}</p>
          {data.page.events.length === 0 && <p>No matching events.</p>}
          {data.page.events.map((v) => (
            <article key={v.id} className="space-y-2 rounded-lg border p-4">
              <h3 className="font-semibold">{label(v.type)}</h3>
              <p>
                {label(v.severity)}: {label(v.state)}
              </p>
              <p>{v.summary}</p>
              <p>{new Date(v.at).toLocaleString()}</p>
              <Button
                variant="outline"
                disabled={disabled}
                onClick={() => mark(current, v)}
              >
                {v.read ? "Mark unread" : "Mark read"}
              </Button>
            </article>
          ))}
        </>
      )}
      <div className="flex gap-3">
        <Button
          variant="outline"
          disabled={disabled}
          onClick={() => void q.refetch()}
        >
          Refresh records
        </Button>
        {after && (
          <Button
            variant="outline"
            disabled={disabled}
            onClick={() => setAfter(undefined)}
          >
            First records
          </Button>
        )}
        {data.page.next_cursor && (
          <Button
            variant="outline"
            disabled={disabled}
            onClick={() => setAfter(data.page.next_cursor)}
          >
            Next records
          </Button>
        )}
      </div>
    </div>
  );
}

function ContactDownload({
  client,
  receipt,
  disabled,
  reportError,
}: {
  client: FollowupClient;
  receipt: ContactExport;
  disabled: boolean;
  reportError: (error: unknown) => void;
}) {
  const { current } = useProductIdentity();
  const read = useFollowupRead();
  const [working, setWorking] = useState(false);
  async function download() {
    if (working || disabled) return;
    setWorking(true);
    reportError(undefined);
    try {
      const v = await read(
        { kind: "download", exportID: receipt.id },
        () => client.download(receipt.id),
        current,
      );
      if (!current()) return;
      const url = URL.createObjectURL(
        new Blob([v.content], { type: v.content_type }),
      );
      try {
        const a = document.createElement("a");
        a.href = url;
        a.download = v.filename;
        a.click();
      } finally {
        URL.revokeObjectURL(url);
      }
    } catch (e) {
      reportError(e);
    } finally {
      if (current()) setWorking(false);
    }
  }
  return (
    <div className="space-y-2">
      <Button disabled={disabled || working} onClick={() => void download()}>
        Download contact CSV
      </Button>
      <p className="text-sm">
        Download checks your current export permission again.
      </p>
    </div>
  );
}
