"use client";

import Link from "../document-policy-link";
import Image from "next/image";
import { usePathname } from "next/navigation";
import { useRef, useState, type ReactNode } from "react";
import { ArrowUpRight, Menu, X } from "lucide-react";
import { useSession } from "../session-provider";
import { Button } from "../ui/button";
import "@/styles/assessments.css";

export function AssessmentShell({ children }: { children: ReactNode }) {
  const { state } = useSession();
  const pathname = usePathname();
  const [open, setOpen] = useState(false);
  const menu = useRef<HTMLButtonElement>(null);
  const links = [["Assessments", "/"], ["My certificates", "/assessments/certificates"], ["Verify a certificate", "/assessments/verify"]];
  return <div className="assessment-site">
    <header className="assessment-header" onKeyDown={event => { if (event.key === "Escape" && open) { setOpen(false); menu.current?.focus(); } }}>
      <div className="assessment-container assessment-header-row">
        <Link href="/" aria-label="LawyerBano assessments home" className="assessment-brand">
          <Image src="/lawyerbano-logo.png" alt="LawyerBano" width={753} height={182} priority />
          <span>ASSESSMENTS &amp; CERTIFICATES</span>
        </Link>
        <nav aria-label="Assessment navigation" className="assessment-desktop-nav">
          {links.map(([label, href]) => <Link key={href} href={href} aria-current={pathname === href ? "page" : undefined}>{label}</Link>)}
        </nav>
        <Link className="assessment-account-link" href="/account">{state.status === "authenticated" ? "My account" : "Account access"}<ArrowUpRight size={16} /></Link>
        <Button ref={menu} variant="outline" className="assessment-menu-button" aria-expanded={open} aria-controls="assessment-mobile-nav" aria-label={open ? "Close navigation" : "Open navigation"} onClick={() => setOpen(!open)}>{open ? <X /> : <Menu />}</Button>
      </div>
      {open && <nav id="assessment-mobile-nav" aria-label="Mobile assessment navigation" className="assessment-mobile-nav">
        {[...links, ["My account", "/account"]].map(([label, href]) => <Link key={href} href={href} onClick={() => setOpen(false)}>{label}</Link>)}
      </nav>}
    </header>
    <main id="main-content">{children}</main>
    <footer className="assessment-footer">
      <div className="assessment-container">
        <div className="assessment-footer-top"><div><p className="assessment-wordmark">LawyerBano<span>.</span></p><p>Legal knowledge. Thoughtfully assessed.</p></div><a href="https://lawyerbano.com/">About LawyerBano <ArrowUpRight size={16} /></a></div>
        <div className="assessment-footer-bottom"><p>© {new Date().getFullYear()} LawyerBano</p><nav aria-label="Assessment policies"><Link href="/policies/terms">Terms</Link><Link href="/policies/privacy">Privacy</Link><Link href="/policies/refunds">Refunds</Link><Link href="/policies/digital-delivery">Delivery</Link><Link href="/support">Help &amp; support</Link></nav></div>
      </div>
    </footer>
  </div>;
}

export function SampleCertificate({ name = "Your name", title = "Your assessment subject", compact = false }: { name?: string; title?: string; compact?: boolean }) {
  return <figure className={`assessment-certificate${compact ? " assessment-certificate-compact" : ""}`} aria-label="Personalized sample certificate, not an issued credential">
    <div className="assessment-certificate-frame">
      <div className="assessment-certificate-top"><span>LAWYERBANO</span><span>PREVIEW ONLY</span></div>
      <p className="assessment-certificate-eyebrow">Certificate of assessment</p>
      <p className="assessment-certificate-name">{name.trim() || "Your name"}</p>
      <p className="assessment-certificate-subject">{title}</p>
      <div className="assessment-certificate-rule" />
      <p className="assessment-certificate-note">A sample of your future record.<br />Issued only after the published requirements are met.</p>
      <div className="assessment-certificate-bottom"><span>LB</span><p>SAMPLE<br /><small>No credential has been issued</small></p></div>
    </div>
    <figcaption>Sample design. This is not a certificate or proof of qualification.</figcaption>
  </figure>;
}
