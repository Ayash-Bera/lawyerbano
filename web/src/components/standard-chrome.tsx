"use client";

import { usePathname } from "next/navigation";
import type { ReactNode } from "react";

export function StandardChrome({ children }: { children: ReactNode }) {
  const path = usePathname();
  return path === "/" || path === "/assessments" || path?.startsWith("/assessments/") ? null : children;
}
