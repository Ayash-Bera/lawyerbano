"use client";

import Image from "next/image";
import { useEffect, useRef, type ReactNode } from "react";
import { animate, motion, useMotionTemplate, useMotionValue, useScroll, useSpring, useTransform } from "motion/react";
import { useLandingMotion } from "./motion-preferences";

const stops = [0, 0.3, 0.5, 0.75, 1];
const ease = (value: number) => value < 0.5 ? 2 * value * value : 1 - (-2 * value + 2) ** 2 / 2;

export function HeroScene({ children }: { children: ReactNode }) {
  const track = useRef<HTMLElement>(null);
  const { animate: enabled, scrub } = useLandingMotion();
  const { scrollYProgress } = useScroll({ target: track, offset: ["start start", "end end"] });
  const progress = useSpring(scrollYProgress, { stiffness: 90, damping: 30, restDelta: 0.001 });
  const x = useTransform(progress, stops, [66, 66, 37, 80, 55], { ease });
  const y = useTransform(progress, stops, [22, 22, 38, 76, 50], { ease });
  const radius = useTransform(progress, stops, [13, 20, 27, 30, 125], { ease });
  const mask = useMotionTemplate`radial-gradient(circle ${radius}vh at ${x}% ${y}%, black 30%, transparent 100%)`;
  const drift = useTransform(progress, [0, 1], ["0vw", "4vw"]);
  const lift = useTransform(progress, [0, 1], [0, -26]);
  const glow = useTransform(progress, [0, 1], [0.25, 1]);
  const cue = useTransform(progress, [0, 0.08], [1, 0]);
  const sweep = useMotionValue(-25);
  const sweepLeft = useTransform(() => sweep.get() - 22);
  const sweepRight = useTransform(() => sweep.get() + 22);
  const sweepMask = useMotionTemplate`linear-gradient(105deg, transparent ${sweepLeft}%, black ${sweep}%, transparent ${sweepRight}%)`;
  const sweepOpacity = useMotionValue(0);
  const litOpacity = useMotionValue(1);

  useEffect(() => {
    if (!enabled) {
      sweepOpacity.set(0);
      litOpacity.set(1);
      return;
    }
    sweep.set(-25);
    sweepOpacity.set(1);
    litOpacity.set(0);
    const band = animate(sweep, 125, { delay: 0.3, duration: 3, ease: "easeInOut", onComplete: () => sweepOpacity.set(0) });
    const light = animate(litOpacity, 1, { delay: 2.6, duration: 1.8, ease: [0.2, 0.7, 0.2, 1] });
    return () => { band.stop(); light.stop(); };
  }, [enabled, sweep, sweepOpacity, litOpacity]);

  return <section id="landing-hero" ref={track} className="landing-hero-track" aria-labelledby="hero-heading" data-motion={enabled || undefined} data-scrub={scrub || undefined}>
    <div className="landing-hero-stage">
      <motion.div className="landing-glow" aria-hidden="true" style={{ opacity: scrub ? glow : 1 }} />
      <motion.div className="landing-statue" style={{ x: scrub ? drift : 0 }}>
        <Image className="landing-statue-base" src="/images/lady-justice.jpg" alt="Marble Lady Justice, blindfolded, holding scales and a sword in gold side light." fill priority sizes="(max-width: 767px) 100vw, 75vh" />
        <motion.div className="landing-statue-lit" aria-hidden="true" style={{ maskImage: scrub ? mask : "none", WebkitMaskImage: scrub ? mask : "none", opacity: litOpacity }}><Image src="/images/lady-justice.jpg" alt="" fill loading="eager" sizes="(max-width: 767px) 100vw, 75vh" /></motion.div>
        <motion.div className="landing-statue-sweep" aria-hidden="true" style={{ maskImage: sweepMask, WebkitMaskImage: sweepMask, opacity: sweepOpacity }}><Image src="/images/lady-justice.jpg" alt="" fill loading="eager" sizes="(max-width: 767px) 100vw, 75vh" /></motion.div>
      </motion.div>
      <div className="landing-shade" aria-hidden="true" />
      <div className="landing-hero-copy-position"><motion.div className="landing-hero-copy" style={{ y: scrub ? lift : 0 }}>{children}</motion.div></div>
      <motion.div className="landing-scroll-cue" aria-hidden="true" style={{ opacity: scrub ? cue : 0 }}><span />Scroll to explore</motion.div>
      <motion.div className="landing-progress" aria-hidden="true" style={{ scaleX: scrub ? progress : 1 }} />
    </div>
  </section>;
}
