"use client";

import { formatDate, formatMoney } from "@/lib/format";
import { formatSettlementMoney } from "@/lib/finance-contract";
import type { FinanceReportSnapshot, RefundReviewSnapshot, ReviewProps } from "./purchase-review-contract";
import { EvidenceField, RecordStatus, ReviewFrame } from "./purchase-review";
import { Card, CardContent, CardHeader, CardTitle } from "./ui/card";
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from "./ui/table";

export function RefundReview(props: ReviewProps<RefundReviewSnapshot>) {
  return (
    <ReviewFrame {...props} title="Refund review" description="Review the purchased policy, recorded refund amounts and execution evidence. This view cannot approve or submit a refund.">
      {(data) => <>
        <Card>
          <CardHeader><CardTitle>Purchased policy and balance</CardTitle></CardHeader>
          <CardContent className="space-y-5">
            <dl className="grid gap-4 sm:grid-cols-2">
              <EvidenceField label="Order reference">{data.order_id}</EvidenceField>
              <EvidenceField label="Policy version">{data.policy.version_id}</EvidenceField>
              <EvidenceField label="Recorded captured amount">{formatMoney(data.balance.captured_paise)}</EvidenceField>
              <EvidenceField label="Processed refunds">{formatMoney(data.balance.processed_paise)}</EvidenceField>
              <EvidenceField label="Reserved for refunds">{formatMoney(data.balance.reserved_paise)}</EvidenceField>
              <EvidenceField label="Available balance">{formatMoney(data.balance.available_paise)}</EvidenceField>
            </dl>
            <p className="whitespace-pre-wrap text-sm leading-7">{data.policy.terms}</p>
            <p className="text-sm text-muted-foreground">Available balance does not establish refund eligibility or approval.</p>
            {data.current_request_id && <p className="break-all text-sm">Current request reference: {data.current_request_id}</p>}
            {data.review_reasons.length > 0 && <ul aria-label="Refund review reasons" className="list-disc space-y-1 pl-5 text-sm">{data.review_reasons.map((reason, index) => <li key={index}>{reason.replaceAll("_", " ")}</li>)}</ul>}
          </CardContent>
        </Card>
        {data.refunds.length === 0 ? <p className="rounded-lg border p-6">No refund requests are recorded on this page.</p> : (
          <ul className="space-y-4">{data.refunds.map((refund) => <li key={refund.id}>
            <Card>
              <CardHeader><CardTitle>Refund request</CardTitle></CardHeader>
              <CardContent className="space-y-5">
                <dl className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                  <EvidenceField label="Refund reference">{refund.id}</EvidenceField>
                  <EvidenceField label="Refund policy version">{refund.policy_version_id}</EvidenceField>
                  <EvidenceField label="Record revision">{refund.revision}</EvidenceField>
                  <EvidenceField label="Approval status"><RecordStatus value={refund.approval_status} /></EvidenceField>
                  <EvidenceField label="Execution status"><RecordStatus value={refund.execution_status} /></EvidenceField>
                  <EvidenceField label="Recorded refund amount">{refund.amount_paise === null ? "Not determined" : formatMoney(refund.amount_paise)}</EvidenceField>
                  <EvidenceField label="Proposed access treatment">{refund.access_treatment ?? "Not determined"}</EvidenceField>
                  <EvidenceField label="Effective access"><RecordStatus value={refund.effective_access} /></EvidenceField>
                  <EvidenceField label="Operation status"><RecordStatus value={refund.operation_status} /></EvidenceField>
                  <EvidenceField label="Operation reference">{refund.last_operation_id ?? "Not recorded"}</EvidenceField>
                  <EvidenceField label="Provider refund reference">{refund.provider_refund_id ?? "Not recorded"}</EvidenceField>
                  <EvidenceField label="Processed at">{refund.processed_at ? formatDate(refund.processed_at) : "Not confirmed"}</EvidenceField>
                </dl>
                <dl className="space-y-4">
                  <EvidenceField label="Request reason"><p className="whitespace-pre-wrap">{refund.reason}</p></EvidenceField>
                  <EvidenceField label="Recorded decision">{refund.decision ? <><p className="whitespace-pre-wrap">{refund.decision.reason}</p><p className="mt-1 text-xs">{formatDate(refund.decision.decided_at)}</p></> : "No decision recorded"}</EvidenceField>
                </dl>
              </CardContent>
            </Card>
          </li>)}</ul>
        )}
        {data.next_cursor !== null && <p role="status" className="text-sm text-muted-foreground">More refunds exist beyond this page.</p>}
      </>}
    </ReviewFrame>
  );
}

export function FinanceReportReview(props: ReviewProps<FinanceReportSnapshot>) {
  return (
    <ReviewFrame {...props} title="Finance report review" description="Inspect recorded reconciliation and settlement evidence. A completed read is not accounting or legal approval.">
      {({ reconciliation, settlements, next_cursor }) => <>
        <Card>
          <CardHeader><CardTitle>Reconciliation for {reconciliation.date}</CardTitle></CardHeader>
          <CardContent className="space-y-5">
            <dl className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <EvidenceField label="Reporting timezone">{reconciliation.timezone}</EvidenceField>
              <EvidenceField label="Reconciliation status"><RecordStatus value={reconciliation.status} /></EvidenceField>
              <EvidenceField label="Observed at">{reconciliation.observed_at ? formatDate(reconciliation.observed_at) : "Not observed"}</EvidenceField>
              <EvidenceField label="Operation status"><RecordStatus value={reconciliation.operation_status} /></EvidenceField>
              <EvidenceField label="Operation reference">{reconciliation.last_operation_id ?? "Not recorded"}</EvidenceField>
              <EvidenceField label="Record revision">{reconciliation.revision}</EvidenceField>
            </dl>
            {reconciliation.exceptions.length === 0 ? <p className="text-sm">No exceptions are recorded in this snapshot.</p> : <ul aria-label="Reconciliation exceptions" className="space-y-3">{reconciliation.exceptions.map((exception, index) => <li key={index} className="rounded-lg border p-4 text-sm">
              <p>{exception.code.replaceAll("_", " ")}</p>
              {exception.order_id && <p className="mt-2 break-all">Order reference: {exception.order_id}</p>}
              {exception.provider_id && <p className="mt-2 break-all">Provider reference: {exception.provider_id}</p>}
            </li>)}</ul>}
          </CardContent>
        </Card>
        <Card>
          <CardHeader><CardTitle>Settlement evidence</CardTitle></CardHeader>
          <CardContent>
            {settlements.length === 0 ? <p className="text-sm">No settlements are recorded on this page.</p> : <Table>
              <TableCaption>Recorded provider transfers. These amounts do not establish individual course enrollment.</TableCaption>
              <TableHeader><TableRow>{["Settlement", "Status", "Gross", "Fees", "Fee tax", "Net", "Reconciliation", "Settled at", "Observed at"].map((label) => <TableHead key={label} scope="col">{label}</TableHead>)}</TableRow></TableHeader>
              <TableBody>{settlements.map((settlement) => <TableRow key={settlement.id}>
                <TableCell>{settlement.provider_settlement_id}</TableCell>
                <TableCell><RecordStatus value={settlement.status} /></TableCell>
                <TableCell>{formatSettlementMoney(settlement.gross_paise, settlement.currency)}</TableCell>
                <TableCell>{formatSettlementMoney(settlement.fees_paise, settlement.currency)}</TableCell>
                <TableCell>{formatSettlementMoney(settlement.fee_tax_paise, settlement.currency)}</TableCell>
                <TableCell>{formatSettlementMoney(settlement.net_paise, settlement.currency)}</TableCell>
                <TableCell><RecordStatus value={settlement.reconciliation_status} /></TableCell>
                <TableCell>{settlement.settled_at ? formatDate(settlement.settled_at) : "Not confirmed"}</TableCell>
                <TableCell>{formatDate(settlement.observed_at)}</TableCell>
              </TableRow>)}</TableBody>
            </Table>}
            {next_cursor !== null && <p role="status" className="mt-4 text-sm text-muted-foreground">More settlements exist beyond this page.</p>}
          </CardContent>
        </Card>
      </>}
    </ReviewFrame>
  );
}
