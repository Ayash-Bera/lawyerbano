import type { Metadata } from "next";
import { LandingHeader } from "@/components/landing/header";
import { LandingMotion } from "@/components/landing/motion-provider";
import { displayFont, bodyFont } from "@/components/landing/fonts";
import { Hero } from "@/components/sections/Hero";
import { ProofStrip } from "@/components/sections/ProofStrip";
import { Courses } from "@/components/sections/Courses";
import { Pricing } from "@/components/sections/Pricing";
import { About } from "@/components/sections/About";
import { FinalCta } from "@/components/sections/FinalCta";
import { Footer } from "@/components/sections/Footer";
import { siteConfig } from "@/site.config";
import { platformUrl } from "@/lib/platform";
import "@/styles/landing.css";

export const dynamic = "force-dynamic";
const platformOrigin = platformUrl();
export const metadata: Metadata = {
  metadataBase: new URL(platformOrigin),
  title: { absolute: "LawyerBano | Practical law courses for working lawyers" },
  description: siteConfig.description,
  alternates: { canonical: platformOrigin },
  icons: { icon: "/lawyerbano-logo.png" },
  openGraph: {
    title: "LawyerBano | The work behind the argument",
    description: siteConfig.description,
    url: platformOrigin,
    type: "website",
    images: [{ url: "/landing-og", width: 1200, height: 630, alt: "LawyerBano: Law, taught by those who practise it. Lady Justice in gold side light." }],
  },
};

export default function Home() {
  return <div className={`landing-page ${displayFont.variable} ${bodyFont.variable}`}>
    <LandingMotion>
      <LandingHeader fontClass={`${displayFont.variable} ${bodyFont.variable}`} />
      <main id="main-content"><Hero /><ProofStrip /><Courses /><Pricing /><About /><FinalCta /></main>
      <Footer />
    </LandingMotion>
    <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: JSON.stringify({
      "@context": "https://schema.org", "@type": "EducationalOrganization",
      name: siteConfig.name, url: platformOrigin, description: siteConfig.description,
      logo: `${platformOrigin}/lawyerbano-logo.png`,
    }).replace(/</g, "\\u003c") }} />
  </div>;
}
