import { Container, Eyebrow, LandingButton } from "@/components/landing/primitives";
import { Reveal } from "@/components/landing/reveal";
import { learningOptions } from "@/content/pricing";
import { platformUrl } from "@/lib/platform";
import { siteConfig } from "@/site.config";

export function Pricing() {
  return <section id="pricing" className="landing-section landing-pricing" aria-labelledby="pricing-heading"><Container>
    <Reveal className="landing-section-heading"><div><Eyebrow>§ II · Pricing</Eyebrow><h2 id="pricing-heading">Invest in your<br /><em>next area of practice.</em></h2></div><p>Choose a course for the work you want to do. Review its batch and fee before making a commitment.</p></Reveal>
    <p className="landing-preview-notice">{siteConfig.pricingNotice}</p>
    <div className="landing-pricing-grid">{learningOptions.map(option => <article key={option.title} className={`landing-price-card${option.primary ? " landing-price-featured" : ""}`}>
      <p className="landing-price-label">{option.label}</p><h3>{option.title}</h3>
      <p className="landing-price-value">{option.value}</p><p className="landing-price-note">{option.note}</p>
      <ul>{option.details.map(detail => <li key={detail}>{detail}</li>)}</ul>
      <LandingButton secondary={!option.primary} href={option.path === "/contact" ? "/contact" : platformUrl(option.path)}>{option.action}</LandingButton>
    </article>)}</div>
    <p className="landing-pricing-footnote">No membership or subscription is offered on this page. Refer to each published course for its terms.</p>
  </Container></section>;
}
