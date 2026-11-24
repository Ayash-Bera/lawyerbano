"use client";
import Link from "next/link";
import { useId, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { canonicalIdSchema } from "@/lib/identifiers";
import {
  createClassSchema,
  rescheduleSchema,
  substituteSchema,
  reasonRequestSchema,
  type LiveClass,
  type ClassFilters,
} from "@/lib/live-contract";
import { formatDate } from "@/lib/format";
import { indiaInput, indiaTimestamp } from "./catalogue-controls";
import { RequestError } from "./account";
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
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";
export type LiveSpace = "student" | "instructor" | "staff";
export const liveBase = (space: LiveSpace) =>
  space === "staff" ? "/staff" : space === "instructor" ? "/teach" : "/learn";
export function LiveSchedule({ space }: { space: LiveSpace }) {
  return (
    <LiveGate staff={space === "staff"} path={`${liveBase(space)}/schedule`}>
      <ScheduleList space={space} />
    </LiveGate>
  );
}
function ScheduleList({ space }: { space: LiveSpace }) {
  const { controller, key, canWrite } = useLiveIdentity();
  const caps = useLiveCapabilities();
  const filterErrorId = useId();
  const [filters, setFilters] = useState<ClassFilters>({}),
    [error, setError] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "classes", space, filters],
    queryFn: () =>
      controller.request(() =>
        controller.client.liveClasses(space === "staff", filters),
      ),
  });
  const reload = async () => {
    await query.refetch({ throwOnError: true });
  };
  return (
    <div className="space-y-7">
      <section className="surface space-y-5 p-6 sm:p-8">
        <p className="eyebrow">Live learning</p>
        <h2 className="font-display text-3xl">Your class schedule</h2>
        <p className="max-w-2xl text-sm leading-7 text-muted-foreground">
          All times are shown in Asia/Kolkata. Students may enter 15 minutes
          before a scheduled class when current access permits. Host preparation
          does not begin teaching time.
        </p>
        <form
          aria-label="Filter schedule"
          aria-describedby={error ? filterErrorId : undefined}
          className="grid gap-4 sm:grid-cols-3"
          onSubmit={(event) => {
            event.preventDefault();
            const form = new FormData(event.currentTarget);
            try {
              const from = liveText(form, "from"),
                to = liveText(form, "to"),
                batch = liveText(form, "batch");
              if (!!from !== !!to) throw new Error("Provide both range dates.");
              const next = {
                batch_id: batch ? canonicalIdSchema.parse(batch) : undefined,
                from: from ? indiaTimestamp(from) : undefined,
                to: to ? indiaTimestamp(to) : undefined,
              };
              if (next.from && next.to && next.from >= next.to)
                throw new Error("The range end must follow its start.");
              setFilters(next);
              setError(undefined);
            } catch {
              setError(
                "Use a valid batch reference and an ordered date range with both start and end.",
              );
            }
          }}
        >
          <LiveField name="batch" label="Batch reference (optional)" />
          <LiveField
            name="from"
            label="From (Asia/Kolkata)"
            type="datetime-local"
          />
          <LiveField
            name="to"
            label="Until (Asia/Kolkata)"
            type="datetime-local"
          />
          <div className="sm:col-span-3">
            <Button type="submit" variant="outline">
              Apply filters
            </Button>
          </div>
        </form>
        {error && (
          <p id={filterErrorId} role="alert" className="text-sm text-destructive">
            {error}
          </p>
        )}
      </section>
      {query.isPending ? (
        <p role="status">Loading classes...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : (
        <section className="surface overflow-hidden p-5">
          {query.data.classes.length === 0 ? (
            <LiveEmpty>No classes match this view.</LiveEmpty>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Class</TableHead>
                  <TableHead>India time</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Recording</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {query.data.classes.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell>
                      <Link
                        className="font-medium underline underline-offset-4"
                        href={`${liveBase(space)}/schedule/${row.id}`}
                      >
                        {row.title}
                      </Link>
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      {formatDate(row.starts_at)}
                      <br />
                      <span className="text-xs text-muted-foreground">
                        Until {formatDate(row.ends_at)}
                      </span>
                    </TableCell>
                    <TableCell>
                      <Status value={row.state} />
                    </TableCell>
                    <TableCell>
                      <Status value={row.recording_status} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          <PageButtons
            cursor={filters.cursor}
            next={query.data.next_cursor}
            onChange={(cursor) => setFilters({ ...filters, cursor })}
          />
        </section>
      )}
      {space === "staff" && canWrite && caps.data?.schedule_changes && (
        <CreateClassForm reload={reload} />
      )}
    </div>
  );
}
type ChoicePage = {
  options: { id: string; label: string }[];
  next_cursor: string | null;
};
export function LivePicker({
  name,
  label,
  selected = "",
  optional = false,
  search = true,
  lookup,
}: {
  name: string;
  label: string;
  selected?: string;
  optional?: boolean;
  search?: boolean;
  lookup: (q: string, cursor?: string) => Promise<ChoicePage>;
}) {
  const { controller, key } = useLiveIdentity();
  const id = useId();
  const [q, setQ] = useState(""),
    [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "picker", name, q, cursor],
    queryFn: () => controller.request(() => lookup(q, cursor)),
  });
  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      {search && (
        <LiveField
          label={`Search ${label.toLowerCase()}`}
          name={`search-${name}`}
          type="search"
          value={q}
          onChange={(e) => {
            setQ(e.target.value);
            setCursor(undefined);
          }}
        />
      )}
      <NativeSelect
        id={id}
        name={name}
        defaultValue={selected}
        required={!optional}
        className="w-full"
        disabled={!query.data || query.isError}
      >
        <NativeSelectOption value="">
          {optional ? "No substitute" : "Select an option"}
        </NativeSelectOption>
        {selected &&
          !query.data?.options.some((option) => option.id === selected) && (
            <NativeSelectOption value={selected}>
              Current assignment ({selected})
            </NativeSelectOption>
          )}
        {query.data?.options.map((option) => (
          <NativeSelectOption key={option.id} value={option.id}>
            {option.label}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      {query.isPending && (
        <p role="status" className="text-xs">
          Loading choices...
        </p>
      )}
      {query.isError && (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      )}
      {query.data && (
        <div className="flex gap-2">
          {cursor && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              onClick={() => setCursor(undefined)}
            >
              First choices
            </Button>
          )}
          {query.data.next_cursor && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              onClick={() => setCursor(query.data.next_cursor!)}
            >
              More choices
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
function ProposalFields({ row }: { row?: LiveClass }) {
  const { controller } = useLiveIdentity();
  const instructors = async (q: string, cursor?: string) => {
    const result = await controller.client.catalogueInstructors({ q, cursor });
    return {
      options: result.instructors.map((i) => ({
        id: i.id,
        label: i.display_name,
      })),
      next_cursor: result.next_cursor,
    };
  };
  return (
    <>
      <LiveField
        name="title"
        label="Class title"
        required
        defaultValue={row?.title}
        help="Up to 200 characters."
      />
      <LivePicker
        name="host_account_id"
        label="Owned meeting host"
        selected={row?.host_account_id}
        search={false}
        lookup={async (_q, cursor) => {
          const result = await controller.client.liveHosts(cursor);
          return {
            options: result.hosts.map((host) => ({
              id: host.id,
              label: `${host.label} (${host.status})`,
            })),
            next_cursor: result.next_cursor,
          };
        }}
      />
      <LiveField
        name="starts_at"
        label="Starts (Asia/Kolkata)"
        type="datetime-local"
        required
        defaultValue={indiaInput(row?.starts_at)}
      />
      <LiveField
        name="ends_at"
        label="Ends (Asia/Kolkata)"
        type="datetime-local"
        required
        defaultValue={indiaInput(row?.ends_at)}
      />
      <LivePicker
        name="instructor_id"
        label="Primary instructor"
        selected={row?.instructor_id}
        lookup={instructors}
      />
      <LivePicker
        name="substitute_id"
        label="Substitute instructor"
        selected={row?.substitute_id ?? ""}
        optional
        lookup={instructors}
      />
    </>
  );
}
const proposalFrom = (form: FormData) => ({
  title: liveText(form, "title"),
  starts_at: indiaTimestamp(liveText(form, "starts_at")),
  ends_at: indiaTimestamp(liveText(form, "ends_at")),
  host_account_id: liveText(form, "host_account_id"),
  instructor_id: liveText(form, "instructor_id"),
  substitute_id: liveText(form, "substitute_id") || null,
  reason: liveText(form, "reason"),
});
function CreateClassForm({ reload }: { reload: () => Promise<void> }) {
  const { controller, assertCurrent } = useLiveIdentity();
  const actions = useLiveActions(reload, undefined, { resource_kind: "class" });
  return (
    <section className="space-y-5">
      <LiveFeedback actions={actions} />
      {(actions.heldKey || actions.receipt?.resource_id) && (
        <Link
          className="text-sm underline"
          href={`/staff/schedule/${actions.receipt?.resource_id ?? actions.heldKey}`}
        >
          Open this class or recover its original request
        </Link>
      )}
      <LiveForm
        title="Schedule a class"
        submit="Schedule class"
        actions={actions}
        onSubmit={(form) => {
          const batchId = canonicalIdSchema.parse(liveText(form, "batch_id"));
          const body = createClassSchema.parse(proposalFrom(form));
          void actions.run(
            (csrf, key) =>
              controller.client.createClass(csrf, batchId, body, key),
            async () => {
              const caps = await controller.client.capabilities();
              assertCurrent();
              if (!caps.schedule_changes)
                throw new Error("Scheduling changes are unavailable.");
            },
          );
        }}
      >
        <LivePicker
          name="batch_id"
          label="Course and batch"
          lookup={async (q, cursor) => {
            const result = await controller.client.staffCourses({
              q,
              cursor,
              status: "all",
            });
            return {
              options: result.courses.flatMap((course) =>
                course.batches.map((batch) => ({
                  id: batch.id,
                  label: `${course.title} / ${batch.title}`,
                })),
              ),
              next_cursor: result.next_cursor,
            };
          }}
        />
        <ProposalFields />
        <LiveField
          name="reason"
          label="Reason for scheduling"
          textarea
          required
          help="3 to 500 characters. Host reservations include 30 minutes of preparation."
        />
      </LiveForm>
    </section>
  );
}
export function ClassChangeForms({
  row,
  actions,
}: {
  row: LiveClass;
  actions: LiveActions;
}) {
  const { controller, canWrite } = useLiveIdentity();
  const caps = useLiveCapabilities();
  const choices = (
    ["reschedule", "replace", "substitute", "cancel", "reconcile"] as const
  ).filter((action) => row.allowed_actions[action]);
  const [selected, setSelected] = useState<string>(choices[0] ?? "");
  const action = choices.find((value) => value === selected) ?? choices[0];
  const selectId = useId();
  if (!canWrite || !caps.data?.schedule_changes || !action) return null;
  return (
    <section className="space-y-4">
      {actions.receipt?.resource_id &&
        actions.receipt.resource_id !== row.id && (
          <Link
            className="text-sm underline"
            href={`/staff/schedule/${actions.receipt.resource_id}`}
          >
            View replacement request
          </Link>
        )}
      <Label htmlFor={selectId}>Scheduling action</Label>
      <NativeSelect
        id={selectId}
        value={action}
        onChange={(e) => setSelected(e.target.value)}
        disabled={actions.busy}
      >
        {choices.map((value) => (
          <NativeSelectOption key={value} value={value}>
            {value[0].toUpperCase() + value.slice(1)}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      <LiveForm
        key={`${row.revision}:${action}`}
        title={`${action[0].toUpperCase() + action.slice(1)} class`}
        submit={`Request ${action}`}
        actions={actions}
        onSubmit={(form) => {
          const common = {
            expected_revision: row.revision,
            reason: liveText(form, "reason"),
          };
          const body =
            action === "reschedule" || action === "replace"
              ? rescheduleSchema.parse({ ...proposalFrom(form), ...common })
              : action === "substitute"
                ? substituteSchema.parse({
                    ...common,
                    substitute_id: liveText(form, "substitute_id") || null,
                    effective_from: indiaTimestamp(
                      liveText(form, "effective_from"),
                    ),
                    effective_until: indiaTimestamp(
                      liveText(form, "effective_until"),
                    ),
                  })
                : reasonRequestSchema.parse(common);
          void actions.run(
            (csrf, key) =>
              controller.client.changeClass(csrf, row.id, action, body, key),
            undefined,
            action === "replace",
          );
        }}
      >
        {(action === "reschedule" || action === "replace") && (
          <ProposalFields row={row} />
        )}
        {action === "substitute" && (
          <>
            <LivePicker
              name="substitute_id"
              label="Substitute instructor"
              optional
              selected={row.substitute_id ?? ""}
              lookup={async (q, cursor) => {
                const result = await controller.client.catalogueInstructors({
                  q,
                  cursor,
                });
                return {
                  options: result.instructors.map((person) => ({
                    id: person.id,
                    label: person.display_name,
                  })),
                  next_cursor: result.next_cursor,
                };
              }}
            />
            <LiveField
              name="effective_from"
              label="Effective from (Asia/Kolkata)"
              type="datetime-local"
              required
            />
            <LiveField
              name="effective_until"
              label="Effective until (Asia/Kolkata)"
              type="datetime-local"
              required
            />
          </>
        )}
        <LiveField
          name="reason"
          label="Reason"
          textarea
          required
          help="3 to 500 characters. A confirmed receipt does not establish provider completion."
        />
      </LiveForm>
    </section>
  );
}
