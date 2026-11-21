"use client";
import { useEffect, useRef, useState } from "react";
import { z } from "zod";
import { ApiError } from "@/lib/api";
import { useSession } from "./session-provider";
import { RequestError } from "./account";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";
export function useProductIdentity() {
  const { controller, state } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  const identity = account
    ? `${account.id}:${account.role}:${account.revision}`
    : "";
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const current = () => {
    const s = controller.getSnapshot();
    return (
      mounted.current &&
      s.status === "authenticated" &&
      `${s.me.account.id}:${s.me.account.role}:${s.me.account.revision}` ===
        identity
    );
  };
  return { controller, account, identity, current };
}
export function useProductCommand<T>(reload: () => Promise<unknown>) {
  const { controller, current } = useProductIdentity();
  const [working, setWorking] = useState(false),
    [held, setHeld] = useState(false),
    [error, setError] = useState<unknown>(),
    [receipt, setReceipt] = useState<T>();
  const pending = useRef<
      | { key: string; send: (csrf: string, key: string) => Promise<T> }
      | undefined
    >(undefined),
    lock = useRef(false);
  async function execute() {
    if (lock.current || !pending.current || !current()) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    try {
      const p = pending.current;
      const result = await controller.request(
        (csrf) => p.send(csrf, p.key),
        current,
      );
      if (!current()) return;
      pending.current = undefined;
      setHeld(false);
      setReceipt(result);
      await reload();
    } catch (e) {
      if (current()) {
        setError(e);
        if (
          e instanceof z.ZodError ||
          (e instanceof ApiError &&
            [400, 401, 403, 404, 409, 422].includes(e.status))
        ) {
          pending.current = undefined;
          setHeld(false);
          await reload();
        } else setHeld(true);
      }
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  function run(send: (csrf: string, key: string) => Promise<T>) {
    if (lock.current || pending.current || !current()) return;
    pending.current = { key: crypto.randomUUID(), send };
    setReceipt(undefined);
    void execute();
  }
  return {
    run,
    retry: execute,
    working,
    busy: working || held,
    held,
    error,
    receipt,
  };
}
export function ProductFeedback({
  command,
  message,
}: {
  command: Pick<
    ReturnType<typeof useProductCommand>,
    "error" | "held" | "working" | "retry"
  >;
  message?: string;
}) {
  return (
    <div className="space-y-3" aria-live="polite">
      {message && <p role="status">{message}</p>}
      {command.error !== undefined &&
        (command.error instanceof z.ZodError ? (
          <p role="alert">Check the text lengths and required fields.</p>
        ) : (
          <RequestError error={command.error} />
        ))}
      {command.held && (
        <div className="rounded-lg border p-4">
          <p>
            Request outcome is unconfirmed. Retry the original request before
            making another change.
          </p>
          <Button
            variant="outline"
            disabled={command.working}
            onClick={() => void command.retry()}
          >
            Retry original request
          </Button>
        </div>
      )}
    </div>
  );
}
export function ProductPages({
  cursor,
  next,
  onChange,
}: {
  cursor?: string;
  next: string | null;
  onChange: (value?: string) => void;
}) {
  return (
    <div className="flex gap-3">
      {cursor && (
        <Button variant="outline" onClick={() => onChange(undefined)}>
          First page
        </Button>
      )}
      {next && (
        <Button variant="outline" onClick={() => onChange(next)}>
          Next page
        </Button>
      )}
    </div>
  );
}
export function ProductTextForm({
  id,
  submit,
  onSave,
  disabled = false,
  initial = { title: "", body: "" },
  title = true,
  bodyLabel = "Message",
}: {
  id: string;
  submit: string;
  onSave: (value: { title: string; body: string }) => void;
  disabled?: boolean;
  initial?: { title: string; body: string };
  title?: boolean;
  bodyLabel?: string;
}) {
  const [value, setValue] = useState({
    title: initial.title,
    body: initial.body,
  });
  return (
    <form
      aria-label={submit}
      onSubmit={(event) => {
        event.preventDefault();
        onSave(value);
      }}
    >
      <fieldset disabled={disabled} className="space-y-3">
        {title && (
          <div className="space-y-2">
            <Label htmlFor={`${id}-title`}>Title</Label>
            <Input
              id={`${id}-title`}
              value={value.title}
              required
              maxLength={160}
              onChange={(event) =>
                setValue({ ...value, title: event.target.value })
              }
            />
          </div>
        )}
        <div className="space-y-2">
          <Label htmlFor={`${id}-body`}>{bodyLabel}</Label>
          <Textarea
            id={`${id}-body`}
            value={value.body}
            required
            maxLength={4000}
            rows={5}
            onChange={(event) =>
              setValue({ ...value, body: event.target.value })
            }
          />
          <p className="text-sm text-muted-foreground">
            Plain text, up to 4,000 characters.
          </p>
        </div>
        <Button type="submit">{submit}</Button>
      </fieldset>
    </form>
  );
}
