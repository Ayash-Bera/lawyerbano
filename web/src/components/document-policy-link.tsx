"use client";

import NextLink from "next/link";
import { usePathname } from "next/navigation";
import { useState, type ComponentProps } from "react";
import { usePendingAccountCommands } from "./account-commands";

type Props = Omit<ComponentProps<typeof NextLink>, "href" | "as"> & { href: string };
const schedule = (path: string) => /^\/(?:learn|teach|staff)\/schedule(?:\/|$)/.test(path);

export default function DocumentPolicyLink({ href, ...props }: Props) {
  const pending = usePendingAccountCommands();
  const [blocked, setBlocked] = useState(false);
  const pathname = usePathname() ?? "/";
  const origin = typeof window === "undefined" ? "http://document.invalid" : window.location.origin;
  let crossing = false;
  try {
    const target = new URL(href, origin + pathname);
    crossing = target.origin === origin && schedule(pathname) !== schedule(target.pathname);
  } catch { /* Next Link retains its existing handling of invalid URLs. */ }
  if (!crossing) return <NextLink {...props} href={href} />;
  const { onNavigate, onClick, ...anchor } = props;
  delete anchor.prefetch;
  delete anchor.replace;
  delete anchor.scroll;
  delete anchor.shallow;
  delete anchor.locale;
  return <><a {...anchor} href={href} onClick={event => {
    onClick?.(event);
    if (!event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey && (!anchor.target || anchor.target === "_self") && !anchor.download) {
      if (pending) {
        event.preventDefault();
        setBlocked(true);
        return;
      }
      onNavigate?.({ preventDefault: () => event.preventDefault() });
    }
  }} />{blocked && pending && <span role="alert">Resolve your pending request before opening this page.</span>}</>;
}
