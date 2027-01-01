"use client";

import Image from "next/image";
import { useRef, useState } from "react";
import { Menu, ShoppingCart, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { BUNDLES_ORIGIN, MAIN_ORIGIN } from "./content";

const navigation = [
  ["Courses", `${MAIN_ORIGIN}/courses/`, ""],
  ["Explore assessments", `${BUNDLES_ORIGIN}/`, "lb-nav-assessment"],
  ["Subjects", "#subjects", ""],
  ["About", "#about", ""],
  ["Contact", `${MAIN_ORIGIN}/contact/`, ""],
  ["My learning", `${MAIN_ORIGIN}/dashboard/`, "lb-nav-account"],
  ["Cart", `${MAIN_ORIGIN}/cart-2/`, "lb-cart"],
] as const;

export function HomepageHeader() {
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  return <header className="lb-header" onKeyDown={event => {
    if (event.key === "Escape" && open) {
      setOpen(false);
      toggle.current?.focus();
    }
  }}>
    <div className="lb-wrap lb-header-row">
      <a href={`${MAIN_ORIGIN}/`} className="lb-logo" aria-label="LawyerBano home">
        <Image src="/lawyerbano-logo.png" alt="LawyerBano" width={753} height={182} priority unoptimized />
      </a>
      <nav className="lb-desktop-nav" aria-label="Main navigation">
        {navigation.map(([label, href, className]) => <a key={label} href={href} className={className}>
          {label === "Cart" && <ShoppingCart aria-hidden="true" size={18} />}{label}
        </a>)}
      </nav>
      <Button ref={toggle} variant="outline" className="lb-menu-toggle" aria-label={open ? "Close menu" : "Menu"} aria-expanded={open} aria-controls="homepage-mobile-navigation" onClick={() => setOpen(!open)}>
        {open ? "Close" : "Menu"}{open ? <X aria-hidden="true" /> : <Menu aria-hidden="true" />}
      </Button>
      {open && <nav className="lb-mobile-nav" id="homepage-mobile-navigation" aria-label="Mobile navigation">
        {[...navigation, ["My account", `${MAIN_ORIGIN}/my-account/`], ["Register", `${MAIN_ORIGIN}/student-registration/`]].map(([label, href]) => <a key={label} href={href} onClick={() => setOpen(false)}>{label}</a>)}
      </nav>}
    </div>
  </header>;
}
