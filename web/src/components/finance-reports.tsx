"use client";
import Link from "next/link";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import {
  financeReasonSchema,
  formatSettlementMoney,
} from "@/lib/finance-contract";
import { isCanonicalId } from "@/lib/identifiers";
import { formatDate } from "@/lib/format";
import { RequestError } from "./account";
import {
  FinanceGate,
  FinanceFeedback,
  FinanceReason,
  FinanceEmpty,
  PageButtons,
  Status,
  useFinanceActions,
  useFinanceIdentity,
  words,
} from "./finance-controls";
import { Button, buttonVariants } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";

export function FinanceReports() {
  return (
    <FinanceGate feature="finance_reports" staff returnTo="/staff/finance">
      <ReportWorkspace />
    </FinanceGate>
  );
}
function ReportWorkspace() {
  const [date, setDate] = useState(() =>
    new Intl.DateTimeFormat("en-CA", {
      timeZone: "Asia/Kolkata",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
    }).format(new Date()),
  );
  const [draft, setDraft] = useState(date),
    [invalid, setInvalid] = useState(false);
  return (
    <div className="space-y-6">
      <section className="surface space-y-5 p-6">
        <h2 className="font-display text-3xl">
          Reconciliation and settlements
        </h2>
        <p className="text-sm leading-7 text-muted-foreground">
          Reconciliation checks recorded financial events. Settlement reports
          describe provider transfers, which can occur separately from a student
          payment.
        </p>
        <form
          className="flex flex-wrap items-end gap-4"
          onSubmit={(event) => {
            event.preventDefault();
            const parsed = z.iso.date().safeParse(draft);
            setInvalid(!parsed.success);
            if (parsed.success) setDate(parsed.data);
          }}
        >
          <div className="space-y-2">
            <Label htmlFor="report-date">Reporting date (Asia/Kolkata)</Label>
            <Input
              id="report-date"
              type="date"
              required
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
            />
          </div>
          <Button type="submit" variant="outline">
            Load reporting date
          </Button>
        </form>
        {invalid && <p role="alert">Choose a valid reporting date.</p>}
      </section>
      <ReconciliationReport key={date} date={date} />
      <Settlements />
    </div>
  );
}
function ReconciliationReport({ date }: { date: string }) {
  const { controller, key, canWrite } = useFinanceIdentity();
  const query = useQuery({
    queryKey: [...key, "reconciliation", date],
    queryFn: () =>
      controller.request(() => controller.client.reconciliation(date)),
  });
  const actions = useFinanceActions(
    async () => {
      await query.refetch({ throwOnError: true });
    },
    query.data?.operation_status === "pending"
      ? (query.data.last_operation_id ?? undefined)
      : undefined,
  );
  if (query.isPending)
    return <p role="status">Loading reconciliation report...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  return (
    <section className="surface space-y-5 p-6">
      <div className="flex flex-wrap justify-between gap-3">
        <h3 className="font-display text-2xl">Report for {query.data.date}</h3>
        <Status value={query.data.status} />
      </div>
      <p className="text-xs text-muted-foreground">
        Observed{" "}
        {query.data.observed_at
          ? formatDate(query.data.observed_at)
          : "not yet confirmed"}
        . Provider window verification may hold a report.
      </p>
      {query.data.exceptions.length === 0 ? (
        <FinanceEmpty>No exceptions are currently reported.</FinanceEmpty>
      ) : (
        <ul className="space-y-3 text-sm">
          {query.data.exceptions.map((item, index) => (
            <li key={index} className="rounded-lg border p-4">
              <p>{words(item.code)}</p>
              {item.order_id && (
                <p className="mt-2 break-all text-xs">
                  Order reference: {item.order_id}
                </p>
              )}
              {item.provider_id && (
                <p className="mt-2 break-all text-xs">
                  Provider reference: {item.provider_id}
                </p>
              )}
            </li>
          ))}
        </ul>
      )}
      <FinanceFeedback actions={actions} />
      <div className="flex flex-wrap gap-3">
        {canWrite && query.data.allowed_actions.reconcile && (
          <Button
            disabled={actions.busy}
            onClick={() =>
              void actions.run((csrf, key) =>
                controller.client.reconcileFinance(csrf, date, key),
              )
            }
          >
            Reconcile reporting date
          </Button>
        )}
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload report
        </Button>
      </div>
    </section>
  );
}
function Settlements() {
  const { controller, key } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "settlements", cursor],
    queryFn: () =>
      controller.request(() => controller.client.settlements(cursor)),
  });
  return (
    <section className="space-y-5">
      <h3 className="font-display text-2xl">Settlement evidence</h3>
      {query.isPending ? (
        <p role="status">Loading settlements...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : (
        <>
          {query.data.settlements.length === 0 ? (
            <FinanceEmpty>No settlement evidence is available.</FinanceEmpty>
          ) : (
            query.data.settlements.map((item) => (
              <section className="surface space-y-5 p-6" key={item.id}>
                <div className="flex flex-wrap justify-between gap-3">
                  <p className="break-all text-sm">
                    {item.provider_settlement_id}
                  </p>
                  <Status value={item.reconciliation_status} />
                </div>
                <p className="text-xs text-muted-foreground">
                  Provider status: {words(item.status)}. Currency:{" "}
                  {item.currency ?? "Not reported"}.
                </p>
                <dl className="grid gap-4 sm:grid-cols-2">
                  {[
                    ["Gross", item.gross_paise],
                    ["Fees", item.fees_paise],
                    ["Fee tax", item.fee_tax_paise],
                    ["Net (reported credit less debit)", item.net_paise],
                  ].map(([label, value]) => (
                    <div key={label}>
                      <dt className="text-xs text-muted-foreground">{label}</dt>
                      <dd className="mt-1 break-words text-sm font-medium">
                        {formatSettlementMoney(value, item.currency)}
                      </dd>
                    </div>
                  ))}
                </dl>
                <p className="text-xs text-muted-foreground">
                  {item.settled_at
                    ? `Settled ${formatDate(item.settled_at)}`
                    : "Bank arrival not confirmed"}
                </p>
                <p className="break-all text-xs text-muted-foreground">
                  Bank reference: {item.bank_reference ?? "Not reported"}
                </p>
              </section>
            ))
          )}
          <PageButtons
            cursor={cursor}
            next={query.data.next_cursor}
            onChange={setCursor}
          />
        </>
      )}
    </section>
  );
}
export function Disputes({ id }: { id?: string }) {
  if (id && !isCanonicalId(id))
    return <FinanceEmpty>This dispute reference is not valid.</FinanceEmpty>;
  return (
    <FinanceGate
      feature="finance_reports"
      staff
      returnTo={id ? `/staff/disputes/${id}` : "/staff/disputes"}
    >
      {id ? <DisputeDetail id={id} /> : <DisputeList />}
    </FinanceGate>
  );
}
function DisputeList() {
  const { controller, key } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "disputes", cursor],
    queryFn: () => controller.request(() => controller.client.disputes(cursor)),
  });
  return (
    <section className="surface space-y-5 p-6">
      <h2 className="font-display text-3xl">Disputes</h2>
      <p className="text-sm text-muted-foreground">
        Local review and access holds are separate from provider dispute
        resolution.
      </p>
      {query.isPending ? (
        <p role="status">Loading disputes...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : query.data.disputes.length === 0 ? (
        <FinanceEmpty>No disputes are currently recorded.</FinanceEmpty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Dispute</TableHead>
                <TableHead>Provider status</TableHead>
                <TableHead>Local review</TableHead>
                <TableHead>Respond by</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.disputes.map((item) => (
                <TableRow key={item.id}>
                  <TableCell>
                    <Link
                      className="underline"
                      href={`/staff/disputes/${item.id}`}
                    >
                      Review {item.id.slice(0, 8)}
                    </Link>
                  </TableCell>
                  <TableCell>{words(item.provider_status)}</TableCell>
                  <TableCell>
                    <Status value={item.review_status} />
                  </TableCell>
                  <TableCell>
                    {item.respond_by
                      ? formatDate(item.respond_by)
                      : "Not reported"}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <PageButtons
            cursor={cursor}
            next={query.data.next_cursor}
            onChange={setCursor}
          />
        </>
      )}
    </section>
  );
}
function DisputeDetail({ id }: { id: string }) {
  const { controller, key, canWrite } = useFinanceIdentity();
  const [reason, setReason] = useState("");
  const query = useQuery({
    queryKey: [...key, "dispute", id],
    queryFn: () => controller.request(() => controller.client.dispute(id)),
  });
  const actions = useFinanceActions(
    async () => {
      await query.refetch({ throwOnError: true });
    },
    query.data?.dispute.operation_status === "pending"
      ? (query.data.dispute.last_operation_id ?? undefined)
      : undefined,
  );
  if (query.isPending) return <p role="status">Loading dispute evidence...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  const dispute = query.data.dispute;
  async function action(
    name: "review" | "suspend" | "release_suspension" | "reconcile",
  ) {
    try {
      const body = {
        expected_revision: dispute.revision,
        ...(name === "reconcile"
          ? {}
          : { reason: financeReasonSchema.parse(reason) }),
        ...(name === "suspend" || name === "release_suspension"
          ? { decision: name }
          : {}),
      };
      await actions.run((csrf, key) =>
        controller.client.disputeAction(
          csrf,
          id,
          name === "suspend" || name === "release_suspension" ? "access" : name,
          body,
          key,
        ),
      );
    } catch (error) {
      actions.report(error);
    }
  }
  return (
    <div className="space-y-6">
      <Link
        className={buttonVariants({ variant: "outline" })}
        href="/staff/disputes"
      >
        All disputes
      </Link>
      <section className="surface space-y-5 p-6">
        <h2 className="font-display text-3xl">Dispute evidence and review</h2>
        <p className="text-sm leading-7 text-muted-foreground">
          Local review does not resolve the provider dispute. Refund processing
          is separate. No provider acceptance, contest or evidence-upload action
          is offered here.
        </p>
        <dl className="grid gap-4 text-sm sm:grid-cols-2">
          <div>
            <dt className="text-xs text-muted-foreground">Provider status</dt>
            <dd>{words(dispute.provider_status)}</dd>
          </div>
          <div>
            <dt className="text-xs text-muted-foreground">Local review</dt>
            <dd>
              <Status value={dispute.review_status} />
            </dd>
          </div>
          <div>
            <dt className="text-xs text-muted-foreground">Disputed amount</dt>
            <dd>
              {formatSettlementMoney(dispute.amount_paise, dispute.currency)}
            </dd>
          </div>
          <div>
            <dt className="text-xs text-muted-foreground">Response deadline</dt>
            <dd>
              {dispute.respond_by
                ? formatDate(dispute.respond_by)
                : "Not reported"}
            </dd>
          </div>
        </dl>
        <p className="text-sm">
          Access suspension for this case:{" "}
          {dispute.access_suspended ? "Active" : "Not applied"}.
        </p>
        <p className="text-xs text-muted-foreground">
          Releasing this suspension does not release other revocations, refund
          or admission holds.
        </p>
        {dispute.review_reason && (
          <p className="whitespace-pre-wrap text-sm">
            Review reason: {dispute.review_reason}
          </p>
        )}
        <div className="border-t pt-5">
          <h3 className="font-display text-xl">Recorded evidence</h3>
          <p className="mt-3 text-sm">
            Purchase consent:{" "}
            {dispute.evidence.purchase_consent ? "Recorded" : "Not recorded"}
          </p>
          <p className="mt-3 whitespace-pre-wrap text-sm leading-7">
            {dispute.evidence.delivery_summary ||
              "No delivery summary is recorded."}
          </p>
          {dispute.evidence.document_ids.length > 0 && (
            <ul className="mt-4 space-y-2 text-sm">
              {dispute.evidence.document_ids.map((doc) => (
                <li key={doc}>
                  <Link className="underline" href={`/staff/documents/${doc}`}>
                    Document {doc}
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </div>
        <FinanceFeedback actions={actions} />
        {canWrite && (
          <>
            <FinanceReason
              id="dispute-reason"
              value={reason}
              onChange={setReason}
            />
            <div className="flex flex-wrap gap-3">
              {dispute.allowed_actions.review && (
                <Button
                  disabled={actions.busy}
                  onClick={() => void action("review")}
                >
                  Mark reviewed
                </Button>
              )}
              {dispute.allowed_actions.suspend && (
                <Button
                  disabled={actions.busy}
                  variant="outline"
                  onClick={() => void action("suspend")}
                >
                  Suspend access for this case
                </Button>
              )}
              {dispute.allowed_actions.release_suspension && (
                <Button
                  disabled={actions.busy}
                  variant="outline"
                  onClick={() => void action("release_suspension")}
                >
                  Release this case suspension
                </Button>
              )}
              {dispute.allowed_actions.reconcile && (
                <Button
                  disabled={actions.busy}
                  variant="outline"
                  onClick={() => void action("reconcile")}
                >
                  Reconcile dispute
                </Button>
              )}
            </div>
          </>
        )}
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload dispute
        </Button>
      </section>
    </div>
  );
}
