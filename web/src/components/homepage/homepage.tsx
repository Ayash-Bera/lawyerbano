import { AboutImage } from "@/components/landing/about-image";
import { HeroScene } from "@/components/landing/hero-scene";
import { LandingMotion } from "@/components/landing/motion-provider";
import { Container, Eyebrow, LandingButton } from "@/components/landing/primitives";
import { Reveal } from "@/components/landing/reveal";
import { ProofStrip } from "@/components/sections/ProofStrip";
import { siteConfig } from "@/site.config";
import { BUNDLES_ORIGIN, MAIN_ORIGIN, courses, quizCategories } from "./content";
import { HomepageHeader } from "./header";
import { HomepageFooter } from "./footer";
import "@/styles/landing.css";
import "@/styles/homepage.css";

function Hero() {
  return <HeroScene>
    <h1 id="hero-heading"><span>{siteConfig.hero.title}</span><em>{siteConfig.hero.emphasis}</em></h1>
    <p className="landing-hero-description">{siteConfig.hero.description}</p>
    <div className="landing-hero-actions">
      <LandingButton href={`${BUNDLES_ORIGIN}/`}>Explore assessments</LandingButton>
      <a className="landing-text-link" href="#pricing">View pricing</a>
    </div>
    <p className="landing-hero-note">{siteConfig.hero.note}</p>
  </HeroScene>;
}

function Assessments() {
  return <section id="assessments" className="landing-section" aria-labelledby="assessment-title"><span id="subjects" className="homepage-anchor" aria-hidden="true" /><Container>
    <Reveal className="landing-section-heading">
      <div><Eyebrow>§ I · Assessments</Eyebrow><h2 id="assessment-title">Find your<br /><em>next subject.</em></h2></div>
      <p>Eight legal quiz categories, from professional practice to the foundations of law.</p>
    </Reveal>
    <p className="landing-preview-notice">Quiz enrolment is not open yet. Available assessments and purchase options will be listed on the assessments site.</p>
    <ul className="landing-course-grid homepage-quiz-grid" aria-label="Eight quiz categories">
      {quizCategories.map((quiz, index) => <li className="landing-course-card homepage-quiz" key={quiz.title}>
        <span className="landing-course-numeral" aria-hidden="true">{["I", "II", "III", "IV", "V", "VI", "VII", "VIII"][index]}</span>
        <p className="landing-course-area">{quiz.area}</p><h3>{quiz.title}</h3>
        <div className="landing-course-bottom"><a href={`${BUNDLES_ORIGIN}/`}>View assessments</a></div>
      </li>)}
    </ul>
  </Container></section>;
}

function PriceOptions() {
  return <section id="pricing" className="landing-section landing-pricing" aria-labelledby="tier-heading"><span id="learning-options" className="homepage-anchor" aria-hidden="true" /><Container>
    <Reveal className="landing-section-heading">
      <div><Eyebrow>§ II · Pricing</Eyebrow><h2 id="tier-heading">One quiz.<br /><em>Two ways to learn.</em></h2></div>
      <p>Prices apply to one selected quiz. Add legal reference materials for continued study.</p>
    </Reveal>
    <div className="landing-pricing-grid homepage-pricing-grid" role="group" aria-labelledby="tier-heading">
      <article className="landing-price-card" data-tier="certificate-only">
        <p className="landing-price-label">Assess your knowledge</p><h3>Certificate only</h3>
        <div className="homepage-price"><span className="homepage-sr-only">Current price: </span><strong>₹299</strong><small>per selected quiz</small></div>
        <p className="landing-price-note">Assess your knowledge and earn a certificate when you pass.</p>
        <ul><li>Certificate on passing the assessment and meeting its eligibility requirements</li></ul>
        <LandingButton secondary href={`${BUNDLES_ORIGIN}/`}>Explore assessments</LandingButton>
      </article>
      <article className="landing-price-card landing-price-featured" data-tier="certificate-materials">
        <p className="landing-price-label">Keep learning</p><h3>Certificate + legal resources</h3>
        <div className="homepage-price"><span className="homepage-sr-only">Original reference price: </span><del>₹16,549</del><span className="homepage-sr-only">Current price: </span><strong>₹399</strong><small>per selected quiz</small></div>
        <p className="landing-price-note">Assessment with legal reference materials.</p>
        <ul><li>Certificate on passing the assessment and meeting its eligibility requirements</li><li>Legal bundles</li><li>Legal dictionary</li><li>Bare acts</li></ul>
        <LandingButton href={`${BUNDLES_ORIGIN}/`}>Explore assessments</LandingButton>
      </article>
    </div>
    <p className="homepage-eligibility"><strong>A certificate must be earned.</strong> Payment alone does not qualify you for a certificate. Passing the selected assessment and satisfying its published eligibility requirements are necessary. A Lawyerbano certificate does not confer a degree, a licence to practise or professional accreditation. <a href={`${MAIN_ORIGIN}/certificate-and-assessment/`}>Read the certificate and assessment policy</a>.</p>
  </Container></section>;
}

function Courses() {
  return <section id="courses" className="landing-section" aria-labelledby="courses-title"><Container>
    <Reveal className="landing-section-heading">
      <div><Eyebrow>§ III · Courses</Eyebrow><h2 id="courses-title">The work behind<br /><em>the argument.</em></h2></div>
      <p>Find a course for your next step in legal practice.</p>
    </Reveal>
    <p className="landing-preview-notice">Review each course page for its current outline, faculty, batches, fees and access terms before enrolling.</p>
    <div className="landing-course-grid homepage-course-grid">{courses.map((course, index) => <article className="landing-course-card" key={course.href}>
      <span className="landing-course-numeral" aria-hidden="true">{["I", "II", "III"][index]}</span>
      <p className="landing-course-area">Legal learning</p><h3>{course.title}</h3>
      <div className="landing-course-bottom"><a href={course.href}>View course<span className="homepage-sr-only">: {course.title}</span></a></div>
    </article>)}</div>
    <div className="landing-section-action"><LandingButton secondary href={`${MAIN_ORIGIN}/courses/`}>View all courses</LandingButton></div>
    <p className="landing-pricing-footnote">Course purchases are one-time and tied to the selected course and batch. This page offers no membership or subscription. Refer to each published offer for its terms.</p>
  </Container></section>;
}

const principles = [
  ["I", "Begin with the brief.", "The question in front of a lawyer gives legal knowledge its purpose. We put that practical context at the centre of learning."],
  ["II", "Make room for judgement.", "A provision is a starting point. The harder work is deciding how it applies, what it leaves open and which argument deserves to be made."],
  ["III", "Keep returning to the law.", "Practice changes. Thoughtful study gives advocates space to revisit their assumptions and approach the next matter with greater care."],
] as const;

function About() {
  return <section id="about" className="landing-section landing-about" aria-labelledby="about-title"><Container>
    <Eyebrow>§ IV · About LawyerBano</Eyebrow>
    <Reveal><h2 id="about-title" className="landing-about-statement">Knowing the law is a beginning.<br /><em>Learning to practise it is a discipline.</em></h2></Reveal>
    <div className="landing-about-grid"><AboutImage /><div className="landing-principles">
      <p className="landing-about-intro">Lawyerbano brings legal courses and subject assessments together for students, advocates and professionals. Lawyerbano is a unit of Doctem Infra LLP.</p>
      {principles.map(([number, title, copy]) => <article key={number}><span aria-hidden="true">{number}</span><div><h3>{title}</h3><p>{copy}</p></div></article>)}
      <a href={`${MAIN_ORIGIN}/about/`} className="landing-text-link">More about Lawyerbano</a>
    </div></div>
  </Container></section>;
}

export function MainHomepage({ fontClass = "" }: { fontClass?: string }) {
  return <div className={`landing-page main-home ${fontClass}`}>
    <LandingMotion>
      <HomepageHeader fontClass={fontClass} />
      <main id="main-content" tabIndex={-1}>
        <Hero /><ProofStrip /><Assessments /><PriceOptions /><Courses /><About />
        <section className="landing-final" aria-labelledby="help-title"><Container>
          <span className="landing-final-rule" aria-hidden="true" /><h2 id="help-title">Your next argument<br /><em>starts here.</em></h2>
          <p>Ask about a course or return to your learning.</p>
          <div className="landing-final-actions"><LandingButton href={`${MAIN_ORIGIN}/contact/`}>Talk to us</LandingButton><LandingButton secondary href={`${MAIN_ORIGIN}/dashboard/`}>My learning</LandingButton></div>
        </Container></section>
      </main>
      <HomepageFooter />
    </LandingMotion>
  </div>;
}
