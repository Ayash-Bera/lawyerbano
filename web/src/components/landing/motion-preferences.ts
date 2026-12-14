"use client";

import { useCallback, useSyncExternalStore } from "react";

const serverSnapshot = () => false;
const hydratedSnapshot = () => true;
const noSubscription = () => () => {};

function useMedia(query: string, serverValue: boolean) {
  const subscribe = useCallback((callback: () => void) => {
    const media = window.matchMedia(query);
    media.addEventListener("change", callback);
    return () => media.removeEventListener("change", callback);
  }, [query]);
  const snapshot = useCallback(() => window.matchMedia(query).matches, [query]);
  const server = useCallback(() => serverValue, [serverValue]);
  return useSyncExternalStore(subscribe, snapshot, server);
}

export function useLandingMotion() {
  const hydrated = useSyncExternalStore(noSubscription, hydratedSnapshot, serverSnapshot);
  const desktop = useMedia("(min-width: 768px)", false);
  // Motion 15's preference hook does not subscribe to later media-query changes.
  const reduced = useMedia("(prefers-reduced-motion: reduce)", true);
  const animate = hydrated && !reduced;
  return { animate, scrub: animate && desktop };
}
