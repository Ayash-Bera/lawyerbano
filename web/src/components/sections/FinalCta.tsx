import { Container, LandingButton } from "@/components/landing/primitives";
import { platformUrl } from "@/lib/platform";

export function FinalCta() {
  return <section className="landing-final" aria-labelledby="final-heading"><Container>
    <span className="landing-final-rule" aria-hidden="true" /><h2 id="final-heading">Your next argument<br /><em>starts here.</em></h2>
    <p>Give the next brief a better foundation.</p>
    <div className="landing-final-actions"><LandingButton href={platformUrl("/courses")}>Explore courses</LandingButton><LandingButton secondary href={platformUrl("/login")}>Sign in</LandingButton></div>
  </Container></section>;
}
