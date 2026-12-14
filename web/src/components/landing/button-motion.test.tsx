// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { LandingButton } from "./primitives";

function mediaPreference(initial = false) {
  let reduced = initial;
  const listeners = new Set<() => void>();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() { return query.includes("reduced-motion") ? reduced : true; },
    addEventListener: (_: string, fn: () => void) => { if (query.includes("reduced-motion")) listeners.add(fn); },
    removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    addListener: () => {}, removeListener: () => {},
  }));
  vi.stubGlobal("PointerEvent", class extends MouseEvent {
    pointerType: string;
    constructor(type: string, options: MouseEventInit & { pointerType?: string } = {}) {
      super(type, options);
      this.pointerType = options.pointerType ?? "mouse";
    }
  });
  return { set: (value: boolean) => act(() => { reduced = value; listeners.forEach(fn => fn()); }), listeners };
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("keeps SSR content visible and the semantic link as the sole interactive element", () => {
  const html = renderToStaticMarkup(<LandingButton href="http://127.0.0.1:3187/courses">Explore courses</LandingButton>);
  expect(html).toContain('class="landing-button-motion"');
  expect(html).toContain('href="http://127.0.0.1:3187/courses"');
  expect(html).not.toMatch(/tabindex|role="button"|opacity:0|transform:/);
  mediaPreference();
  const { container } = render(<LandingButton href="/contact">Contact us</LandingButton>);
  const link = screen.getByRole("link", { name: "Contact us" });
  expect(container.querySelectorAll("a,button,[tabindex]")).toHaveLength(1);
  expect(link.parentElement?.tagName).toBe("DIV");
  expect(link.parentElement?.hasAttribute("tabindex")).toBe(false);
  link.focus();
  expect(document.activeElement).toBe(link);
});

it("responds to hover, primary press and release outside without changing the destination", async () => {
  mediaPreference();
  render(<LandingButton href="http://127.0.0.1:3187/courses">Explore courses</LandingButton>);
  const link = screen.getByRole("link");
  const wrapper = link.parentElement!;
  fireEvent.pointerEnter(wrapper, { pointerType: "mouse" });
  await waitFor(() => expect(wrapper.style.transform).toContain("translateY(-2px)"));
  fireEvent.pointerDown(link, { button: 0 });
  await waitFor(() => expect(wrapper.style.transform).toContain("scale(0.98)"));
  fireEvent.pointerUp(window, { button: 0 });
  await waitFor(() => expect(wrapper.style.transform).toBe("translateY(-2px)"));
  fireEvent.pointerLeave(wrapper);
  await waitFor(() => expect(wrapper.style.transform).toBe("none"));
  expect(link.getAttribute("href")).toBe("http://127.0.0.1:3187/courses");
});

it("settles an active transform when motion is reduced and safely resumes on a new interaction", async () => {
  const preference = mediaPreference();
  const { unmount } = render(<LandingButton href="/contact">Contact us</LandingButton>);
  const wrapper = screen.getByRole("link").parentElement!;
  fireEvent.pointerEnter(wrapper, { pointerType: "mouse" });
  await waitFor(() => expect(wrapper.style.transform).toContain("translateY(-2px)"));
  preference.set(true);
  await waitFor(() => expect(wrapper.style.transform).toBe("none"));
  fireEvent.pointerDown(wrapper, { button: 0 });
  await new Promise(resolve => setTimeout(resolve, 250));
  expect(wrapper.style.transform).toBe("none");
  preference.set(false);
  await waitFor(() => expect(wrapper.style.transform).toBe("none"));
  fireEvent.pointerEnter(wrapper, { pointerType: "mouse" });
  await waitFor(() => expect(wrapper.style.transform).toContain("translateY(-2px)"));
  unmount();
  expect(preference.listeners.size).toBe(0);
});

it("keeps keyboard activation native and resets the pressed state on blur", async () => {
  mediaPreference();
  render(<LandingButton href="/contact">Contact us</LandingButton>);
  const link = screen.getByRole("link");
  const wrapper = link.parentElement!;
  link.focus();
  const event = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
  act(() => { link.dispatchEvent(event); });
  expect(event.defaultPrevented).toBe(false);
  await waitFor(() => expect(wrapper.style.transform).toContain("scale(0.98)"));
  fireEvent.blur(link);
  await waitFor(() => expect(wrapper.style.transform).toBe("none"));
  fireEvent.keyDown(link, { key: " " });
  expect(wrapper.style.transform).toBe("none");
});

it("ignores touch hover and non-primary pointer buttons", async () => {
  mediaPreference();
  render(<LandingButton href="/contact">Contact us</LandingButton>);
  const wrapper = screen.getByRole("link").parentElement!;
  fireEvent.pointerEnter(wrapper, { pointerType: "touch" });
  fireEvent.pointerDown(wrapper, { button: 2 });
  await new Promise(resolve => setTimeout(resolve, 250));
  expect(wrapper.style.transform).toBe("none");
});
