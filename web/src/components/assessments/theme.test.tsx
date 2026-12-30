// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { AssessmentThemeSelect, useAssessmentTheme } from "./theme";

function FormState() {
  const [name, setName] = useState("");
  return <input aria-label="Unsubmitted name" value={name} onChange={event => setName(event.target.value)} />;
}
function Page() {
  const { theme, setTheme } = useAssessmentTheme();
  return <div data-theme={theme}><AssessmentThemeSelect theme={theme} onChange={setTheme} /><FormState /></div>;
}
beforeEach(() => localStorage.clear());
afterEach(() => { cleanup(); vi.restoreAllMocks(); localStorage.clear(); });

it("retains the selected theme across navigation without remounting unsent form state", async () => {
  const user = userEvent.setup();
  const first = render(<Page />);
  const input = screen.getByLabelText("Unsubmitted name");
  await user.type(input, "Practice Learner");
  await user.selectOptions(screen.getByLabelText("Color theme"), "dark");
  expect(screen.getByLabelText("Unsubmitted name")).toBe(input);
  expect(input).toHaveValue("Practice Learner");
  first.unmount();
  render(<Page />);
  expect(screen.getByLabelText("Color theme")).toHaveValue("dark");
  await user.selectOptions(screen.getByLabelText("Color theme"), "system");
  expect(screen.getByLabelText("Color theme").closest("[data-theme]")).toHaveAttribute("data-theme", "system");
});

it("ignores invalid preferences and follows another tab's explicit choice", () => {
  localStorage.setItem("lb:assessment:theme", "unknown");
  render(<Page />);
  expect(screen.getByLabelText("Color theme")).toHaveValue("system");
  act(() => {
    localStorage.setItem("lb:assessment:theme", "light");
    window.dispatchEvent(new StorageEvent("storage", { key: "lb:assessment:theme" }));
  });
  expect(screen.getByLabelText("Color theme")).toHaveValue("light");
});

it("allows a page-local theme choice when browser storage is unavailable", async () => {
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("Storage unavailable"); });
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("Storage unavailable"); });
  render(<Page />);
  await userEvent.selectOptions(screen.getByLabelText("Color theme"), "dark");
  expect(screen.getByLabelText("Color theme")).toHaveValue("dark");
  await userEvent.selectOptions(screen.getByLabelText("Color theme"), "light");
  expect(screen.getByLabelText("Color theme")).toHaveValue("light");
});

it("keeps the explicit choice when storage remains readable but rejects writes", async () => {
  localStorage.setItem("lb:assessment:theme", "light");
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("Quota exceeded"); });
  render(<Page />);
  await userEvent.selectOptions(screen.getByLabelText("Color theme"), "dark");
  expect(screen.getByLabelText("Color theme")).toHaveValue("dark");
});
