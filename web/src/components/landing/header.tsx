"use client";

import { useEffect, useState } from "react";
import { Dialog } from "@base-ui/react/dialog";
import { platformUrl } from "@/lib/platform";
import { LandingButton, LandingLogo } from "./primitives";

const navigation = [["Courses", "#courses"], ["Pricing", "#pricing"], ["About", "#about"]] as const;

export function LandingHeader({ fontClass = "" }: { fontClass?: string }) {
  const [open, setOpen] = useState(false);
  const [pastHero, setPastHero] = useState(false);
  useEffect(() => {
    const track = document.getElementById("landing-hero");
    if (!track) return;
    const update = () => setPastHero(track.getBoundingClientRect().bottom <= window.innerHeight + 24);
    const initial = requestAnimationFrame(update);
    window.addEventListener("scroll", update, { passive: true });
    window.addEventListener("resize", update);
    return () => {
      cancelAnimationFrame(initial);
      window.removeEventListener("scroll", update);
      window.removeEventListener("resize", update);
    };
  }, []);
  return <header className="landing-header" data-solid={pastHero || undefined}>
    <div className="landing-header-inner">
      <div className="landing-mark"><LandingLogo /><span className="landing-mark-rule" /></div>
      <nav className="landing-desktop-nav" aria-label="Main navigation">
        {navigation.map(([label, href]) => <a key={href} href={href}>{label}</a>)}
        <a href={platformUrl("/login")}>Sign in</a>
        <LandingButton href={platformUrl("/courses")}>Explore courses</LandingButton>
      </nav>
      <Dialog.Root open={open} onOpenChange={setOpen}>
        <Dialog.Trigger className="landing-menu-trigger" aria-label="Open menu">Menu</Dialog.Trigger>
        <Dialog.Portal>
          <Dialog.Backdrop className="landing-menu-backdrop" />
          <Dialog.Popup className={`landing-menu ${fontClass}`} data-lenis-prevent>
            <div className="landing-menu-top"><Dialog.Title>LawyerBano</Dialog.Title><Dialog.Close className="landing-menu-close">Close menu</Dialog.Close></div>
            <Dialog.Description className="landing-menu-description">Explore the practice of law.</Dialog.Description>
            <nav aria-label="Mobile navigation">
              {navigation.map(([label, href]) => <a key={href} href={href} onClick={() => setOpen(false)}>{label}</a>)}
              <a href={platformUrl("/login")}>Sign in</a>
              <LandingButton href={platformUrl("/courses")}>Explore courses</LandingButton>
            </nav>
          </Dialog.Popup>
        </Dialog.Portal>
      </Dialog.Root>
      <noscript><style>{`.landing-page .landing-menu-trigger{display:none}.landing-page .landing-header-inner{flex-wrap:wrap;gap:12px;padding-block:20px}.landing-page .landing-header-inner noscript{display:contents}`}</style><nav className="landing-no-script-nav" aria-label="Page sections">{navigation.map(([label, href]) => <a key={href} href={href}>{label}</a>)}</nav></noscript>
    </div>
  </header>;
}
