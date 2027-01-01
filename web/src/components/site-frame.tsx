"use client";

import { usePathname } from "next/navigation";
import type { ReactNode } from "react";
import type { SiteMode } from "@/lib/site-mode";
import { SessionProvider } from "./session-provider";
import { StandardChrome } from "./standard-chrome";

export function SiteFrame({ mode, header, footer, children }: {
  mode: SiteMode;
  header: ReactNode;
  footer: ReactNode;
  children: ReactNode;
}) {
  const path = usePathname();
  if (mode === "main" && path === "/") return children;
  return <SessionProvider>
    <StandardChrome>{header}</StandardChrome>
    {children}
    <StandardChrome>{footer}</StandardChrome>
  </SessionProvider>;
}
