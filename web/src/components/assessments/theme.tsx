"use client";

import { useSyncExternalStore } from "react";

type Theme = "system" | "light" | "dark";
const storageKey = "lb:assessment:theme";
const changeEvent = "assessment-theme-change";
let fallback: Theme | undefined;

function isTheme(value: unknown): value is Theme {
  return value === "light" || value === "dark" || value === "system";
}

function snapshot(): Theme {
  if (fallback) return fallback;
  try {
    const saved = window.localStorage.getItem(storageKey);
    return isTheme(saved) ? saved : "system";
  } catch {
    return "system";
  }
}

function subscribe(notify: () => void) {
  const onStorage = (event: StorageEvent) => {
    if (event.key === storageKey || event.key === null) { fallback = undefined; notify(); }
  };
  window.addEventListener(changeEvent, notify);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(changeEvent, notify);
    window.removeEventListener("storage", onStorage);
  };
}

export function useAssessmentTheme() {
  const theme = useSyncExternalStore(subscribe, snapshot, () => "system" as const);
  function setTheme(value: string) {
    if (!isTheme(value)) return;
    fallback = value;
    try { window.localStorage.setItem(storageKey, value); } catch { /* Keep the choice for this page when storage is unavailable. */ }
    window.dispatchEvent(new Event(changeEvent));
  }
  return { theme, setTheme };
}

export function AssessmentThemeSelect({ theme, onChange }: { theme: Theme; onChange: (theme: string) => void }) {
  return <div className="assessment-theme-control">
    <label htmlFor="assessment-theme" className="sr-only">Color theme</label>
    <select id="assessment-theme" value={theme} onChange={event => onChange(event.target.value)}>
      <option value="system">System</option>
      <option value="light">Light</option>
      <option value="dark">Dark</option>
    </select>
  </div>;
}
