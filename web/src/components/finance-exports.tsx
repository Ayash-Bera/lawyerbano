"use client";
import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import {
  exportInputSchema,
  type ExportInput,
  type FinanceExport,
} from "@/lib/finance-contract";
import { RequestError } from "./account";
import {
  FinanceGate,
  FinanceError,
  FinanceFeedback,
  FinanceEmpty,
  PageButtons,
  Status,
  useFinanceActions,
  useFinanceIdentity,
} from "./finance-controls";
import { DownloadButton } from "./finance-documents";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import type { ApiClient } from "@/lib/api";

export function FinanceExports() {
  return (
    <FinanceGate feature="payment_exports" exports returnTo="/staff/exports">
      <ExportWorkspace />
    </FinanceGate>
  );
}
function ExportWorkspace() {
  const { controller, key, assertCurrent, current } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>(),
    [scope, setScope] = useState(""),
    [dataset, setDataset] = useState("payments"),
    [from, setFrom] = useState(""),
    [to, setTo] = useState("");
  const [checking, setChecking] = useState(false),
    [error, setError] = useState<unknown>(),
    [review, setReview] = useState<{
      body: ExportInput;
      result: Awaited<ReturnType<ApiClient["exportAttempt"]>>;
    }>();
  const checkingRef = useRef(false);
  const scopes = useQuery({
    queryKey: [...key, "export-scopes"],
    queryFn: () => controller.request(() => controller.client.exportScopes()),
  });
  const history = useQuery({
    queryKey: [...key, "exports", cursor],
    queryFn: () => controller.request(() => controller.client.exports(cursor)),
  });
  const actions = useFinanceActions(
    async () => {
      await history.refetch({ throwOnError: true });
      if (review) {
        const result = await controller.request(() =>
          controller.client.exportAttempt(review.body),
        );
        assertCurrent();
        setReview({ body: review.body, result });
      }
    },
    review?.result.attempt?.status === "pending"
      ? review.result.attempt.operation_id
      : undefined,
  );
  const raw = {
    dataset,
    scope: scope !== "" ? scopes.data?.scopes[Number(scope)] : undefined,
    from,
    to,
  };
  const same = review && JSON.stringify(review.body) === JSON.stringify(raw);
  async function check() {
    if (checkingRef.current || actions.working) return;
    checkingRef.current = true;
    setChecking(true);
    setError(undefined);
    if (!actions.heldKey) setReview(undefined);
    try {
      const body = exportInputSchema.parse(raw);
      if (!scopes.data?.datasets.includes(body.dataset))
        throw new Error("Choose a dataset returned by the service.");
      const result = await controller.request(() =>
        controller.client.exportAttempt(body),
      );
      assertCurrent();
      setReview({ body, result });
    } catch (failure) {
      if (current()) setError(failure);
    } finally {
      checkingRef.current = false;
      if (current()) setChecking(false);
    }
  }
  async function create() {
    if (!same || !review?.result.allowed_actions.create_new) return;
    const body = review.body;
    await actions.run(
      (csrf, key) => controller.client.createExport(csrf, body, key),
      async () => {
        const result = await controller.request(() =>
          controller.client.exportAttempt(body),
        );
        assertCurrent();
        setReview({ body, result });
        if (!result.allowed_actions.create_new)
          throw new ApiError("operation_conflict", 409);
      },
    );
  }
  return (
    <div className="space-y-6">
      <section className="surface space-y-5 p-6">
        <h2 className="font-display text-3xl">Protected financial exports</h2>
        <p className="text-sm leading-7 text-muted-foreground">
          Choose only a scope currently granted to your account. Export
          permission does not grant access to staff contact or finance lists.
          Dates use Asia/Kolkata, with the end date excluded.
        </p>
        <p className="text-xs leading-6 text-muted-foreground">
          Up to 31 days and 10,000 rows. An oversized result fails instead of
          silently truncating. Files contain financial identifiers and amounts,
          without names, phone numbers, email addresses, bank details or dispute
          evidence.
        </p>
        {scopes.isPending ? (
          <p role="status">Checking export scopes...</p>
        ) : scopes.isError ? (
          <RequestError
            error={scopes.error}
            retry={() => void scopes.refetch()}
          />
        ) : scopes.data.scopes.length === 0 ? (
          <FinanceEmpty>No export scope is currently granted.</FinanceEmpty>
        ) : (
          <>
            <fieldset
              disabled={actions.busy || checking}
              className="grid gap-4 sm:grid-cols-2"
            >
              <div className="space-y-2">
                <Label htmlFor="export-dataset">Dataset</Label>
                <NativeSelect
                  id="export-dataset"
                  value={dataset}
                  onChange={(e) => setDataset(e.target.value)}
                >
                  {scopes.data.datasets.map((value) => (
                    <NativeSelectOption key={value}>{value}</NativeSelectOption>
                  ))}
                </NativeSelect>
              </div>
              <div className="space-y-2">
                <Label htmlFor="export-scope">Permitted scope</Label>
                <NativeSelect
                  id="export-scope"
                  value={scope}
                  onChange={(e) => setScope(e.target.value)}
                >
                  <NativeSelectOption value="">
                    Choose a permitted scope
                  </NativeSelectOption>
                  {scopes.data.scopes.map((item, index) => (
                    <NativeSelectOption
                      value={String(index)}
                      key={item.kind + item.id}
                    >
                      {item.kind}
                      {item.id ? `: ${item.id}` : ""}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
              </div>
              <div className="space-y-2">
                <Label htmlFor="export-from">From date (included)</Label>
                <Input
                  id="export-from"
                  type="date"
                  value={from}
                  onChange={(e) => setFrom(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="export-to">To date (excluded)</Label>
                <Input
                  id="export-to"
                  type="date"
                  value={to}
                  onChange={(e) => setTo(e.target.value)}
                />
              </div>
            </fieldset>
            <div className="flex flex-wrap gap-3">
              <Button
                variant="outline"
                disabled={checking || actions.working}
                onClick={() => void check()}
              >
                Check export availability
              </Button>
              {same && review.result.allowed_actions.create_new && (
                <Button
                  disabled={actions.busy || checking}
                  onClick={() => void create()}
                >
                  Create export
                </Button>
              )}
            </div>
          </>
        )}
        {error !== undefined && <FinanceError error={error} />}
        <FinanceFeedback actions={actions} />
        {same && review.result.attempt && (
          <div className="space-y-3">
            <p className="break-all text-sm">
              Existing request: {review.result.attempt.operation_id} (
              {review.result.attempt.status}).{" "}
              {review.result.allowed_actions.create_new
                ? "A fresh explicit request is allowed."
                : "A replacement is not permitted."}
            </p>
            {review.result.attempt.resource_id && (
              <ExactExport id={review.result.attempt.resource_id} />
            )}
          </div>
        )}
      </section>
      <section className="space-y-4">
        <h2 className="font-display text-2xl">Your export history</h2>
        {history.isPending ? (
          <p role="status">Loading owned export jobs...</p>
        ) : history.isError ? (
          <RequestError
            error={history.error}
            retry={() => void history.refetch()}
          />
        ) : (
          <>
            {history.data.exports.length === 0 ? (
              <FinanceEmpty>No export jobs on this page.</FinanceEmpty>
            ) : (
              history.data.exports.map((job) => (
                <ExportCard
                  key={job.id}
                  job={job}
                  reload={async () => {
                    await history.refetch({ throwOnError: true });
                  }}
                />
              ))
            )}
            <PageButtons
              cursor={cursor}
              next={history.data.next_cursor}
              onChange={setCursor}
            />
          </>
        )}
      </section>
    </div>
  );
}
function ExactExport({ id }: { id: string }) {
  const { controller, key } = useFinanceIdentity();
  const query = useQuery({
    queryKey: [...key, "export", id],
    queryFn: () =>
      controller.request(() => controller.client.financeExport(id)),
  });
  return query.isPending ? (
    <p role="status">Loading the existing export...</p>
  ) : query.isError ? (
    <RequestError error={query.error} retry={() => void query.refetch()} />
  ) : (
    <ExportCard
      job={query.data.export}
      reload={async () => {
        await query.refetch({ throwOnError: true });
      }}
    />
  );
}
function ExportCard({
  job,
  reload,
}: {
  job: FinanceExport;
  reload: () => Promise<void>;
}) {
  const { controller } = useFinanceIdentity();
  const actions = useFinanceActions(
    reload,
    job.operation_status === "pending"
      ? (job.last_operation_id ?? undefined)
      : undefined,
  );
  return (
    <section className="surface space-y-4 p-6">
      <div className="flex flex-wrap justify-between gap-3">
        <h3 className="font-display text-xl">{job.dataset} export</h3>
        <Status value={job.status} />
      </div>
      <p className="break-all text-xs text-muted-foreground">{job.id}</p>
      <p className="text-sm">
        {job.scope.kind} {job.scope.id}. {job.from} included to {job.to}{" "}
        excluded, Asia/Kolkata.
      </p>
      <p className="text-sm">Rows: {job.row_count ?? "Not confirmed"}</p>
      {job.error_code && (
        <p className="text-sm">Review: {job.error_code.replaceAll("_", " ")}</p>
      )}
      <FinanceFeedback actions={actions} />
      <div className="flex flex-wrap gap-3">
        {job.allowed_actions.download && (
          <DownloadButton
            mime="text/csv"
            filename={`${job.dataset}-${job.id}.csv`}
            request={(csrf, key) =>
              controller.client.exportDownload(csrf, job.id, key)
            }
          />
        )}
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload export
        </Button>
      </div>
    </section>
  );
}
