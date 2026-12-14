"use client";

import Image from "next/image";
import { useRef } from "react";
import { motion, useScroll, useTransform } from "motion/react";
import { useLandingMotion } from "./motion-preferences";

export function AboutImage() {
  const container = useRef<HTMLElement>(null);
  const { scrub } = useLandingMotion();
  const { scrollYProgress } = useScroll({ target: container, offset: ["start end", "end start"] });
  const y = useTransform(scrollYProgress, [0, 1], [-25, 25]);
  return <figure ref={container} className="landing-about-image">
    <motion.div className="landing-about-image-layer" style={{ y: scrub ? y : 0 }}><Image src="/images/lady-justice.jpg" alt="A close study of Lady Justice and the balance she holds." fill sizes="(max-width: 767px) 86vw, 40vw" /></motion.div>
    <figcaption>The measure of a considered argument.</figcaption>
  </figure>;
}
