import Image from "next/image";
import { ArrowUpRight } from "lucide-react";
import { BUNDLES_ORIGIN, MAIN_ORIGIN, policies } from "./content";

export function HomepageFooter() {
  return <footer className="lb-footer"><div className="lb-wrap">
    <div className="lb-footer-top">
      <div>
        <a href={`${MAIN_ORIGIN}/`} className="lb-footer-brand" aria-label="LawyerBano home">
          <Image src="/lawyerbano-logo-white.png" alt="LawyerBano" width={765} height={188} unoptimized />
        </a>
        <p>Practical legal learning.<br />For the work beyond the textbook.</p>
        <p>Lawyerbano is a unit of Doctem Infra LLP.<br />LLPIN: ACA-3189</p>
      </div>
      <div><span className="lb-eyebrow">Explore</span><nav aria-label="Explore LawyerBano">
        <a href={`${MAIN_ORIGIN}/courses/`}>Courses</a>
        <a href={`${BUNDLES_ORIGIN}/`}>Explore assessments</a>
        <a href={`${MAIN_ORIGIN}/about/`}>About Lawyerbano</a>
        <a href={`${MAIN_ORIGIN}/contact/`}>Contact &amp; support</a>
      </nav></div>
      <div><span className="lb-eyebrow">Your account</span><nav aria-label="Your account">
        <a href={`${MAIN_ORIGIN}/dashboard/`}>My learning / sign in</a>
        <a href={`${MAIN_ORIGIN}/my-account/`}>My account</a>
        <a href={`${MAIN_ORIGIN}/student-registration/`}>Student registration</a>
        <a href={`${MAIN_ORIGIN}/cart-2/`}>Cart</a>
      </nav></div>
    </div>
    <details className="lb-footer-details">
      <summary>Policies &amp; website information</summary>
      <nav aria-label="Policies and website information">
        {policies.map(policy => <a key={policy.url} href={policy.url}>{policy.title}</a>)}
      </nav>
    </details>
    <div className="lb-footer-bottom">
      <p>© {new Date().getFullYear()} Lawyerbano.</p>
      <a href={`${MAIN_ORIGIN}/website-details/`}>Operator &amp; website details <ArrowUpRight className="inline" aria-hidden="true" size={14} /></a>
    </div>
  </div></footer>;
}
