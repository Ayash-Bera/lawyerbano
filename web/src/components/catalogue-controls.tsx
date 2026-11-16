"use client";
import { createContext, useContext, useId, useRef, useState } from "react";
import { z } from "zod";
import { ApiError } from "@/lib/api";
import type { Blocker, CatalogueReceipt } from "@/lib/catalogue-contract";
import { useSession } from "./session-provider";
import { RequestError } from "./account";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { Textarea } from "./ui/textarea";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";

export function useCatalogueActions(reload: () => Promise<void>) {
  const { controller } = useSession();
  const [working, setWorking] = useState(false);
  const [receipt, setReceipt] = useState<CatalogueReceipt>();
  const [error, setError] = useState<unknown>();
  const [fields, setFields] = useState<Record<string, string>>({});
  const [active, setActive] = useState("");
  const [needsReload, setNeedsReload] = useState(false);
  const [uncertainKey, setUncertainKey] = useState<string>();
  const attempt = useRef({ body: "", key: "" });
  const inFlight = useRef(false);
  const busy =
    working || receipt?.status === "pending" || needsReload || !!uncertainKey;
  function report(id: string, failure: unknown) {
    setActive(id);
    setError(failure);
    setFields(
      failure instanceof z.ZodError
        ? Object.fromEntries(
            failure.issues.map((issue) => [
              issue.path.join("."),
              issue.message,
            ]),
          )
        : failure instanceof ApiError
          ? (failure.fields ?? {})
          : {},
    );
  }
  async function reloadCurrent() {
    if (inFlight.current) return;
    inFlight.current = true;
    setWorking(true);
    try {
      await reload();
      setNeedsReload(false);
    } catch (failure) {
      setError(failure);
      setNeedsReload(true);
    } finally {
      inFlight.current = false;
      setWorking(false);
    }
  }
  async function confirm(result: CatalogueReceipt) {
    setUncertainKey(undefined);
    setReceipt(result);
    if (result.status === "confirmed") {
      setNeedsReload(true);
      await reload();
      setNeedsReload(false);
    }
  }
  async function run<T>(
    id: string,
    payload: T,
    send: (csrf: string, key: string, value: T) => Promise<CatalogueReceipt>,
  ) {
    if (busy || inFlight.current) return;
    inFlight.current = true;
    setWorking(true);
    setError(undefined);
    setFields({});
    setActive(id);
    setReceipt(undefined);
    const body = JSON.stringify({ id, payload });
    if (attempt.current.body !== body)
      attempt.current = { body, key: crypto.randomUUID() };
    const requestKey = attempt.current.key;
    let dispatched = false;
    let outcomeReceived = false;
    try {
      const result = await controller.request((csrf) => {
        dispatched = true;
        return send(csrf, requestKey, payload);
      });
      outcomeReceived = true;
      await confirm(result);
    } catch (failure) {
      report(id, failure);
      if (outcomeReceived) {
        setNeedsReload(true);
      } else if (
        failure instanceof ApiError &&
        ["revision_conflict", "publication_blocked"].includes(failure.code)
      ) {
        setNeedsReload(true);
        try {
          await reload();
          setNeedsReload(false);
        } catch {
          /* Keep writes disabled until a current record can be loaded. */
        }
      } else if (
        !(failure instanceof ApiError) ||
        failure.code === "invalid_response" ||
        failure.status === 0 ||
        failure.status >= 500
      ) {
        if (dispatched) setUncertainKey(requestKey);
        setNeedsReload(true);
      }
    } finally {
      inFlight.current = false;
      setWorking(false);
    }
  }
  async function check() {
    const operationId =
      uncertainKey ??
      (receipt?.status === "pending" ? receipt.operation_id : undefined);
    if (!operationId || working || inFlight.current) return;
    inFlight.current = true;
    setWorking(true);
    setError(undefined);
    try {
      await confirm(
        await controller.request(() =>
          controller.client.catalogueOperation(operationId),
        ),
      );
    } catch (failure) {
      report(active, failure);
      if (
        failure instanceof ApiError &&
        failure.status === 409 &&
        [
          "revision_conflict",
          "publication_blocked",
          "operation_conflict",
        ].includes(failure.code)
      ) {
        setUncertainKey(undefined);
        setReceipt(undefined);
        setNeedsReload(true);
        try {
          await reload();
          setNeedsReload(false);
        } catch {
          /* A rejected receipt still needs a fresh resource view. */
        }
      }
    } finally {
      inFlight.current = false;
      setWorking(false);
    }
  }
  return {
    run,
    report,
    check,
    reloadCurrent,
    busy,
    working,
    receipt,
    error,
    fields,
    active,
    needsReload,
    uncertainKey,
  };
}
export type CatalogueActions = ReturnType<typeof useCatalogueActions>;

export function CatalogueFeedback({ actions }: { actions: CatalogueActions }) {
  return (
    <div className="space-y-4">
      {actions.uncertainKey && (
        <div className="rounded-lg border border-border bg-secondary/50 p-5">
          <p role="status" className="text-sm">
            Outcome unconfirmed. New changes are blocked until this request is
            resolved. Reloading the record does not resolve this request.
          </p>
          <p className="mt-2 break-all text-xs text-muted-foreground">
            Request reference: {actions.uncertainKey}
          </p>
          <Button
            className="mt-4"
            variant="outline"
            disabled={actions.working}
            onClick={() => void actions.check()}
          >
            Check confirmation
          </Button>
        </div>
      )}
      {actions.receipt && (
        <div className="rounded-lg border border-border bg-secondary/50 p-5">
          <p role="status" className="text-sm">
            {actions.receipt.status === "pending"
              ? "Pending confirmation. This change has not been confirmed."
              : "Change confirmed."}
          </p>
          <p className="mt-2 break-all text-xs text-muted-foreground">
            Request reference: {actions.receipt.operation_id}
          </p>
          {actions.receipt.status === "pending" && (
            <Button
              className="mt-4"
              variant="outline"
              disabled={actions.working}
              onClick={() => void actions.check()}
            >
              Check confirmation
            </Button>
          )}
        </div>
      )}
      {actions.error !== undefined && (
        <div className="space-y-3">
          {actions.receipt?.status === "confirmed" && actions.needsReload ? (
            <p role="alert" className="text-sm text-destructive">
              Change confirmed, but the current record could not be reloaded.
              Reload it before making another change.
            </p>
          ) : actions.error instanceof z.ZodError ? (
            <p role="alert" className="text-sm text-destructive">
              Check the highlighted form fields.
            </p>
          ) : actions.error instanceof Error &&
            !(actions.error instanceof ApiError) ? (
            <p role="alert" className="text-sm text-destructive">
              {actions.error.message}
            </p>
          ) : (
            <RequestError error={actions.error} />
          )}
          {Object.keys(actions.fields).length > 0 && (
            <ul className="list-inside list-disc text-sm text-destructive">
              {Object.entries(actions.fields).map(([field, message]) => (
                <li key={field}>
                  {field.replaceAll("_", " ")}: {message}
                </li>
              ))}
            </ul>
          )}
          {actions.needsReload && (
            <Button
              variant="outline"
              disabled={actions.working}
              onClick={() => void actions.reloadCurrent()}
            >
              Reload current record
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

const FormContext = createContext({
  id: "",
  errors: {} as Record<string, string>,
});
export function MutationForm<T>({
  title,
  description,
  actions,
  children,
  build,
  send,
  disabled = false,
  button = title,
}: {
  title: string;
  description?: string;
  actions: CatalogueActions;
  children?: React.ReactNode;
  build: (form: FormData) => T;
  send: (csrf: string, key: string, payload: T) => Promise<CatalogueReceipt>;
  disabled?: boolean;
  button?: string;
}) {
  const id = useId();
  return (
    <form
      aria-label={title}
      className="surface space-y-5 p-5 sm:p-7"
      onSubmit={(event) => {
        event.preventDefault();
        if (disabled || actions.busy) return;
        try {
          void actions.run(id, build(new FormData(event.currentTarget)), send);
        } catch (error) {
          actions.report(id, error);
        }
      }}
    >
      <div>
        <h3 className="font-display text-2xl">{title}</h3>
        {description && (
          <p className="mt-3 text-sm leading-7 text-muted-foreground">
            {description}
          </p>
        )}
      </div>
      <FormContext.Provider
        value={{ id, errors: actions.active === id ? actions.fields : {} }}
      >
        <fieldset
          disabled={disabled || actions.busy}
          className="space-y-5 disabled:opacity-70"
        >
          {children}
          <Field name="reason" label="Reason" required codePointLimit={500} />
          <Button type="submit" disabled={disabled || actions.busy}>
            {actions.working && actions.active === id
              ? "Submitting..."
              : button}
          </Button>
        </fieldset>
      </FormContext.Provider>
    </form>
  );
}

export function Field({
  name,
  label,
  help,
  textarea,
  options,
  codePointLimit,
  ...props
}: {
  name: string;
  label: string;
  help?: string;
  textarea?: boolean;
  options?: { value: string; label: string }[];
  codePointLimit?: number;
} & React.ComponentProps<"input">) {
  const context = useContext(FormContext);
  const id = `${context.id}-${name}`;
  const error = context.errors[name];
  return (
    <div className="min-w-0 space-y-2">
      <Label htmlFor={id}>{label}</Label>
      {options ? (
        <NativeSelect
          id={id}
          name={name}
          required={props.required}
          disabled={props.disabled}
          defaultValue={props.defaultValue}
          className="w-full"
          aria-invalid={!!error}
          aria-describedby={`${id}-help`}
        >
          {options.map((option) => (
            <NativeSelectOption key={option.value} value={option.value}>
              {option.label}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      ) : textarea ? (
        <Textarea
          id={id}
          name={name}
          defaultValue={props.defaultValue}
          required={props.required}
          maxLength={props.maxLength}
          readOnly={props.readOnly}
          rows={5}
          aria-invalid={!!error}
          aria-describedby={`${id}-help`}
        />
      ) : (
        <Input
          id={id}
          name={name}
          {...props}
          aria-invalid={!!error}
          aria-describedby={`${id}-help`}
        />
      )}
      {(help || error || codePointLimit) && (
        <p
          id={`${id}-help`}
          className={
            error
              ? "text-sm text-destructive"
              : "text-xs leading-5 text-muted-foreground"
          }
        >
          {error ||
            [
              help,
              codePointLimit ? `Maximum ${codePointLimit} characters.` : "",
            ]
              .filter(Boolean)
              .join(" ")}
        </p>
      )}
    </div>
  );
}
const blockers = new Map([
  ["invalid_text", "Use plain text without control characters."],
  ["approval_required", "Operator approval is required."],
  ["instructor_required", "Assign an eligible instructor."],
  ["course_unpublished", "Publish the parent course first."],
  ["start_not_future", "The batch must start in the future."],
  ["sale_closed", "The sales window has closed."],
  ["sale_after_start", "Sales must close before classes start."],
  [
    "classes_already_held",
    "Historical live classes cannot be sold as a future offer.",
  ],
  ["reference_mismatch", "Select a version belonging to this course or batch."],
  ["required", "Complete this field."],
  ["too_long", "Shorten this field to its supported limit."],
  ["invalid_slug", "Use a valid lowercase course slug."],
  ["invalid_window", "Review the order of the schedule and sales dates."],
  ["invalid_currency", "Prices must use INR."],
  ["invalid_amount", "Supply a positive price within the supported range."],
  ["tax_not_inclusive", "The price must include applicable taxes."],
  ["invalid_now", "Publication time could not be verified. Reload the record."],
]);
export function PublicationBlockers({ items }: { items: Blocker[] }) {
  return (
    <section className="rounded-xl border border-border bg-secondary/40 p-5">
      <h3 className="text-sm font-semibold">Server publication checks</h3>
      {items.length === 0 ? (
        <p className="mt-2 text-sm text-muted-foreground">
          No current blockers were reported. Publication rechecks the current
          record.
        </p>
      ) : (
        <ul className="mt-3 space-y-3 text-sm">
          {items.map((item, index) => (
            <li key={`${item.field}:${item.code}:${index}`}>
              <span className="block font-medium">
                {item.field.replaceAll("_", " ")}
              </span>
              <span className="text-muted-foreground">
                {blockers.get(item.code) ??
                  "Review this field before publication."}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

export const formText = (form: FormData, name: string) =>
  String(form.get(name) ?? "").trim();
export function indiaInput(value?: string | null) {
  return value
    ? new Date(Date.parse(value) + 19_800_000).toISOString().slice(0, 16)
    : "";
}
export function indiaTimestamp(value: string) {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value))
    throw new Error("Enter a complete date and time in India Standard Time.");
  const date = new Date(`${value}:00+05:30`);
  if (
    !Number.isFinite(date.getTime()) ||
    indiaInput(date.toISOString()) !== value
  )
    throw new Error("Enter a valid date and time.");
  return date.toISOString();
}
