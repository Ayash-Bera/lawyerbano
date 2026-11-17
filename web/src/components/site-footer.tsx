import Link from "./document-policy-link";
import { ArrowUpRight } from "lucide-react";
import { Brand } from "./site-header";
export function SiteFooter() {
  return (
    <footer className="site-footer">
      <div className="site-container">
        <div className="grid gap-12 py-16 md:grid-cols-[1.5fr_1fr_1fr]">
          <div>
            <Brand inverse />
            <p className="mt-6 max-w-sm text-sm leading-7 text-[#c9c8c2]">
              A place to study the law, ask better questions, and connect legal
              knowledge with its practical context.
            </p>
            <p className="mt-5 text-xs tracking-wide text-[#c9c8c2]">
              Operated by DOCTEM INFRA LLP
            </p>
          </div>
          <div>
            <h2 className="footer-title">Explore</h2>
            <div className="footer-links">
              <Link href="/courses">Courses</Link>
              <Link href="/how-to-join">How to join</Link>
              <Link href="/about">About LawyerBano</Link>
              <Link href="/contact">Contact us</Link>
            </div>
          </div>
          <div>
            <h2 className="footer-title">Let’s talk</h2>
            <a className="footer-contact" href="tel:+919476261576">
              +91 9476261576 <ArrowUpRight className="size-4" />
            </a>
            <a
              className="mt-4 block break-all text-sm text-[#c9c8c2]"
              href="mailto:lawyerbano.contact@gmail.com"
            >
              lawyerbano.contact@gmail.com
            </a>
            <Link
              href="/support"
              className="mt-5 inline-flex text-sm text-[#e0bd78]"
            >
              Help & support
            </Link>
          </div>
        </div>
        <div className="flex flex-col justify-between gap-5 border-t border-white/15 py-6 text-xs text-[#c9c8c2] md:flex-row">
          <span>
            © {new Date().getFullYear()} LawyerBano. All rights reserved.
          </span>
          <nav aria-label="Policies" className="flex flex-wrap gap-x-6 gap-y-3">
            <Link href="/policies/terms">Terms</Link>
            <Link href="/policies/privacy">Privacy</Link>
            <Link href="/policies/refunds">Refunds</Link>
            <Link href="/grievance">Grievance</Link>
          </nav>
        </div>
      </div>
    </footer>
  );
}
