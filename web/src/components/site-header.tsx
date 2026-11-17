"use client";
import Link from "./document-policy-link";
import Image from "next/image";
import { usePathname } from "next/navigation";
import { useState } from "react";
import { ArrowUpRight, Menu } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useSession } from "./session-provider";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet";

const links = [
  ["Courses", "/courses"],
  ["How to join", "/how-to-join"],
  ["About us", "/about"],
  ["Contact", "/contact"],
];
export function Brand({ inverse = false }: { inverse?: boolean }) {
  return (
    <Link
      href="/"
      aria-label="LawyerBano home"
      className={`brand ${inverse ? "brand-inverse" : ""}`}
    >
      <Image
        src="/lawyerbano-logo.png"
        alt="LawyerBano"
        width={753}
        height={182}
        className={`h-auto w-[220px] max-w-full ${inverse ? "brightness-0 invert" : ""}`}
        priority
      />
    </Link>
  );
}
export function SiteHeader() {
  const { state } = useSession();
  const accountLink =
    state.status === "authenticated"
      ? ["My account", "/account"]
      : ["Sign in", "/login"];
  const pathname = usePathname();
  const [open, setOpen] = useState(false);
  return (
    <header className="site-header">
      <div className="site-container flex min-h-24 items-center justify-between gap-6">
        <Brand />
        <nav
          aria-label="Main navigation"
          className="hidden items-center gap-7 lg:flex"
        >
          {links.map(([label, href]) => (
            <Link
              key={href}
              href={href}
              aria-current={pathname === href ? "page" : undefined}
              className="nav-link"
            >
              {label}
            </Link>
          ))}
        </nav>
        <div className="hidden items-center gap-5 lg:flex">
          <Link href={accountLink[1]} className="nav-link">
            {accountLink[0]}
          </Link>
          <Link href="/contact#callback" className="button-link button-dark">
            Request a callback <ArrowUpRight className="size-4" />
          </Link>
        </div>
        <Sheet open={open} onOpenChange={setOpen}>
          <SheetTrigger
            render={
              <Button
                variant="outline"
                size="icon"
                className="min-h-11 min-w-11 lg:hidden"
                aria-label="Open menu"
              />
            }
          >
            <Menu />
          </SheetTrigger>
          <SheetContent className="p-6">
            <SheetHeader className="p-0 pt-8">
              <SheetTitle className="font-display text-3xl">
                LawyerBano
              </SheetTitle>
              <SheetDescription>
                Legal learning, with a clear direction.
              </SheetDescription>
            </SheetHeader>
            <nav
              aria-label="Mobile navigation"
              className="mt-6 flex flex-col gap-2"
            >
              {[
                ...links,
                accountLink,
                ["Request a callback", "/contact#callback"],
              ].map(([label, href]) => (
                <Link
                  key={href}
                  href={href}
                  onClick={() => setOpen(false)}
                  className="rounded-lg border-b border-border px-2 py-4 text-lg"
                  aria-current={pathname === href ? "page" : undefined}
                >
                  {label}
                </Link>
              ))}
            </nav>
          </SheetContent>
        </Sheet>
      </div>
    </header>
  );
}
