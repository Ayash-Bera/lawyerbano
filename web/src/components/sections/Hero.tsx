import { HeroScene } from "@/components/landing/hero-scene";
import { LandingButton } from "@/components/landing/primitives";
import { platformUrl } from "@/lib/platform";
import { siteConfig } from "@/site.config";

export function Hero() {
  return <HeroScene>
    <h1 id="hero-heading"><span>{siteConfig.hero.title}</span><em>{siteConfig.hero.emphasis}</em></h1>
    <p className="landing-hero-description">{siteConfig.hero.description}</p>
    <div className="landing-hero-actions"><LandingButton href={platformUrl("/courses")}>Explore courses</LandingButton><a className="landing-text-link" href="#pricing">View pricing</a></div>
    <p className="landing-hero-note">{siteConfig.hero.note}</p>
  </HeroScene>;
}
