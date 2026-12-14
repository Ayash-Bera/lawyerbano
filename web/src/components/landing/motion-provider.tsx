"use client";

import { MotionConfig } from "motion/react";
import { ReactLenis } from "lenis/react";
import type { ReactNode } from "react";
import { useLandingMotion } from "./motion-preferences";
import "lenis/dist/lenis.css";

export function LandingMotion({ children }: { children: ReactNode }) {
  const { scrub } = useLandingMotion();
  return <MotionConfig reducedMotion="user">
    {scrub && <ReactLenis root options={{ autoRaf: true, duration: 1.15, smoothWheel: true, anchors: true }} />}
    {children}
  </MotionConfig>;
}
