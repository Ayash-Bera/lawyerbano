"use client";
import { useContext, useState } from "react";
import {
  defineCommandChannel,
  type CommandBinding,
} from "@/lib/account-commands";
import { AccountCommandsContext, useAccountCommand } from "@/components/account-commands";
import { ApiError } from "@/lib/api";
import type { FollowupClient } from "@/lib/followup-api";
import {
  followupQuerySchema,
  followupScopesSchema,
  type ContactExport,
  type FollowupQuery,
  type FollowupScope,
  type StaffEvent,
} from "@/lib/followup-contract";
import { RequestError } from "./account";
import { Button } from "./ui/button";
import { useSession } from "./session-provider";

type ExportBinding = CommandBinding & {
  query: FollowupQuery;
  expectedRevision: 0;
};
type ReadBinding = CommandBinding & {
  query: FollowupQuery;
  event: Pick<StaffEvent, "id" | "version" | "revision">;
  read: boolean;
};
const exportChannel = defineCommandChannel<ExportBinding, ContactExport>(
  "followup.export",
  "followup",
);
const readChannel = defineCommandChannel<ReadBinding, StaffEvent>(
  "followup.read",
  "followup",
);

function scopeIdentity(query: Pick<FollowupQuery, "scope">) {
  return `${query.scope.kind}:${query.scope.id ?? ""}`;
}

type ReadPurpose =
  | { kind: "scopes"; exportKey?: string }
  | { kind: "choices" | "leads" | "purchases" }
  | { kind: "events"; scope: FollowupScope }
  | { kind: "download"; exportID: string };

export function useFollowupRead() {
  const { controller } = useSession();
  const context = useContext(AccountCommandsContext);
  if (!context) throw new Error("SessionProvider is required");
  const registry = context;
  return async function read<T>(purpose: ReadPurpose, work: () => Promise<T>, valid?: () => boolean) {
    const owner = registry.getOwner();
    const originalExport = registry.getSnapshot(exportChannel);
    const originalRead = registry.getSnapshot(readChannel);
    function clear(exportLost: boolean, readLost: boolean) {
      if (registry.getOwner() !== owner) return;
      if (exportLost && originalExport.binding &&
        (purpose.kind !== "scopes" || purpose.exportKey === undefined || purpose.exportKey === originalExport.key) &&
        registry.getSnapshot(exportChannel).key === originalExport.key) {
        registry.clearAuthority(exportChannel, owner, originalExport.binding.resourceIdentity);
      }
      if (readLost && originalRead.binding &&
        registry.getSnapshot(readChannel).key === originalRead.key) {
        registry.clearAuthority(readChannel, owner, originalRead.binding.resourceIdentity);
      }
    }
    try {
      const result = await controller.request(work, valid);
      if (purpose.kind === "scopes") {
        const parsed = followupScopesSchema.safeParse(result);
        if (parsed.success) {
          const { export: grants, export_check: check, events } = parsed.data;
          const scope = originalExport.binding?.query.scope;
          let exportLost = false;
          if (scope) {
            const matched = check && scopeIdentity(check) === scopeIdentity({ scope });
            const covered = grants.some((g) => g.kind === "platform" ||
              scopeIdentity({ scope: g }) === scopeIdentity({ scope }));
            // A course grant's batch ancestry is known only to the exact server check.
            const unknownAncestry = scope.kind === "batch" && grants.some((g) => g.kind === "course");
            exportLost = matched ? !check.allowed : !covered && !unknownAncestry;
          }
          clear(exportLost, !events);
        }
      }
      return result;
    } catch (error) {
      if (registry.getOwner() !== owner) throw error;
      const forbidden = error instanceof ApiError && error.status === 403 && error.code === "forbidden";
      const missing = error instanceof ApiError && error.status === 404 && error.code === "not_found";
      // Scopes filters per-grant denials; its 403 only rejects the shared staff prerequisite.
      const featureLost = purpose.kind === "scopes" && forbidden;
      const exportLost = featureLost || (
        purpose.kind === "download" && (forbidden || missing) &&
        originalExport.receipt?.id === purpose.exportID
      );
      const readLost = featureLost || (
        purpose.kind === "events" && (forbidden || missing) && originalRead.binding &&
        scopeIdentity(originalRead.binding.query) === scopeIdentity({ scope: purpose.scope })
      );
      // List-read and paginated choice denials do not establish export authority loss.
      clear(exportLost, !!readLost);
      throw error;
    }
  };
}

export function useFollowupCommands(client: FollowupClient) {
  const exportCommand = useAccountCommand(exportChannel);
  const readCommand = useAccountCommand(readChannel);
  const [admissionError, setAdmissionError] = useState<string>();
  function admission(
    result:
      | { accepted: true }
      | { accepted: false; reason: "occupied" | "session_changed" },
  ) {
    setAdmissionError(
      result.accepted
        ? undefined
        : result.reason === "occupied"
          ? "An earlier command is still unconfirmed. Recover it before starting another."
          : "Your session changed. Reload current access before continuing.",
    );
  }
  return {
    exportCommand,
    readCommand,
    admissionError,
    createExport(query: FollowupQuery, scopeLabel: string) {
      const original = followupQuerySchema.parse(query);
      admission(exportCommand.run(
        {
          resourceIdentity: `followup.export:${scopeIdentity(original)}`,
          destination: "/staff/leads",
          label: `Contact export for ${scopeLabel}`,
          query: original,
          expectedRevision: 0,
        },
        (csrf, key, binding) => client.createExport(binding.query, csrf, key),
      ));
    },
    markRead(query: FollowupQuery, event: StaffEvent, scopeLabel: string) {
      const original = followupQuerySchema.parse(query);
      admission(readCommand.run(
        {
          resourceIdentity: `followup.read:${scopeIdentity(original)}:${event.id}`,
          destination: "/staff/events",
          label: `Staff event read marker for ${scopeLabel}: ${event.id}`,
          query: original,
          event: { id: event.id, version: event.version, revision: event.revision },
          read: !event.read,
        },
        (csrf, key, binding) =>
          client.markRead(binding.query, binding.event, binding.read, csrf, key),
      ));
    },
  };
}

export function FollowupCommandFeedback({
  command,
  message,
}: {
  command: {
    error?: unknown;
    binding?: CommandBinding;
    working: boolean;
    held: boolean;
    retryOriginal: () => Promise<void>;
  };
  message?: string;
}) {
  return (
    <div className="space-y-3" aria-live="polite">
      {message && <p role="status">{message}</p>}
      {command.error !== undefined && !command.held && (
        <RequestError error={command.error} />
      )}
      {(command.working || command.held) && command.binding && (
        <div className="space-y-3 rounded-lg border p-4">
          <p>{command.binding.label}</p>
          {command.working ? (
            <p role="status">Confirming the original request...</p>
          ) : (
            <>
              <p>
                Request outcome is unconfirmed. Retry the original request
                before making another change.
              </p>
              <Button variant="outline" onClick={() => void command.retryOriginal()}>
                Retry original request
              </Button>
            </>
          )}
        </div>
      )}
    </div>
  );
}
