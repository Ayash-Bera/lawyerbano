"use client";

import { motion, useAnimationControls } from "motion/react";
import { useEffect, type ReactNode } from "react";
import { useLandingMotion } from "./motion-preferences";

export function Reveal({ children, className }: { children: ReactNode; className?: string }) {
  const { animate } = useLandingMotion();
  const controls = useAnimationControls();
  useEffect(() => {
    if (!animate) {
      controls.stop();
      controls.set({ y: 0, opacity: 1 });
    }
    return () => controls.stop();
  }, [animate, controls]);
  return <motion.div className={className} initial={false} animate={controls} onViewportEnter={() => {
    if (animate) void controls.start({ y: [24, 0], opacity: [0.65, 1] });
  }} viewport={{ once: true, amount: 0.3 }} transition={{ duration: 1, ease: [0.22, 1, 0.36, 1] }}>{children}</motion.div>;
}
