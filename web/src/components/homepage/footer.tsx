import { ArrowUpRight } from "lucide-react";
import { Container, LandingLogo } from "@/components/landing/primitives";
import { BUNDLES_ORIGIN, MAIN_ORIGIN, policies } from "./content";

export function HomepageFooter() {
  return <footer className="landing-footer"><Container>
    <div className="landing-footer-top">
      <div><LandingLogo /><p>Practical legal learning.<br />For the work beyond the textbook.</p>
        <p>Lawyerbano is a unit of Doctem Infra LLP.<br />LLPIN: ACA-3189</p></div>
      <nav aria-label="Explore LawyerBano">
        <a href={`${MAIN_ORIGIN}/courses/`}>Courses</a>
        <a href={`${BUNDLES_ORIGIN}/`}>Explore assessments</a>
        <a href={`${MAIN_ORIGIN}/about/`}>About Lawyerbano</a>
        <a href={`${MAIN_ORIGIN}/contact/`}>Contact &amp; support</a>
      </nav>
      <nav aria-label="Your account">
        <a href={`${MAIN_ORIGIN}/dashboard/`}>My learning / sign in</a>
        <a href={`${MAIN_ORIGIN}/my-account/`}>My account</a>
        <a href={`${MAIN_ORIGIN}/student-registration/`}>Student registration</a>
        <a href={`${MAIN_ORIGIN}/cart-2/`}>Cart</a>
      </nav>
    </div>
    <details className="homepage-policy-details">
      <summary>Policies &amp; website information</summary>
      <nav aria-label="Policies and website information">
        {policies.map(policy => <a key={policy.url} href={policy.url}>{policy.title}</a>)}
      </nav>
    </details>
    <div className="landing-footer-bottom">
      <p>© {new Date().getFullYear()} Lawyerbano.</p>
      <a href={`${MAIN_ORIGIN}/website-details/`}>Operator &amp; website details <ArrowUpRight aria-hidden="true" size={14} /></a>
    </div>
  </Container></footer>;
}
