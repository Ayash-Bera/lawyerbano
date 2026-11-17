"use client";
import Link from "next/link";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { canonicalIdSchema } from "@/lib/identifiers";
import {
  hostChangeSchema,
  hostReadinessSchema,
  type LiveHost,
} from "@/lib/live-contract";
import { formatDate } from "@/lib/format";
import { RequestError } from "./account";
import { indiaInput, indiaTimestamp } from "./catalogue-controls";
import {
  LiveGate,
  LiveEmpty,
  LiveFeedback,
  LiveField,
  LiveForm,
  PageButtons,
  Status,
  liveText,
  useLiveActions,
  useLiveCapabilities,
  useLiveIdentity,
  type LiveActions,
} from "./live-controls";
import { LivePicker } from "./live-schedule";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import { Label } from "./ui/label";
import { Button } from "./ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";

export function LiveHosts({ id }: { id?: string }) {
  return (
    <LiveGate staff path={`/staff/live-hosts${id ? `/${id}` : ""}`}>
      {id ? (
        canonicalIdSchema.safeParse(id).success ? (
          <HostDetail id={id} />
        ) : (
          <LiveEmpty>Host reference not found.</LiveEmpty>
        )
      ) : (
        <HostList />
      )}
    </LiveGate>
  );
}
function HostList() {
  const { controller, key, canWrite } = useLiveIdentity();
  const caps = useLiveCapabilities();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "hosts", cursor],
    queryFn: () =>
      controller.request(() => controller.client.liveHosts(cursor)),
  });
  const actions = useLiveActions(
    async () => {
      await query.refetch({ throwOnError: true });
    },
    undefined,
    { resource_kind: "host" },
  );
  return (
    <div className="space-y-7">
      <section className="surface space-y-5 p-6">
        <p className="eyebrow">Meeting ownership</p>
        <h2 className="font-display text-3xl">Live classroom hosts</h2>
        <p className="text-sm leading-7 text-muted-foreground">
          Each class uses a verified licensed owner. Capacity, recording and
          storage evidence must be current before a class can be provisioned.
        </p>
        {query.isPending ? (
          <p role="status">Loading hosts...</p>
        ) : query.isError ? (
          <RequestError
            error={query.error}
            retry={() => void query.refetch()}
          />
        ) : (
          <>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Host</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Capacity</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {query.data.hosts.map((host) => (
                  <TableRow key={host.id}>
                    <TableCell>
                      <Link
                        href={`/staff/live-hosts/${host.id}`}
                        className="underline"
                      >
                        {host.label}
                      </Link>
                    </TableCell>
                    <TableCell>
                      <Status value={host.status} />
                    </TableCell>
                    <TableCell>{host.capacity ?? "Not verified"}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            {!query.data.hosts.length && (
              <LiveEmpty>No meeting hosts are configured.</LiveEmpty>
            )}
            <PageButtons
              cursor={cursor}
              next={query.data.next_cursor}
              onChange={setCursor}
            />
          </>
        )}
      </section>
      <LiveFeedback actions={actions} />
      {(actions.heldKey || actions.receipt?.resource_id) && (
        <Link
          className="text-sm underline"
          href={`/staff/live-hosts/${actions.receipt?.resource_id ?? actions.heldKey}`}
        >
          Open the original host request
        </Link>
      )}
      {canWrite && caps.data?.schedule_changes && (
        <HostForm actions={actions} />
      )}
    </div>
  );
}
function HostDetail({ id }: { id: string }) {
  const { controller, key } = useLiveIdentity();
  const [recovery, setRecovery] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "host", id],
    queryFn: () => controller.request(() => controller.client.liveHost(id)),
  });
  const actions = useLiveActions(
    async () => {
      await query.refetch({ throwOnError: true });
    },
    recovery ??
      (query.data?.operation_status === "pending"
        ? (query.data.last_operation_id ?? undefined)
        : undefined),
    { resource_kind: "host", resource_id: id },
  );
  return (
    <div className="space-y-6">
      <Link className="text-sm underline" href="/staff/live-hosts">
        All hosts
      </Link>
      <LiveFeedback actions={actions} />
      {query.isPending ? (
        <p role="status">Loading host...</p>
      ) : query.isError ? (
        <div className="space-y-4">
          <RequestError
            error={query.error}
            retry={() => void actions.reloadCurrent()}
          />
          <Button variant="outline" onClick={() => setRecovery(id)}>
            Recover original host creation request
          </Button>
        </div>
      ) : (
        <HostRecord row={query.data} actions={actions} />
      )}
    </div>
  );
}
function HostRecord({ row, actions }: { row: LiveHost; actions: LiveActions }) {
  const { controller, canWrite } = useLiveIdentity();
  const caps = useLiveCapabilities();
  const fact = (value: boolean | null) =>
    value === null ? "Not verified" : value ? "Confirmed" : "Unavailable";
  return (
    <>
      <section className="surface space-y-5 p-6">
        <p className="eyebrow">Owned meeting host</p>
        <h2 className="font-display text-3xl">{row.label}</h2>
        <Status value={row.status} />
        <dl className="grid gap-5 text-sm sm:grid-cols-2">
          <div>
            <dt>Capacity including staff</dt>
            <dd>
              {row.capacity === null ? "Capacity not verified" : row.capacity}
            </dd>
          </div>
          <div>
            <dt>Cloud recording</dt>
            <dd>{fact(row.cloud_recording)}</dd>
          </div>
          <div>
            <dt>Recording consent</dt>
            <dd>{fact(row.recording_consent)}</dd>
          </div>
          <div>
            <dt>Recording storage</dt>
            <dd>{fact(row.storage_available)}</dd>
          </div>
          <div>
            <dt>Last verified</dt>
            <dd>
              {row.verified_at
                ? formatDate(row.verified_at)
                : "No current verification"}
            </dd>
          </div>
          <div>
            <dt>Host configuration</dt>
            <dd>{row.enabled ? "Enabled" : "Disabled"}</dd>
          </div>
        </dl>
      </section>
      {canWrite && caps.data?.schedule_changes && (
        <>
          <HostForm key={row.revision} row={row} actions={actions} />
          <LiveForm
            title="Record host readiness"
            submit="Record readiness"
            actions={actions}
            onSubmit={(form) => {
              const observed = indiaTimestamp(liveText(form, "observed_at"));
              if (
                Date.parse(observed) > Date.now() ||
                Date.now() - Date.parse(observed) > 15 * 60000
              )
                throw new Error(
                  "Use an observation from the last 15 minutes. The server verifies its own clock.",
                );
              const body = hostReadinessSchema.parse({
                expected_revision: row.revision,
                purchased_capacity: Number(liveText(form, "capacity")),
                storage_available: liveText(form, "storage") === "yes",
                observed_at: observed,
                approval_reference: liveText(form, "approval"),
                reason: liveText(form, "reason"),
              });
              void actions.run((csrf, key) =>
                controller.client.checkLiveHost(csrf, row.id, body, key),
              );
            }}
          >
            <LiveField
              name="capacity"
              label="Purchased capacity including staff"
              type="number"
              min="1"
              max="100000"
              step="1"
              required
            />
            <LiveField
              name="observed_at"
              label="Observed at (Asia/Kolkata)"
              type="datetime-local"
              required
              defaultValue={indiaInput(new Date().toISOString())}
              help="Evidence must be at most 15 minutes old according to the server."
            />
            <div className="space-y-2">
              <Label htmlFor="host-storage">Recording storage available</Label>
              <NativeSelect
                id="host-storage"
                name="storage"
                required
                defaultValue=""
              >
                <NativeSelectOption value="">
                  Choose from verified evidence
                </NativeSelectOption>
                <NativeSelectOption value="yes">Yes</NativeSelectOption>
                <NativeSelectOption value="no">No</NativeSelectOption>
              </NativeSelect>
            </div>
            <LiveField name="approval" label="Approval reference" required />
            <LiveField
              name="reason"
              label="Readiness reason"
              textarea
              required
            />
          </LiveForm>
        </>
      )}
    </>
  );
}
function HostForm({ row, actions }: { row?: LiveHost; actions: LiveActions }) {
  const { controller } = useLiveIdentity();
  return (
    <LiveForm
      title={row ? "Update host configuration" : "Add meeting host"}
      submit="Save host"
      actions={actions}
      onSubmit={(form) => {
        const body = hostChangeSchema.parse({
          expected_revision: row?.revision ?? 0,
          account_id: liveText(form, "account"),
          provider_user_id: liveText(form, "provider"),
          label: liveText(form, "label"),
          enabled: liveText(form, "enabled") === "yes",
          reason: liveText(form, "reason"),
        });
        void actions.run((csrf, key) =>
          controller.client.saveLiveHost(csrf, body, key, row?.id),
        );
      }}
    >
      {row ? (
        <LiveField
          name="account"
          label="Account reference"
          defaultValue={row.account_id}
          required
        />
      ) : (
        <LivePicker
          name="account"
          label="Account"
          lookup={async (q, cursor) => {
            const result = await controller.client.accounts({ q, cursor });
            return {
              options: result.accounts.map((account) => ({
                id: account.id,
                label: `${account.name || account.email} (${account.role})`,
              })),
              next_cursor: result.next_cursor,
            };
          }}
        />
      )}
      <LiveField
        name="label"
        label="Host label"
        defaultValue={row?.label}
        required
      />
      <LiveField
        name="provider"
        label="Verified meeting provider user reference"
        required
        help="Enter the verified owner reference. An email match alone does not establish ownership."
      />
      <div className="space-y-2">
        <Label htmlFor="host-enabled">Configuration state</Label>
        <NativeSelect
          id="host-enabled"
          name="enabled"
          defaultValue={row?.enabled ? "yes" : "no"}
        >
          <NativeSelectOption value="yes">Enabled</NativeSelectOption>
          <NativeSelectOption value="no">Disabled</NativeSelectOption>
        </NativeSelect>
      </div>
      <LiveField name="reason" label="Configuration reason" textarea required />
    </LiveForm>
  );
}
