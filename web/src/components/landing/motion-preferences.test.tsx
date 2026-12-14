// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, renderHook, waitFor } from "@testing-library/react";
import { useEffect } from "react";
const lifecycle = vi.hoisted(() => ({ mounts: 0, stops: 0, animationStops: [] as Array<ReturnType<typeof vi.fn>> }));
vi.mock("motion/react", async original => {
  const actual = await original<typeof import("motion/react")>();
  return { ...actual,
    useScroll: () => ({ scrollYProgress: actual.useMotionValue(0) }),
    animate: () => { const stop = vi.fn(); lifecycle.animationStops.push(stop); return { stop }; },
  };
});
vi.mock("lenis/react", () => ({ ReactLenis: () => {
  useEffect(() => { lifecycle.mounts++; return () => { lifecycle.stops++; }; }, []);
  return null;
} }));
import { useLandingMotion } from "./motion-preferences";
import { LandingMotion } from "./motion-provider";
import { HeroScene } from "./hero-scene";

function preferences(desktop: boolean, reduced: boolean) {
  const values = new Map<string, boolean>([["(min-width: 768px)", desktop], ["(prefers-reduced-motion: reduce)", reduced]]);
  const listeners = new Map<string, Set<() => void>>();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() { return values.get(query) ?? false; },
    addEventListener: (_: string, callback: () => void) => { if (!listeners.has(query)) listeners.set(query, new Set()); listeners.get(query)!.add(callback); },
    removeEventListener: (_: string, callback: () => void) => listeners.get(query)?.delete(callback),
  }));
  return (query: string, value: boolean) => act(() => { values.set(query, value); listeners.get(query)?.forEach(callback => callback()); });
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); lifecycle.mounts = 0; lifecycle.stops = 0; lifecycle.animationStops = []; });

it.each([[true, false, true, true], [false, false, true, false], [true, true, false, false], [false, true, false, false]])("desktop=%s reduced=%s enables animation=%s scrub=%s", (desktop, reduced, animate, scrub) => {
  preferences(desktop, reduced);
  const { result } = renderHook(useLandingMotion);
  expect(result.current).toEqual({ animate, scrub });
});

it("reacts to preference and viewport changes in both directions", () => {
  const set = preferences(true, false);
  const { result } = renderHook(useLandingMotion);
  expect(result.current).toEqual({ animate: true, scrub: true });
  set("(prefers-reduced-motion: reduce)", true);
  expect(result.current).toEqual({ animate: false, scrub: false });
  set("(prefers-reduced-motion: reduce)", false);
  expect(result.current).toEqual({ animate: true, scrub: true });
  set("(min-width: 768px)", false);
  expect(result.current).toEqual({ animate: true, scrub: false });
});

it("unmounts smooth scrolling when motion is reduced and restores it only on desktop", () => {
  const set = preferences(true, false);
  render(<LandingMotion><p>Readable content</p></LandingMotion>);
  expect(lifecycle.mounts).toBe(1);
  set("(prefers-reduced-motion: reduce)", true);
  expect(lifecycle.stops).toBe(1);
  set("(prefers-reduced-motion: reduce)", false);
  expect(lifecycle.mounts).toBe(2);
  set("(min-width: 768px)", false);
  expect(lifecycle.stops).toBe(2);
});

it("cancels the active sweep and light animations on a real preference change", async () => {
  const set = preferences(true, false);
  const { container, unmount } = render(<HeroScene><p>Readable hero</p></HeroScene>);
  expect(lifecycle.animationStops).toHaveLength(2);
  const first = [...lifecycle.animationStops];
  set("(prefers-reduced-motion: reduce)", true);
  expect(first.every(stop => stop.mock.calls.length === 1)).toBe(true);
  expect(container.querySelector("[data-motion]")).toBeNull();
  expect(container.querySelector("[data-scrub]")).toBeNull();
  await waitFor(() => expect(container.querySelector<HTMLElement>(".landing-statue-lit")?.style.maskImage).toBe("none"));
  set("(prefers-reduced-motion: reduce)", false);
  expect(lifecycle.animationStops).toHaveLength(4);
  unmount();
  expect(lifecycle.animationStops.slice(2).every(stop => stop.mock.calls.length === 1)).toBe(true);
});
