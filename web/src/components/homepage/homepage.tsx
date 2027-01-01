import Image from "next/image";
import { ArrowRight, ArrowUpRight, Check } from "lucide-react";
import type { ReactNode } from "react";
import { BUNDLES_ORIGIN, MAIN_ORIGIN, courses, quizCategories } from "./content";
import { HomepageHeader } from "./header";
import { HomepageFooter } from "./footer";
import "@/styles/homepage.css";

function AssessmentLink({ gold = false }: { gold?: boolean }) {
  return <a className={`lb-button${gold ? " lb-button-gold" : ""}`} href={`${BUNDLES_ORIGIN}/`}>
    Explore assessments <ArrowUpRight size={18} aria-hidden="true" />
  </a>;
}

function TextLink({ href, children }: { href: string; children: ReactNode }) {
  return <a className="lb-textlink" href={href}>{children}<ArrowRight size={18} aria-hidden="true" /></a>;
}

function Hero() {
  return <section className="lb-hero" aria-labelledby="hero-title">
    <div className="lb-wrap lb-hero-grid">
      <div className="lb-hero-copy">
        <h1 id="hero-title">Where Legal<br />Knowledge<br /><em>Becomes Legal Skill</em></h1>
        <p>Practical legal learning for students, advocates and professionals. Find a course, explore a subject, and take the next step in your legal education.</p>
        <div className="lb-actions">
          <AssessmentLink gold />
          <TextLink href={`${MAIN_ORIGIN}/courses/`}>Browse courses</TextLink>
        </div>
      </div>
      <div className="lb-hero-image">
        <Image src="/homepage/hero.jpg" alt="A reader studying a law book at a desk" width={683} height={1024} preload unoptimized />
      </div>
    </div>
  </section>;
}

function Assessments() {
  return <section id="assessments" className="lb-section lb-assessments" aria-labelledby="assessment-title">
    <div className="lb-wrap">
      <div className="lb-section-head">
        <div><span className="lb-eyebrow">Lawyerbano assessments</span><h2 id="assessment-title">Find your subject.</h2></div>
        <p>Eight legal quiz categories, from professional practice to the foundations of law.</p>
      </div>
      <ul className="lb-quiz-grid" aria-label="Eight quiz categories">
        {quizCategories.map(quiz => <li className="lb-quiz" key={quiz.title}>
          <p className="lb-quiz-area">{quiz.area}</p>
          <h3>{quiz.title}</h3>
        </li>)}
      </ul>
      <p className="lb-availability">Quiz enrolment is not open yet. Available assessments and purchase options will be listed on the assessments site.</p>
    </div>
  </section>;
}

function PriceOptions() {
  return <section id="pricing" className="lb-section lb-pricing" aria-labelledby="tier-heading">
    <div className="lb-wrap">
      <div className="lb-section-head">
        <div><span className="lb-eyebrow">Choose your option</span><h2 id="tier-heading">One quiz. Two ways to learn.</h2></div>
        <p>Prices apply to one selected quiz. Add legal reference materials for continued study.</p>
      </div>
      <div className="lb-tier-grid" role="group" aria-labelledby="tier-heading">
        <article className="lb-tier" data-tier="certificate-only">
          <div className="lb-tier-top">
            <h3>Certificate only</h3>
            <div className="lb-price"><span className="lb-sr-only">Current price: </span><strong>₹299</strong><small>per selected quiz</small></div>
          </div>
          <p>Assess your knowledge and earn a certificate when you pass.</p>
          <ul><li><Check aria-hidden="true" size={18} /><span>Certificate on passing the assessment and meeting its eligibility requirements</span></li></ul>
          <AssessmentLink />
        </article>
        <article className="lb-tier lb-tier-plus" data-tier="certificate-materials">
          <div className="lb-tier-top">
            <h3>Certificate + legal resources</h3>
            <div className="lb-price"><span className="lb-sr-only">Original reference price: </span><del>₹16,549</del><span className="lb-sr-only">Current price: </span><strong>₹399</strong><small>per selected quiz</small></div>
          </div>
          <p>Assessment with legal reference materials.</p>
          <ul>
            <li><Check aria-hidden="true" size={18} /><span>Certificate on passing the assessment and meeting its eligibility requirements</span></li>
            <li><Check aria-hidden="true" size={18} /><span>Legal bundles</span></li>
            <li><Check aria-hidden="true" size={18} /><span>Legal dictionary</span></li>
            <li><Check aria-hidden="true" size={18} /><span>Bare acts</span></li>
          </ul>
          <AssessmentLink gold />
        </article>
      </div>
      <p className="lb-eligibility"><strong>A certificate must be earned.</strong> Payment alone does not qualify you for a certificate. Passing the selected assessment and satisfying its published eligibility requirements are necessary. A Lawyerbano certificate does not confer a degree, a licence to practise or professional accreditation. <a href={`${MAIN_ORIGIN}/certificate-and-assessment/`}>Read the certificate and assessment policy</a>.</p>
    </div>
  </section>;
}

function Courses() {
  return <section id="courses" className="lb-section lb-courses" aria-labelledby="courses-title">
    <div className="lb-wrap">
      <div className="lb-section-head">
        <div><span className="lb-eyebrow">Explore legal learning</span><h2 id="courses-title">Courses for your next step.</h2></div>
        <TextLink href={`${MAIN_ORIGIN}/courses/`}>View all courses</TextLink>
      </div>
      <div className="lb-course-grid">
        {courses.map(course => <article className="lb-course" key={course.href}>
          <a href={course.href}>
            <Image src={course.image} alt="" width={768} height={432} unoptimized />
            <div className="lb-course-body">
              <h3>{course.title}</h3>
              <span className="lb-course-action">View course <ArrowUpRight size={18} aria-hidden="true" /></span>
            </div>
          </a>
        </article>)}
      </div>
      <p className="lb-course-note">Review each course page for its current outline, faculty, batches, fees and access terms before enrolling.</p>
      <p className="lb-purchase-note">Course purchases are one-time and tied to the selected course and batch. This page offers no membership or subscription. Refer to each published offer for its terms.</p>
    </div>
  </section>;
}

function About() {
  return <section id="about" className="lb-section lb-about" aria-labelledby="about-title">
    <div className="lb-wrap lb-about-grid">
      <h2 id="about-title">About Lawyerbano.</h2>
      <div>
        <p>Lawyerbano brings legal courses and subject assessments together for students, advocates and professionals. Lawyerbano is a unit of Doctem Infra LLP.</p>
        <TextLink href={`${MAIN_ORIGIN}/about/`}>More about Lawyerbano</TextLink>
      </div>
    </div>
  </section>;
}

export function MainHomepage() {
  return <div className="main-home">
    <HomepageHeader />
    <main id="main-content" tabIndex={-1}>
      <Hero /><Assessments /><PriceOptions /><Courses /><About />
      <section className="lb-help" aria-labelledby="help-title">
        <div className="lb-wrap lb-help-row">
          <div><h2 id="help-title">Need help choosing?</h2><p>Ask about a course or return to your learning.</p></div>
          <div className="lb-actions">
            <a className="lb-button" href={`${MAIN_ORIGIN}/contact/`}>Talk to us <ArrowUpRight size={18} aria-hidden="true" /></a>
            <TextLink href={`${MAIN_ORIGIN}/dashboard/`}>My learning</TextLink>
          </div>
        </div>
      </section>
    </main>
    <HomepageFooter />
  </div>;
}
