import type { ProductTransport } from "./discussions-api";
import { operationalSnapshotSchema } from "./operations-contract";

export function createOperationsClient(io: ProductTransport) {
  return {
    snapshot: (signal?: AbortSignal) => io.request(
      "/v1/operations/signals", operationalSnapshotSchema, { signal },
    ),
  };
}
export type OperationsClient = ReturnType<typeof createOperationsClient>;
