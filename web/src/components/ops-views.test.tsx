// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { OpsDashboard } from "./ops-dashboard";
import { OpsRightsRequests } from "./ops-rights-requests";
import { OpsRecoveryHeld } from "./ops-recovery-held";
import { OpsStatus } from "./ops-status";
import { opsBlockedFixtures, opsEventFixture, opsFixtureID, opsOtherFixtureID, opsReceiptFixture, opsRightsFixture } from "../../tests/ops-fixtures";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe("read-only OPS states", () => {
  it.each(opsBlockedFixtures)("renders $status without prior records", (state) => {
    const view = render(<OpsDashboard state={opsEventFixture} />);
    expect(screen.getByText("Privacy")).toBeTruthy();
    view.rerender(<OpsDashboard state={state} />);
    expect(screen.queryByRole("table")).toBeNull();
    expect(screen.queryByText("Privacy")).toBeNull();
    expect(screen.getByRole(state.status === "denied" ? "alert" : "status")).toBeTruthy();
  });

  it("labels fixture evidence and partial event pages", () => {
    render(<OpsDashboard state={opsEventFixture} />);
    expect(screen.getByText("Fixture preview")).toBeTruthy();
    expect(screen.getByText(/partial view/)).toBeTruthy();
    expect(screen.getByRole("columnheader", { name: "Recorded at" })).toBeTruthy();
  });

  it("does not equate an empty page with system health", () => {
    render(<OpsDashboard state={{ status: "ready", source: "server", data: { items: [], has_more: false } }} />);
    expect(screen.getByText(/does not establish system health/)).toBeTruthy();
    expect(screen.queryByText("Fixture preview")).toBeNull();
  });

  it("hides injected payloads and malformed rows", () => {
    const data = { ...opsEventFixture.data, items: [{ ...opsEventFixture.data.items[0], payload: "private-secret" }] };
    render(<OpsDashboard state={{ status: "ready", source: "server", data }} />);
    expect(screen.getByText("Status unknown")).toBeTruthy();
    expect(screen.queryByText(/private-secret/)).toBeNull();
    expect(screen.queryByRole("table")).toBeNull();
  });

  it("preserves unknown and zero inventory counts without treating approval as execution", () => {
    render(<OpsRightsRequests state={opsRightsFixture} />);
    expect(screen.getByText(/Unknown item count/)).toBeTruthy();
    expect(screen.getByText(/0 items/)).toBeTruthy();
    expect(screen.getByText(/1 approved decisions. Processing held/)).toBeTruthy();
    expect(screen.queryByText(opsFixtureID)).toBeNull();
  });

  it.each(opsBlockedFixtures)("hides rights history on $status", (state) => {
    const view = render(<OpsRightsRequests state={opsRightsFixture} />);
    view.rerender(<OpsRightsRequests state={state} />);
    expect(screen.queryByRole("table")).toBeNull();
    for (const button of screen.getAllByRole("button")) expect((button as HTMLButtonElement).disabled).toBe(true);
  });

  it("offers no export, deletion or restore dispatch", () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    render(<><OpsRightsRequests state={opsRightsFixture} /><OpsRecoveryHeld /></>);
    for (const button of screen.getAllByRole("button")) {
      expect((button as HTMLButtonElement).disabled).toBe(true);
      fireEvent.click(button);
    }
    expect(fetch).not.toHaveBeenCalled();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it.each(["confirmed", "rejected", "aborted"] as const)("shows terminal %s only for the original request", (status) => {
    render(<OpsStatus state={opsReceiptFixture(status)} originalOperationID={opsFixtureID} />);
    expect(screen.getByText(/settles only the original request/)).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.getByText("Fixture preview")).toBeTruthy();
  });

  it("preserves pending uncertainty", () => {
    render(<OpsStatus state={opsReceiptFixture("pending")} originalOperationID={opsFixtureID} />);
    expect(screen.getByText("Request pending")).toBeTruthy();
    expect(screen.getByText(/do not submit a replacement/)).toBeTruthy();
  });

  it.each([undefined, opsOtherFixtureID])("rejects receipts without a matching original %s", (originalOperationID) => {
    render(<OpsStatus state={opsReceiptFixture("confirmed")} originalOperationID={originalOperationID} />);
    expect(screen.getByText("Status unknown")).toBeTruthy();
    expect(screen.queryByText("Recorded result confirmed")).toBeNull();
  });

  it("withdraws terminal status and reference after permission loss", () => {
    const view = render(<OpsStatus state={opsReceiptFixture("confirmed")} originalOperationID={opsFixtureID} />);
    view.rerender(<OpsStatus state={{ status: "denied" }} originalOperationID={opsFixtureID} />);
    expect(screen.getByText("Access denied")).toBeTruthy();
    expect(screen.queryByText("Recorded result confirmed")).toBeNull();
    expect(screen.queryByText(opsFixtureID)).toBeNull();
  });

  it.each(opsBlockedFixtures)("keeps recovery closed in $status", (state) => {
    render(<OpsRecoveryHeld state={state} originalOperationID={opsFixtureID} />);
    expect((screen.getByRole("button", { name: "Restore held" }) as HTMLButtonElement).disabled).toBe(true);
    if (state.status === "denied") expect(screen.queryByText(opsFixtureID)).toBeNull();
  });
});
