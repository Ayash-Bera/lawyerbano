import { Container, LandingLogo } from "@/components/landing/primitives";
import { siteConfig } from "@/site.config";
import Link from "@/components/document-policy-link";

export function Footer() {
  return <footer className="landing-footer"><Container>
    <div className="landing-footer-top"><div><LandingLogo /><p>{siteConfig.operator}</p></div>
      <nav aria-label="Footer navigation"><a href="#courses">Courses</a><a href="#pricing">Pricing</a><a href="#about">About</a><Link prefetch={false} href="/contact">Contact</Link></nav>
      <nav aria-label="Policies"><Link prefetch={false} href="/policies/terms">Terms</Link><Link prefetch={false} href="/policies/privacy">Privacy</Link><Link prefetch={false} href="/policies/refunds">Refund policy</Link><Link prefetch={false} href="/support">Support</Link></nav></div>
    <div className="landing-footer-bottom"><p>© {new Date().getFullYear()} LawyerBano. All rights reserved.</p><Link prefetch={false} href="/contact#operator">Operator details</Link></div>
  </Container></footer>;
}
