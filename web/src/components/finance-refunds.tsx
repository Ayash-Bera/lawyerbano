"use client";
import Link from "next/link";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { isCanonicalId } from "@/lib/identifiers";
import {
  financeReasonSchema,
  refundDecisionSchema,
  type Refund,
  type RefundView,
} from "@/lib/finance-contract";
import { parseRupees } from "@/lib/catalogue-money";
import { formatDate, formatMoney } from "@/lib/format";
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
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";

export function OwnedRefunds({ orderId }: { orderId: string }) {
  if (!isCanonicalId(orderId))
    return <FinanceEmpty>This order reference is not valid.</FinanceEmpty>;
  return (
    <FinanceGate feature="refunds" returnTo={`/orders/${orderId}/refunds`}>
      <OwnedRefundRecords orderId={orderId} />
    </FinanceGate>
  );
}
function OwnedRefundRecords({ orderId }: { orderId: string }) {
  const { controller, key, assertCurrent } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const [reason, setReason] = useState("");
  const query = useQuery({
    queryKey: [...key, "order-refunds", orderId, cursor],
    queryFn: () =>
      controller.request(() => controller.client.orderRefunds(orderId, cursor)),
  });
  const currentId = query.data?.current_request_id;
  const current = useQuery({
    queryKey: [...key, "current-refund", currentId],
    enabled: !!currentId,
    queryFn: () =>
      controller.request(() => controller.client.refund(currentId!)),
  });
  const actions = useFinanceActions(
    async () => {
      await query.refetch({ throwOnError: true });
      if (currentId) await current.refetch({ throwOnError: true });
    },
    current.data?.refund.operation_status === "pending"
      ? (current.data.refund.last_operation_id ?? undefined)
      : undefined,
  );
  if (query.isPending)
    return <p role="status">Loading purchased policy and refund records...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  const view = query.data;
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    let parsed: string;
    try {
      parsed = financeReasonSchema.parse(reason);
    } catch (error) {
      actions.report(error);
      return;
    }
    await actions.run(
      (csrf, id) =>
        controller.client.requestRefund(csrf, orderId, { reason: parsed }, id),
      async () => {
        const latest = await controller.request(() =>
          controller.client.orderRefunds(orderId),
        );
        assertCurrent();
        if (!latest.allowed_actions.request) {
          await query.refetch({ throwOnError: true });
          throw new ApiError("refund_state_conflict", 409);
        }
      },
    );
  }
  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Link
          href={`/orders/${orderId}`}
          className={buttonVariants({ variant: "outline" })}
        >
          Back to order
        </Link>
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload refund records
        </Button>
      </div>
      <RefundPolicy view={view} />
      <FinanceFeedback actions={actions} />
      {view.review_reasons.length > 0 && (
        <p className="rounded-lg border p-4 text-sm">
          Review required: {view.review_reasons.map(words).join(", ")}
        </p>
      )}
      {currentId &&
        (current.isPending ? (
          <p role="status">Checking the current refund request...</p>
        ) : current.isError ? (
          <RequestError
            error={current.error}
            retry={() => void current.refetch()}
          />
        ) : (
          current.data && (
            <section className="surface p-6">
              <h2 className="mb-5 font-display text-2xl">
                Current refund request
              </h2>
              <RefundFacts refund={current.data.refund} />
            </section>
          )
        ))}
      {view.allowed_actions.request && (!currentId || current.isSuccess) && (
        <form
          aria-label="Request a refund"
          onSubmit={submit}
          className="surface space-y-5 p-6"
        >
          <h2 className="font-display text-2xl">Request a policy review</h2>
          <p className="text-sm text-muted-foreground">
            A request does not approve or process a refund. The purchased policy
            above guides the manual decision.
          </p>
          <FinanceReason
            id="refund-request-reason"
            label="Refund request reason"
            value={reason}
            onChange={setReason}
          />
          <Button type="submit" disabled={actions.busy}>
            Send refund request
          </Button>
        </form>
      )}
      <section>
        <h2 className="mb-4 font-display text-2xl">Request history</h2>
        {view.refunds.length === 0 ? (
          <FinanceEmpty>No refund requests on this page.</FinanceEmpty>
        ) : (
          <div className="space-y-4">
            {view.refunds.map((refund) => (
              <section key={refund.id} className="surface p-6">
                <RefundFacts refund={refund} />
              </section>
            ))}
          </div>
        )}
        <PageButtons
          cursor={cursor}
          next={view.next_cursor}
          onChange={setCursor}
        />
      </section>
    </div>
  );
}
function RefundPolicy({ view }: { view: RefundView }) {
  return (
    <section className="surface p-6">
      <p className="eyebrow">Purchased policy</p>
      <p className="mt-4 whitespace-pre-wrap text-sm leading-7">
        {view.policy.terms}
      </p>
      <p className="mt-2 break-all text-xs text-muted-foreground">
        Version {view.policy.version_id}
      </p>
      <dl className="mt-6 grid grid-cols-2 gap-4 lg:grid-cols-4">
        {[
          ["Captured", view.balance.captured_paise],
          ["Processed refunds", view.balance.processed_paise],
          ["Reserved", view.balance.reserved_paise],
          ["Available", view.balance.available_paise],
        ].map(([label, amount]) => (
          <div key={label}>
            <dt className="text-xs text-muted-foreground">{label}</dt>
            <dd className="mt-1 font-semibold">
              {formatMoney(amount as number)}
            </dd>
          </div>
        ))}
      </dl>
    </section>
  );
}
function RefundFacts({ refund }: { refund: Refund }) {
  return (
    <div className="space-y-4">
      <p className="break-all text-xs text-muted-foreground">
        Request {refund.id}
      </p>
      <p className="whitespace-pre-wrap text-sm">{refund.reason}</p>
      <dl className="grid gap-5 sm:grid-cols-2 lg:grid-cols-4">
        <div>
          <dt className="mb-2 text-xs text-muted-foreground">Approval</dt>
          <dd>
            <Status value={refund.approval_status} />
          </dd>
        </div>
        <div>
          <dt className="mb-2 text-xs text-muted-foreground">
            Provider processing
          </dt>
          <dd>
            <Status value={refund.execution_status} />
          </dd>
        </div>
        <div>
          <dt className="mb-2 text-xs text-muted-foreground">
            Approved amount
          </dt>
          <dd>
            {refund.amount_paise === null
              ? "Not decided"
              : formatMoney(refund.amount_paise)}
          </dd>
        </div>
        <div>
          <dt className="mb-2 text-xs text-muted-foreground">
            Effective learning access treatment
          </dt>
          <dd>
            <Status value={refund.effective_access} />
          </dd>
        </div>
      </dl>
      <p className="text-xs leading-6 text-muted-foreground">
        Requested treatment: {refund.access_treatment ?? "Not decided"}. A
        pending or failed refund does not change learning access. Treatment
        applies only to the matching processed refund.
      </p>
      {refund.decision && (
        <p className="whitespace-pre-wrap text-sm">
          Decision reason: {refund.decision.reason}
        </p>
      )}
      <p className="text-xs text-muted-foreground">
        Updated {formatDate(refund.updated_at)}
        {refund.processed_at
          ? `. Processed ${formatDate(refund.processed_at)}`
          : ""}
      </p>
    </div>
  );
}
export function StaffRefunds({ id }: { id?: string }) {
  if (id && !isCanonicalId(id))
    return <FinanceEmpty>This refund reference is not valid.</FinanceEmpty>;
  return (
    <FinanceGate
      feature="refunds"
      staff
      returnTo={id ? `/staff/refunds/${id}` : "/staff/refunds"}
    >
      {id ? <StaffRefundDetail id={id} /> : <StaffRefundList />}
    </FinanceGate>
  );
}
function StaffRefundList() {
  const { controller, key } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const [filter, setFilter] = useState("");
  const query = useQuery({
    queryKey: [...key, "refunds", cursor, filter],
    queryFn: () =>
      controller.request(() => controller.client.staffRefunds(cursor, filter)),
  });
  return (
    <section className="surface space-y-6 p-6">
      <h2 className="font-display text-3xl">Refund requests</h2>
      <p className="text-sm text-muted-foreground">
        Approval, reserved funds and provider processing are reviewed
        separately. Only super admin can make decisions.
      </p>
      <div className="max-w-xs space-y-2">
        <Label htmlFor="refund-filter">Approval status</Label>
        <NativeSelect
          id="refund-filter"
          value={filter}
          onChange={(e) => {
            setFilter(e.target.value);
            setCursor(undefined);
          }}
        >
          <NativeSelectOption value="">All statuses</NativeSelectOption>
          {["requested", "approved", "rejected", "canceled"].map((value) => (
            <NativeSelectOption key={value}>{value}</NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      {query.isPending ? (
        <p role="status">Loading refund requests...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : query.data.refunds.length === 0 ? (
        <FinanceEmpty>No refund requests match this view.</FinanceEmpty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Request</TableHead>
                <TableHead>Approval</TableHead>
                <TableHead>Processing</TableHead>
                <TableHead>Amount</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.refunds.map((refund) => (
                <TableRow key={refund.id}>
                  <TableCell>
                    <Link
                      className="underline"
                      href={`/staff/refunds/${refund.id}`}
                    >
                      Review {refund.id.slice(0, 8)}
                    </Link>
                  </TableCell>
                  <TableCell>
                    <Status value={refund.approval_status} />
                  </TableCell>
                  <TableCell>
                    <Status value={refund.execution_status} />
                  </TableCell>
                  <TableCell>
                    {refund.amount_paise === null
                      ? "Not decided"
                      : formatMoney(refund.amount_paise)}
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
function StaffRefundDetail({ id }: { id: string }) {
  const { controller, key, canWrite } = useFinanceIdentity();
  const [reason, setReason] = useState(""),
    [amount, setAmount] = useState(""),
    [treatment, setTreatment] = useState("");
  const query = useQuery({
    queryKey: [...key, "refund", id],
    queryFn: () => controller.request(() => controller.client.refund(id)),
  });
  const orderId = query.data?.refund.order_id;
  const policy = useQuery({
    queryKey: [...key, "refund-policy", orderId],
    enabled: !!orderId,
    queryFn: () =>
      controller.request(() => controller.client.orderRefunds(orderId!)),
  });
  const actions = useFinanceActions(
    async () => {
      await query.refetch({ throwOnError: true });
      await policy.refetch({ throwOnError: true });
    },
    query.data?.refund.operation_status === "pending"
      ? (query.data.refund.last_operation_id ?? undefined)
      : undefined,
  );
  if (query.isPending) return <p role="status">Loading refund request...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  const refund = query.data.refund;
  async function decide(decision: "approve" | "reject") {
    try {
      const body = refundDecisionSchema.parse({
        expected_revision: refund.revision,
        decision,
        reason,
        ...(decision === "approve"
          ? { amount_paise: parseRupees(amount), access_treatment: treatment }
          : {}),
      });
      if (body.decision === "approve") {
        if (!policy.data)
          throw new Error("Load the current refundable balance first.");
        if (body.amount_paise > policy.data.balance.available_paise)
          throw new Error(
            "The approval exceeds the available refundable balance.",
          );
        if (
          BigInt(body.amount_paise) +
            BigInt(policy.data.balance.processed_paise) >=
            BigInt(policy.data.balance.captured_paise) &&
          body.access_treatment !== "revoke"
        )
          throw new Error("A full remaining refund requires revoke treatment.");
      }
      await actions.run((csrf, key) =>
        controller.client.decideRefund(csrf, id, body, key),
      );
    } catch (error) {
      actions.report(error);
    }
  }
  async function action(name: "cancel" | "execute" | "reconcile") {
    try {
      const body = {
        expected_revision: refund.revision,
        ...(name === "cancel"
          ? { reason: financeReasonSchema.parse(reason) }
          : {}),
      };
      await actions.run((csrf, key) =>
        controller.client.refundAction(csrf, id, name, body, key),
      );
    } catch (error) {
      actions.report(error);
    }
  }
  return (
    <div className="space-y-6">
      <Link
        href="/staff/refunds"
        className={buttonVariants({ variant: "outline" })}
      >
        All refund requests
      </Link>
      <section className="surface p-6">
        <h2 className="mb-6 font-display text-3xl">Review refund</h2>
        <RefundFacts refund={refund} />
      </section>
      {policy.isPending ? (
        <p role="status">Loading purchased policy and locked balance...</p>
      ) : policy.isError ? (
        <RequestError
          error={policy.error}
          retry={() => void policy.refetch()}
        />
      ) : (
        <RefundPolicy view={policy.data} />
      )}
      <FinanceFeedback actions={actions} />
      {canWrite && (
        <section className="surface space-y-5 p-6">
          <h3 className="font-display text-2xl">Permitted actions</h3>
          <p className="text-sm leading-7 text-muted-foreground">
            An approval reserves the amount. Execution can remain unavailable
            until the provider and recovery services are ready. Unknown
            execution must resume the original refund.
          </p>
          {(refund.allowed_actions.approve ||
            refund.allowed_actions.reject ||
            refund.allowed_actions.cancel) && (
            <FinanceReason
              id="refund-decision-reason"
              label="Decision reason"
              value={reason}
              onChange={setReason}
            />
          )}
          <div className="grid gap-4 sm:grid-cols-2">
            {refund.allowed_actions.approve && (
              <>
                <div className="space-y-2">
                  <Label htmlFor="refund-amount">Approval amount (INR)</Label>
                  <Input
                    id="refund-amount"
                    inputMode="decimal"
                    value={amount}
                    onChange={(e) => setAmount(e.target.value)}
                    placeholder="Minimum 1.00"
                  />
                </div>
                <div className="space-y-2">
                  <Label htmlFor="refund-treatment">Access treatment</Label>
                  <NativeSelect
                    id="refund-treatment"
                    value={treatment}
                    onChange={(e) => setTreatment(e.target.value)}
                  >
                    <NativeSelectOption value="">
                      Choose explicitly
                    </NativeSelectOption>
                    <NativeSelectOption value="retain">
                      Retain learning access
                    </NativeSelectOption>
                    <NativeSelectOption value="revoke">
                      Revoke learning access
                    </NativeSelectOption>
                  </NativeSelect>
                </div>
              </>
            )}
          </div>
          <div className="flex flex-wrap gap-3">
            {refund.allowed_actions.approve && (
              <Button
                disabled={actions.busy || !policy.isSuccess}
                onClick={() => void decide("approve")}
              >
                Approve refund
              </Button>
            )}
            {refund.allowed_actions.reject && (
              <Button
                variant="outline"
                disabled={actions.busy}
                onClick={() => void decide("reject")}
              >
                Reject request
              </Button>
            )}
            {refund.allowed_actions.cancel && (
              <Button
                variant="outline"
                disabled={actions.busy}
                onClick={() => void action("cancel")}
              >
                Cancel before dispatch
              </Button>
            )}
            {refund.allowed_actions.execute && (
              <Button
                disabled={actions.busy}
                onClick={() => void action("execute")}
              >
                {refund.execution_status === "unknown"
                  ? "Resume original refund"
                  : "Execute approved refund"}
              </Button>
            )}
            {refund.allowed_actions.reconcile && (
              <Button
                variant="outline"
                disabled={actions.busy}
                onClick={() => void action("reconcile")}
              >
                Reconcile original refund
              </Button>
            )}
          </div>
          {!Object.values(refund.allowed_actions).some(Boolean) && (
            <FinanceEmpty>
              No refund action is currently available.
            </FinanceEmpty>
          )}
        </section>
      )}
    </div>
  );
}
