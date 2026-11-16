"use client";
import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import type {
  AccountGrants,
  AccountSummary,
  Lead,
  Operation,
  Role,
  Scope,
} from "@/lib/identity-contract";
import { useSession } from "./session-provider";
import {
  OperationReceipt,
  RequestError,
  roleNames,
  SessionGate,
} from "./account";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";
import { Badge } from "./ui/badge";

type ListKind = "students" | "leads" | "accounts";
const headings = {
  students: "Students",
  leads: "Callback enquiries",
  accounts: "Staff and account access",
};
export function StaffList({ kind }: { kind: "students" | "leads" }) {
  return (
    <SessionGate roles={["super_admin", "admin"]}>
      <StaffAvailability>
        <ContactList kind={kind} />
      </StaffAvailability>
    </SessionGate>
  );
}
export function StaffPermissions() {
  return (
    <SessionGate roles={["super_admin"]}>
      <StaffAvailability>
        <ContactList kind="accounts" />
      </StaffAvailability>
    </SessionGate>
  );
}
function StaffAvailability({ children }: { children: React.ReactNode }) {
  const { controller } = useSession();
  const query = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  if (query.isPending)
    return (
      <p role="status" className="p-6">
        Checking staff access...
      </p>
    );
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (!query.data.staff)
    return <UnavailableFeature title="Staff services are not available yet." />;
  return children;
}
export function UnavailableFeature({
  title,
  description = "This feature is being prepared. No account records or completed actions are shown here.",
}: {
  title: string;
  description?: string;
}) {
  return (
    <section className="surface p-7 sm:p-9">
      <p className="eyebrow">Not available yet</p>
      <h2 className="mt-4 font-display text-3xl">{title}</h2>
      <p className="mt-5 max-w-xl text-sm leading-7 text-muted-foreground">
        {description}
      </p>
    </section>
  );
}
function ContactList({ kind }: { kind: ListKind }) {
  const { state, controller } = useSession();
  const [search, setSearch] = useState("");
  const [q, setQuery] = useState("");
  const [cursor, setCursor] = useState<string>();
  const [role, setRole] = useState<Role | "">("");
  const [selectedId, setSelectedId] = useState<string>();
  const identity =
    state.status === "authenticated" ? state.me.account : undefined;
  const query = useQuery({
    queryKey: [
      "staff",
      identity?.id,
      identity?.role,
      identity?.revision,
      kind,
      q,
      cursor,
      role,
    ],
    enabled: !!identity,
    queryFn: () =>
      controller.request(async () => {
        const filters = { q, cursor, ...(role ? { role } : {}) };
        if (kind === "leads") {
          const result = await controller.client.leads(filters);
          return {
            rows: result.leads as (AccountSummary | Lead)[],
            next_cursor: result.next_cursor,
          };
        }
        if (kind === "accounts") {
          const result = await controller.client.accounts(filters);
          return {
            rows: result.accounts as (AccountSummary | Lead)[],
            next_cursor: result.next_cursor,
          };
        }
        const result = await controller.client.students(filters);
        return {
          rows: result.students as (AccountSummary | Lead)[],
          next_cursor: result.next_cursor,
        };
      }),
  });
  const selected = query.data?.rows.find((item) => item.id === selectedId);
  return (
    <div className="space-y-6">
      <section className="surface p-5 sm:p-7">
        <div className="flex flex-wrap items-center justify-between gap-4">
          <h2 className="font-display text-3xl">{headings[kind]}</h2>
          <Badge variant="secondary">
            {kind === "accounts" ? "Super admin controls" : "View only"}
          </Badge>
        </div>
        <p className="mt-3 text-sm leading-7 text-muted-foreground">
          {kind === "leads"
            ? "Inspect callback requests for follow-up outside this platform. No outreach is sent from this screen."
            : kind === "accounts"
              ? "Review roles and scoped permissions. Every change requires a reason and current authorization."
              : "Review registered learners. Contact details stay hidden until you open them."}
        </p>
        <form
          className="my-6 flex flex-wrap items-end gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            setQuery(search.trim());
            setCursor(undefined);
            setSelectedId(undefined);
          }}
        >
          <div className="min-w-0 flex-1 space-y-2">
            <Label htmlFor={`search-${kind}`}>Search {kind}</Label>
            <Input
              id={`search-${kind}`}
              maxLength={120}
              value={search}
              onChange={(event) => setSearch(event.target.value)}
            />
          </div>
          {kind === "accounts" && (
            <div className="space-y-2">
              <Label htmlFor="role-filter">Account role</Label>
              <NativeSelect
                id="role-filter"
                value={role}
                onChange={(event) => {
                  setRole(event.target.value as Role | "");
                  setCursor(undefined);
                  setSelectedId(undefined);
                }}
              >
                <NativeSelectOption value="">All roles</NativeSelectOption>
                {Object.entries(roleNames).map(([value, label]) => (
                  <NativeSelectOption key={value} value={value}>
                    {label}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </div>
          )}
          <Button type="submit" variant="outline">
            Search
          </Button>
        </form>
        {query.isPending ? (
          <p role="status" className="py-8">
            Loading {kind}...
          </p>
        ) : query.isError ? (
          <RequestError
            error={query.error}
            retry={() => void query.refetch()}
          />
        ) : query.data.rows.length === 0 ? (
          <p className="rounded-lg bg-secondary/50 p-6 text-sm">
            No {kind} found for this view.
          </p>
        ) : (
          <Table>
            <TableCaption>
              {headings[kind]}. Scroll horizontally on smaller screens.
            </TableCaption>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>
                  {kind === "leads" ? "Enquiry" : "Account"}
                </TableHead>
                <TableHead>Contact details</TableHead>
                {kind === "accounts" && <TableHead>Access</TableHead>}
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.rows.map((item) => (
                <TableRow key={item.id}>
                  <TableCell className="font-medium">
                    {item.name || "Name not completed"}
                  </TableCell>
                  <TableCell className="max-w-sm whitespace-normal">
                    {"blocked" in item ? (
                      <div className="space-y-1">
                        <p>{roleNames[item.role]}</p>
                        <p className="text-xs text-muted-foreground">
                          {item.blocked
                            ? "Blocked"
                            : item.profile_complete
                              ? "Profile complete"
                              : "Profile incomplete"}
                        </p>
                      </div>
                    ) : (
                      <div>
                        <p>{item.course_title || "General enquiry"}</p>
                        <p className="mt-2 break-words text-xs leading-6 text-muted-foreground">
                          {item.message || "No message provided"}
                        </p>
                      </div>
                    )}
                  </TableCell>
                  <TableCell>
                    <ContactDetails
                      key={`${identity?.id}:${item.id}`}
                      item={item}
                    />
                  </TableCell>
                  {kind === "accounts" && (
                    <TableCell>
                      <Button
                        variant="outline"
                        size="sm"
                        aria-label={`Manage access for ${item.name || item.email}`}
                        onClick={() => setSelectedId(item.id)}
                      >
                        Manage access
                      </Button>
                    </TableCell>
                  )}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {query.data && !query.isError && (
          <div className="mt-6 flex flex-wrap justify-between gap-3">
            <Button
              variant="outline"
              disabled={!cursor || query.isFetching}
              onClick={() => {
                setCursor(undefined);
                setSelectedId(undefined);
              }}
            >
              First page
            </Button>
            <Button
              variant="outline"
              disabled={!query.data.next_cursor || query.isFetching}
              onClick={() => {
                setCursor(query.data.next_cursor ?? undefined);
                setSelectedId(undefined);
              }}
            >
              Next page
            </Button>
          </div>
        )}
      </section>
      {kind === "accounts" && selected && "blocked" in selected && (
        <AccountAccess
          key={selected.id}
          account={selected}
          reloadList={async () => {
            await query.refetch();
          }}
        />
      )}
    </div>
  );
}
function ContactDetails({ item }: { item: AccountSummary | Lead }) {
  const [revealed, setRevealed] = useState(false);
  return (
    <div className="space-y-2">
      {revealed && (
        <div className="space-y-1 text-sm">
          <p>{item.phone || "Phone not provided"}</p>
          <p className="break-all">{item.email || "Email not provided"}</p>
        </div>
      )}
      <Button
        variant="ghost"
        size="sm"
        onClick={() => setRevealed(!revealed)}
        aria-expanded={revealed}
      >
        {revealed ? "Hide contact details" : "Show contact details"}
      </Button>
    </div>
  );
}
function AccountAccess({
  account,
  reloadList,
}: {
  account: AccountSummary;
  reloadList: () => Promise<void>;
}) {
  const { state, controller } = useSession();
  const query = useQuery({
    queryKey: [
      "permissions",
      state.status === "authenticated" ? state.me.account.id : "",
      account.id,
      account.revision,
    ],
    queryFn: () =>
      controller.request(() => controller.client.permissions(account.id)),
  });
  if (query.isPending)
    return (
      <p role="status" className="p-6">
        Loading current permissions...
      </p>
    );
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (query.data.revision !== account.revision)
    return (
      <RequestError
        error={new ApiError("revision_conflict", 409)}
        retry={() => void reloadList()}
      />
    );
  return (
    <AccessEditor
      key={`${account.id}:${query.data.revision}`}
      account={account}
      permissions={query.data}
      reload={async () => {
        await reloadList();
        await query.refetch();
        await controller.bootstrap();
      }}
    />
  );
}
const adminActions = [
  "assignment.create",
  "material.upload",
  "submission.grade",
  "announcement.publish",
  "contacts.export",
  "payments.export",
];
const instructorActions = ["contacts.export", "payments.export"];
function AccessEditor({
  account,
  permissions,
  reload,
}: {
  account: AccountSummary;
  permissions: AccountGrants;
  reload: () => Promise<void>;
}) {
  const { state, controller } = useSession();
  const [working, setWorking] = useState(false);
  const [error, setError] = useState<unknown>();
  const [receipt, setReceipt] = useState<Operation>();
  const [scope, setScope] = useState<Scope["kind"]>(
    permissions.role === "instructor" ? "course" : "platform",
  );
  const attempt = useRef({ payload: "", key: "" });
  if (
    state.status !== "authenticated" ||
    state.me.account.role !== "super_admin"
  )
    return null;
  const actions =
    permissions.role === "admin"
      ? adminActions
      : permissions.role === "instructor"
        ? instructorActions
        : [];
  const disabled = working || receipt?.status === "pending";
  async function perform(
    operation: string,
    payload: unknown,
    send: (csrf: string, key: string) => Promise<Operation>,
  ) {
    if (disabled) return;
    setError(undefined);
    setWorking(true);
    const fingerprint = JSON.stringify({ operation, payload });
    if (attempt.current.payload !== fingerprint)
      attempt.current = { payload: fingerprint, key: crypto.randomUUID() };
    try {
      const result = await controller.request((csrf) =>
        send(csrf, attempt.current.key),
      );
      setReceipt(result);
      if (result.status === "confirmed") await reload();
    } catch (failure) {
      setError(failure);
    } finally {
      setWorking(false);
    }
  }
  const common = (form: FormData) => ({
    expected_revision: permissions.revision,
    reason: String(form.get("reason") ?? "").trim(),
  });
  return (
    <section className="surface space-y-7 p-6 sm:p-8">
      <div>
        <p className="eyebrow">Super admin / Access control</p>
        <h2 className="mt-3 font-display text-3xl">
          {account.name || account.email}
        </h2>
        <p className="mt-3 text-sm text-muted-foreground">
          Current role: {roleNames[permissions.role]}. Revision{" "}
          {permissions.revision}.
        </p>
      </div>
      {error !== undefined && (
        <RequestError error={error} retry={() => void reload()} />
      )}
      {receipt && (
        <OperationReceipt
          key={receipt.operation_id}
          operation={receipt}
          onConfirmed={reload}
        />
      )}
      <div className="grid gap-6 xl:grid-cols-2">
        <form
          className="space-y-4 rounded-lg border border-border p-5"
          onSubmit={(event) => {
            event.preventDefault();
            const form = new FormData(event.currentTarget);
            const payload = {
              ...common(form),
              role: String(form.get("role")) as Role,
            };
            void perform("role", payload, (csrf, key) =>
              controller.client.changeRole(csrf, account.id, payload, key),
            );
          }}
        >
          <h3 className="font-display text-2xl">Account role</h3>
          <Label htmlFor="change-role">New role</Label>
          <NativeSelect
            id="change-role"
            name="role"
            defaultValue={permissions.role}
            disabled={disabled}
          >
            {Object.entries(roleNames).map(([value, name]) => (
              <NativeSelectOption key={value} value={value}>
                {name}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          <Reason
            id="role-reason"
            label="Reason for role change"
            disabled={disabled}
          />
          <Button type="submit" variant="outline" disabled={disabled}>
            Change role
          </Button>
        </form>
        <form
          className="space-y-4 rounded-lg border border-border p-5"
          onSubmit={(event) => {
            event.preventDefault();
            const payload = {
              ...common(new FormData(event.currentTarget)),
              blocked: !account.blocked,
            };
            void perform("status", payload, (csrf, key) =>
              controller.client.changeStatus(csrf, account.id, payload, key),
            );
          }}
        >
          <h3 className="font-display text-2xl">Account access</h3>
          <p className="text-sm leading-7 text-muted-foreground">
            {account.blocked
              ? "This account is blocked. Unblocking restores its ability to sign in, subject to current permissions."
              : "Blocking revokes local access. This does not delete the account or its records."}
          </p>
          <Reason
            id="status-reason"
            label="Reason for access change"
            disabled={disabled}
          />
          <Button type="submit" variant="outline" disabled={disabled}>
            {account.blocked ? "Unblock account" : "Block account"}
          </Button>
        </form>
      </div>
      {actions.length > 0 ? (
        <form
          className="space-y-4 rounded-lg border border-border p-5"
          onSubmit={(event) => {
            event.preventDefault();
            const form = new FormData(event.currentTarget);
            const expiry = String(form.get("expires_at") ?? "");
            const payload = {
              ...common(form),
              action: String(form.get("action")),
              scope: {
                kind: scope,
                id:
                  scope === "platform"
                    ? ""
                    : String(form.get("scope_id") ?? "").trim(),
              },
              ...(expiry ? { expires_at: new Date(expiry).toISOString() } : {}),
            };
            void perform("grant", payload, (csrf, key) =>
              controller.client.grantPermission(csrf, account.id, payload, key),
            );
          }}
        >
          <h3 className="font-display text-2xl">Grant a scoped permission</h3>
          <p className="text-sm leading-7 text-muted-foreground">
            Reserved super-admin actions cannot be delegated. A permission does
            not make an unavailable feature available.
          </p>
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-2">
              <Label htmlFor="permission-action">Permission action</Label>
              <NativeSelect
                id="permission-action"
                name="action"
                disabled={disabled}
              >
                {actions.map((action) => (
                  <NativeSelectOption key={action} value={action}>
                    {action}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </div>
            <div className="space-y-2">
              <Label htmlFor="permission-scope">Permission scope</Label>
              <NativeSelect
                id="permission-scope"
                value={scope}
                disabled={disabled}
                onChange={(event) =>
                  setScope(event.target.value as Scope["kind"])
                }
              >
                {(permissions.role === "instructor"
                  ? ["course", "batch"]
                  : ["platform", "course", "batch"]
                ).map((value) => (
                  <NativeSelectOption key={value} value={value}>
                    {value}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </div>
            {scope !== "platform" && (
              <div className="space-y-2">
                <Label htmlFor="resource-id">Resource ID</Label>
                <Input
                  id="resource-id"
                  name="scope_id"
                  required
                  maxLength={100}
                  disabled={disabled}
                />
                <p className="text-xs text-muted-foreground">
                  Use the exact {scope} ID. The server verifies the resource and
                  allowed scope.
                </p>
              </div>
            )}
            <div className="space-y-2">
              <Label htmlFor="permission-expiry">
                Expires at (optional, local time)
              </Label>
              <Input
                id="permission-expiry"
                name="expires_at"
                type="datetime-local"
                disabled={disabled}
              />
            </div>
          </div>
          <Reason
            id="permission-reason"
            label="Reason for permission"
            disabled={disabled}
          />
          <Button type="submit" disabled={disabled}>
            Grant permission
          </Button>
        </form>
      ) : (
        <p className="rounded-lg bg-secondary/50 p-5 text-sm">
          {permissions.role === "student"
            ? "Students cannot receive staff permission grants."
            : "Super-admin authority is reserved to the role and is not delegated through grants."}
        </p>
      )}
      <div>
        <h3 className="font-display text-2xl">Permission history</h3>
        {permissions.grants.length === 0 ? (
          <p className="mt-4 text-sm text-muted-foreground">
            No explicit permission grants are recorded.
          </p>
        ) : (
          <ul className="mt-5 space-y-4">
            {permissions.grants.map((grant) => (
              <li
                key={grant.id}
                className="rounded-lg border border-border p-5"
              >
                <p className="break-all font-medium">{grant.action}</p>
                <p className="mt-2 break-all text-sm text-muted-foreground">
                  {grant.scope.kind}
                  {grant.scope.id ? `: ${grant.scope.id}` : ""}
                </p>
                <p className="mt-2 text-xs text-muted-foreground">
                  Starts {new Date(grant.starts_at).toLocaleString("en-IN")}.{" "}
                  {grant.expires_at
                    ? `Expires ${new Date(grant.expires_at).toLocaleString("en-IN")}.`
                    : "No scheduled expiry."}{" "}
                  {grant.revoked_at ? "Revoked." : "Not revoked."}
                </p>
                {!grant.revoked_at && (
                  <form
                    className="mt-4 space-y-3"
                    onSubmit={(event) => {
                      event.preventDefault();
                      const payload = common(new FormData(event.currentTarget));
                      void perform(`revoke:${grant.id}`, payload, (csrf, key) =>
                        controller.client.revokePermission(
                          csrf,
                          account.id,
                          grant.id,
                          payload,
                          key,
                        ),
                      );
                    }}
                  >
                    <Reason
                      id={`revoke-${grant.id}`}
                      label={`Reason to revoke ${grant.action}`}
                      disabled={disabled}
                    />
                    <Button type="submit" variant="outline" disabled={disabled}>
                      Revoke permission
                    </Button>
                  </form>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  );
}
function Reason({
  id,
  label,
  disabled,
}: {
  id: string;
  label: string;
  disabled: boolean;
}) {
  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        name="reason"
        required
        minLength={2}
        maxLength={1000}
        disabled={disabled}
      />
    </div>
  );
}
