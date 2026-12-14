"use client";

import { motion, useAnimationControls } from "motion/react";
import { useEffect, useRef, type ReactNode } from "react";
import { useLandingMotion } from "./motion-preferences";

export function ButtonMotion({ children }: { children: ReactNode }) {
  const { animate: enabled } = useLandingMotion();
  const controls = useAnimationControls();
  const interaction = useRef({ hovered: false, pressed: false });
  const update = (next: Partial<typeof interaction.current>) => {
    Object.assign(interaction.current, next);
    if (!enabled) return;
    const { hovered, pressed } = interaction.current;
    void controls.start({ y: pressed ? 0 : hovered ? -2 : 0, scale: pressed ? 0.98 : 1 });
  };

  useEffect(() => {
    interaction.current = { hovered: false, pressed: false };
    controls.stop();
    controls.set({ y: 0, scale: 1 });
    const release = () => {
      if (!interaction.current.pressed) return;
      interaction.current.pressed = false;
      if (enabled) void controls.start({ y: interaction.current.hovered ? -2 : 0, scale: 1 });
    };
    window.addEventListener("pointerup", release);
    window.addEventListener("pointercancel", release);
    window.addEventListener("blur", release);
    return () => {
      controls.stop();
      window.removeEventListener("pointerup", release);
      window.removeEventListener("pointercancel", release);
      window.removeEventListener("blur", release);
    };
  }, [enabled, controls]);

  return <motion.div className="landing-button-motion" initial={false} animate={controls}
    transition={{ type: "spring", stiffness: 520, damping: 38, mass: 0.6 }}
    onPointerEnter={event => { if (event.pointerType !== "touch") update({ hovered: true }); }}
    onPointerLeave={() => update({ hovered: false, pressed: false })}
    onPointerDown={event => { if (event.button === 0) update({ pressed: true }); }}
    onKeyDown={event => { if (event.key === "Enter" && !event.repeat) update({ pressed: true }); }}
    onKeyUp={event => { if (event.key === "Enter") update({ pressed: false }); }}
    onBlur={() => update({ pressed: false })}>
    {children}
  </motion.div>;
}
