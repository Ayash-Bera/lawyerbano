"use client";
import { useState } from "react";
import {
  defineCommandChannel,
  type CommandBinding,
} from "@/lib/account-commands";
import { useAccountCommand } from "@/components/account-commands";
import type { FollowupClient } from "@/lib/followup-api";
import {
  followupQuerySchema,
  type ContactExport,
  type FollowupQuery,
  type StaffEvent,
} from "@/lib/followup-contract";
import { RequestError } from "./account";
import { Button } from "./ui/button";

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

function scopeIdentity(query: FollowupQuery) {
  return `${query.scope.kind}:${query.scope.id ?? ""}`;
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
