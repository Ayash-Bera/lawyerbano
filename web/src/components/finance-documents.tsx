"use client";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { DownloadGrant, FinanceDocument } from "@/lib/finance-contract";
import { ApiError } from "@/lib/api";
import { isCanonicalId } from "@/lib/identifiers";
import { formatDate } from "@/lib/format";
import { RequestError } from "./account";
import {
  FinanceGate,
  FinanceFeedback,
  FinanceEmpty,
  PageButtons,
  Status,
  useFinanceActions,
  useFinanceIdentity,
} from "./finance-controls";
import { Button, buttonVariants } from "./ui/button";

export function DownloadButton({
  request,
  mime,
  filename,
  disabled = false,
}: {
  request: (csrf: string, key: string) => Promise<DownloadGrant>;
  mime: "application/pdf" | "text/csv";
  filename: string;
  disabled?: boolean;
}) {
  const { controller, assertCurrent, current } = useFinanceIdentity();
  const [working, setWorking] = useState(false),
    [error, setError] = useState<unknown>(),
    [grant, setGrant] = useState<DownloadGrant>(),
    [complete, setComplete] = useState(false),
    [expired, setExpired] = useState(false);
  const flight = useRef(false),
    key = useRef<string | undefined>(undefined),
    objectUrls = useRef(new Set<string>());
  useEffect(
    () => () => {
      for (const url of objectUrls.current) URL.revokeObjectURL(url);
    },
    [],
  );
  async function download(fresh = false) {
    if (flight.current || disabled || (fresh && !expired)) return;
    flight.current = true;
    setWorking(true);
    setError(undefined);
    setComplete(false);
    try {
      assertCurrent();
      if (fresh) {
        key.current = undefined;
        setGrant(undefined);
        setExpired(false);
      }
      key.current ??= crypto.randomUUID();
      const access =
        !fresh && grant
          ? grant
          : await controller.request((csrf) => {
              assertCurrent();
              return request(csrf, key.current!);
            });
      assertCurrent();
      setGrant(access);
      const blob = await controller.request(async () => {
        try {
          return await controller.client.downloadContent(access, mime);
        } catch (failure) {
          if (
            current() &&
            failure instanceof ApiError &&
            failure.status === 410 &&
            failure.code === "download_expired"
          )
            setExpired(true);
          throw failure;
        }
      });
      assertCurrent();
      const url = URL.createObjectURL(blob);
      objectUrls.current.add(url);
      const link = document.createElement("a");
      link.href = url;
      link.download = filename;
      document.body.appendChild(link);
      link.click();
      link.remove();
      setComplete(true);
      window.setTimeout(() => {
        URL.revokeObjectURL(url);
        objectUrls.current.delete(url);
      }, 1000);
    } catch (failure) {
      if (current()) setError(failure);
    } finally {
      flight.current = false;
      if (current()) setWorking(false);
    }
  }
  return (
    <div className="space-y-3">
      <Button
        variant="outline"
        disabled={disabled || working}
        onClick={() => void download()}
      >
        {working
          ? "Preparing download..."
          : error
            ? grant
              ? "Retry granted download"
              : "Retry same download request"
            : `Download ${mime === "application/pdf" ? "PDF" : "CSV"}`}
      </Button>
      {error !== undefined &&
        (expired ? (
          <p role="alert" className="text-sm text-muted-foreground">
            This download grant has expired. Request a new download to try
            again.
          </p>
        ) : (
          <RequestError error={error} />
        ))}
      {grant && error !== undefined && expired && (
        <Button
          variant="outline"
          disabled={working || disabled}
          onClick={() => void download(true)}
        >
          Request a new download
        </Button>
      )}
      {complete && (
        <p role="status" className="text-xs text-muted-foreground">
          Download prepared from the authorized stored file.
        </p>
      )}
    </div>
  );
}
export function Documents({
  orderId,
  documentId,
}: {
  orderId?: string;
  documentId?: string;
}) {
  if (
    (orderId && !isCanonicalId(orderId)) ||
    (documentId && !isCanonicalId(documentId))
  )
    return (
      <FinanceEmpty>
        This document or order reference is not valid.
      </FinanceEmpty>
    );
  return (
    <FinanceGate
      feature="documents"
      staff={!orderId}
      returnTo={
        orderId
          ? `/orders/${orderId}/documents`
          : documentId
            ? `/staff/documents/${documentId}`
            : "/staff/documents"
      }
    >
      {documentId ? (
        <ExactDocument id={documentId} />
      ) : (
        <DocumentList orderId={orderId} />
      )}
    </FinanceGate>
  );
}
function ExactDocument({ id }: { id: string }) {
  const { controller, key } = useFinanceIdentity();
  const query = useQuery({
    queryKey: [...key, "document", id],
    queryFn: () =>
      controller.request(() => controller.client.financeDocument(id)),
  });
  return (
    <div className="space-y-6">
      <Link
        className={buttonVariants({ variant: "outline" })}
        href="/staff/documents"
      >
        All documents
      </Link>
      {query.isPending ? (
        <p role="status">Loading the original document record...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : (
        <DocumentCard
          key={id}
          doc={query.data.document}
          staff
          reload={async () => {
            await query.refetch({ throwOnError: true });
          }}
        />
      )}
    </div>
  );
}

function DocumentList({ orderId }: { orderId?: string }) {
  const { controller, key } = useFinanceIdentity();
  const [cursor, setCursor] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "documents", orderId, cursor],
    queryFn: () =>
      controller.request(() =>
        orderId
          ? controller.client
              .orderDocuments(orderId)
              .then((data) => ({ ...data, next_cursor: null }))
          : controller.client.staffDocuments(cursor),
      ),
  });
  async function reload() {
    await query.refetch({ throwOnError: true });
  }
  return (
    <div className="space-y-6">
      {orderId && (
        <Link
          href={`/orders/${orderId}`}
          className={buttonVariants({ variant: "outline" })}
        >
          Back to order
        </Link>
      )}
      <section className="surface p-6">
        <h2 className="font-display text-3xl">Invoices and credit notes</h2>
        <p className="mt-4 text-sm leading-7 text-muted-foreground">
          Issued documents use their original number and approved financial
          snapshot. Gateway payment receipts are separate from course tax
          invoices. A pending render does not create another document number.
        </p>
      </section>
      {query.isPending ? (
        <p role="status">Loading document records...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : (
        <>
          {query.data.documents.length === 0 ? (
            <FinanceEmpty>No document records are available.</FinanceEmpty>
          ) : (
            query.data.documents.map((doc) => (
              <DocumentCard
                key={doc.id}
                doc={doc}
                reload={reload}
                staff={!orderId}
              />
            ))
          )}
          <PageButtons
            cursor={cursor}
            next={query.data.next_cursor}
            onChange={setCursor}
          />
        </>
      )}
    </div>
  );
}
function DocumentCard({
  doc,
  reload,
  staff,
}: {
  doc: FinanceDocument;
  reload: () => Promise<void>;
  staff: boolean;
}) {
  const { controller, canWrite } = useFinanceIdentity();
  const actions = useFinanceActions(
    reload,
    doc.operation_status === "pending"
      ? (doc.last_operation_id ?? undefined)
      : undefined,
  );
  return (
    <section id={`document-${doc.id}`} className="surface space-y-5 p-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="font-display text-2xl">
          {doc.kind === "invoice" ? "Course tax invoice" : "Credit note"}
        </h3>
        <Status value={doc.status} />
      </div>
      <dl className="grid gap-4 text-sm sm:grid-cols-2">
        <div>
          <dt className="text-xs text-muted-foreground">Number</dt>
          <dd>{doc.number ?? "Number not issued"}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">Financial period</dt>
          <dd>{doc.financial_period ?? "Not assigned"}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">Issue date</dt>
          <dd>{doc.issued_at ? formatDate(doc.issued_at) : "Not issued"}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">Document reference</dt>
          <dd className="break-all">{doc.id}</dd>
        </div>
      </dl>
      {doc.original_document_id && (
        <Link
          className="text-sm underline"
          href={
            staff
              ? `/staff/documents/${doc.original_document_id}`
              : `/orders/${doc.order_id}/documents#document-${doc.original_document_id}`
          }
        >
          Original invoice: {doc.original_document_id}
        </Link>
      )}
      {doc.sha256 && (
        <p className="break-all text-xs text-muted-foreground">
          SHA-256: {doc.sha256}
        </p>
      )}
      <FinanceFeedback actions={actions} />
      <div className="flex flex-wrap items-start gap-3">
        {doc.allowed_actions.download && (
          <DownloadButton
            disabled={actions.working}
            mime="application/pdf"
            filename={`${doc.kind}-${doc.id}.pdf`}
            request={(csrf, key) =>
              controller.client.documentDownload(
                csrf,
                doc.id,
                doc.revision,
                key,
              )
            }
          />
        )}{" "}
        {staff && canWrite && doc.allowed_actions.render && (
          <Button
            disabled={actions.busy}
            onClick={() =>
              void actions.run((csrf, key) =>
                controller.client.renderDocument(
                  csrf,
                  doc.id,
                  doc.revision,
                  key,
                ),
              )
            }
          >
            Render original document
          </Button>
        )}
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload document
        </Button>
      </div>
    </section>
  );
}
