import Image from "next/image";
import clsx from "clsx";
import type { ComponentProps, ReactNode } from "react";
import Link from "@/components/document-policy-link";
import { ButtonMotion } from "./button-motion";

export function LandingLogo() {
  return <Link href="/" prefetch={false} aria-label="LawyerBano home" className="landing-logo"><Image src="/lawyerbano-logo.png" alt="LawyerBano" width={753} height={182} priority /></Link>;
}

export function LandingButton({ secondary, className, href, ...props }: ComponentProps<"a"> & { secondary?: boolean }) {
  const classes = clsx("landing-button", secondary && "landing-button-secondary", className);
  return <ButtonMotion>{href?.startsWith("/") ? <Link {...props} href={href} prefetch={false} className={classes} /> : <a {...props} href={href} className={classes} />}</ButtonMotion>;
}

export function Container({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={clsx("landing-container", className)}>{children}</div>;
}

export function Eyebrow({ children }: { children: ReactNode }) {
  return <p className="landing-eyebrow">{children}</p>;
}
