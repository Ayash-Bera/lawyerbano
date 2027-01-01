"use client";

import Link from "../document-policy-link";
import { usePathname } from "next/navigation";
import { useRef, useState, type ReactNode } from "react";
import { ArrowUpRight, Menu, X } from "lucide-react";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import { AssessmentLogo } from "./logo";
import { AssessmentThemeSelect, useAssessmentTheme } from "./theme";
import "@fontsource/playfair-display/600-italic.css";
import "@fontsource/playfair-display/700-italic.css";
import "@/styles/assessments.css";

export function AssessmentShell({ children }: { children: ReactNode }) {
  const { state } = useSession();
  const pathname = usePathname();
  const [open, setOpen] = useState(false);
  const { theme, setTheme } = useAssessmentTheme();
  const menu = useRef<HTMLButtonElement>(null);
  const links = [["Assessments", "/"], ["My purchases", "/assessments/purchases"], ["My certificates", "/assessments/certificates"], ["Verify a certificate", "/assessments/verify"]];
  return <div className="assessment-site" data-theme={theme}>
    <header className="assessment-header" onKeyDown={event => { if (event.key === "Escape" && open) { setOpen(false); menu.current?.focus(); } }}>
      <div className="assessment-container assessment-header-row">
        <Link href="/" aria-label="LawyerBano assessments home" className="assessment-brand">
          <span className="assessment-logo-light"><AssessmentLogo priority /></span>
          <span className="assessment-logo-dark"><AssessmentLogo white priority /></span>
          <span>ASSESSMENTS &amp; CERTIFICATES</span>
        </Link>
        <nav aria-label="Assessment navigation" className="assessment-desktop-nav">
          {links.map(([label, href]) => <Link key={href} href={href} aria-current={pathname === href ? "page" : undefined}>{label}</Link>)}
        </nav>
        <Link className="assessment-account-link" href="/account">{state.status === "authenticated" ? "My account" : "Account access"}<ArrowUpRight size={16} /></Link>
        <AssessmentThemeSelect theme={theme} onChange={setTheme} />
        <Button ref={menu} variant="outline" className="assessment-menu-button" aria-expanded={open} aria-controls="assessment-mobile-nav" aria-label={open ? "Close navigation" : "Open navigation"} onClick={() => setOpen(!open)}>{open ? <X /> : <Menu />}</Button>
      </div>
      {open && <nav id="assessment-mobile-nav" aria-label="Mobile assessment navigation" className="assessment-mobile-nav">
        {[...links, ["My account", "/account"]].map(([label, href]) => <Link key={href} href={href} onClick={() => setOpen(false)}>{label}</Link>)}
      </nav>}
    </header>
    <main id="main-content">{children}</main>
    <footer className="assessment-footer">
      <div className="assessment-container">
        <div className="assessment-footer-top"><div><div className="assessment-footer-logo"><AssessmentLogo white /></div><p>Legal knowledge. Thoughtfully assessed.</p></div><a href="https://lawyerbano.com/">About LawyerBano <ArrowUpRight size={16} /></a></div>
        <div className="assessment-footer-bottom"><p>© {new Date().getFullYear()} LawyerBano<br />Lawyerbano is a unit of Doctem Infra LLP.</p><nav aria-label="Assessment policies"><Link href="/assessments/policies#terms">Terms</Link><Link href="/policies/privacy">Privacy</Link><Link href="/assessments/policies#refunds">Refunds</Link><Link href="/assessments/policies#delivery">Delivery</Link><Link href="/support">Help &amp; support</Link></nav></div>
      </div>
    </footer>
  </div>;
}

export { SampleCertificate } from "./certificate";
