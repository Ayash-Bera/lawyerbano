import { ArrowDown, ArrowRight, ArrowUpRight, BookOpen, Building2, FileText, MessageSquare, ReceiptText, Scale } from "lucide-react";
import type { ReactNode } from "react";
import { BUNDLES_ORIGIN, MAIN_ORIGIN, quizCategories, subjects } from "./content";
import { HomepageHeader } from "./header";
import { HomepageFooter } from "./footer";
import { PracticeNote } from "./practice-note";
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
  return <section className="lb-hero" aria-labelledby="hero-title"><div className="lb-wrap">
    <div className="lb-hero-grid">
      <div className="lb-hero-copy">
        <span className="lb-eyebrow">For the work beyond the textbook</span>
        <h1 id="hero-title">The law on the page.<br /><em>The judgement<br />in practice.</em></h1>
        <p>Practical legal learning, built around the questions you meet in drafting, disputes and everyday practice. Make room for deeper study between court dates.</p>
        <div className="lb-actions"><AssessmentLink gold /><TextLink href={`${MAIN_ORIGIN}/courses/`}>Browse courses</TextLink></div>
        <div className="lb-hero-note">Read closely. Think independently.</div>
      </div>
      <PracticeNote />
    </div>
    <nav className="lb-index" aria-label="Explore the homepage">
      {[["01", "Find your subject", "#subjects"], ["02", "Choose how to learn", "#learning-options"], ["03", "Our approach", "#about"]].map(([number, label, href]) => <a key={href} href={href}><div><span>{number}</span>{label}</div><ArrowDown size={16} aria-hidden="true" /></a>)}
    </nav>
  </div></section>;
}

function Assessments() {
  return <section id="assessments" className="lb-section lb-assessments" aria-labelledby="assessment-title"><div className="lb-wrap">
    <span className="lb-eyebrow">Assessments / Choose your subject</span>
    <div className="lb-section-head"><h2 id="assessment-title">A question of knowledge.<br /><em>A chance to put it to work.</em></h2><p>Explore eight legal quizzes across professional practice, study and business. Choose the subject that fits your interests.</p></div>
    <ul className="lb-quiz-grid" aria-label="Eight quiz categories">
      {quizCategories.map(quiz => <li className="lb-quiz" key={quiz.title}><span className="lb-eyebrow">{quiz.area}</span><h3>{quiz.title}</h3></li>)}
    </ul>
    <h3 className="lb-tier-heading" id="tier-heading">Two options for every quiz.</h3>
    <p className="lb-tier-intro">Prices apply to one selected quiz. Choose a certificate-only option or add legal reference materials.</p>
    <div className="lb-tier-grid" role="group" aria-labelledby="tier-heading">
      <article className="lb-tier" data-tier="certificate-only">
        <h4>Certificate only</h4><p>For learners who want to assess their knowledge and earn a certificate.</p>
        <div className="lb-price"><span className="lb-sr-only">Current price: </span><strong>₹299</strong><small>per selected quiz</small></div>
        <ul><li>Certificate on passing the assessment and meeting its eligibility requirements</li></ul>
        <AssessmentLink />
      </article>
      <article className="lb-tier lb-tier-plus" data-tier="certificate-materials">
        <h4>Certificate + legal resources</h4><p>Pair your assessment with materials for continued legal study.</p>
        <div className="lb-price"><span className="lb-sr-only">Original reference price: </span><del>₹16,549</del><span className="lb-sr-only">Current price: </span><strong>₹399</strong><small>per selected quiz</small></div>
        <ul><li>Certificate on passing the assessment and meeting its eligibility requirements</li><li>Legal bundles</li><li>Legal dictionary</li><li>Bare acts</li></ul>
        <AssessmentLink gold />
      </article>
    </div>
    <p className="lb-eligibility"><strong>A certificate must be earned.</strong> Payment alone does not qualify you for a certificate. Passing the selected assessment and satisfying its published eligibility requirements are necessary. A Lawyerbano certificate does not confer a degree, a licence to practise or professional accreditation. <a href={`${MAIN_ORIGIN}/certificate-and-assessment/`}>Read the certificate and assessment policy</a>.</p>
  </div></section>;
}

const subjectIcons = [FileText, Scale, MessageSquare, ReceiptText, Building2, BookOpen];

function Subjects() {
  return <section id="subjects" className="lb-section" aria-labelledby="subjects-title"><div className="lb-wrap">
    <span className="lb-eyebrow"><b>01 /</b> Areas of practice</span>
    <div className="lb-section-head"><h2 id="subjects-title">The work behind<br /><em>the argument.</em></h2><p>From a carefully drafted clause to a question put in court. Explore the decisions that shape legal practice.</p></div>
    <p className="lb-preview-notice"><span aria-hidden="true">i</span>These are illustrative areas of study, not published course or assessment offers. Check current course pages for availability, faculty, batches and fees.</p>
    <div className="lb-subjects">{subjects.map((subject, index) => {
      const Icon = subjectIcons[index];
      return <article className="lb-subject" key={subject.title}>
        <div className="lb-subject-top"><Icon aria-hidden="true" strokeWidth={1.4} /><span aria-hidden="true">{subject.numeral}</span></div>
        <span className="lb-eyebrow">{subject.area}</span><h3>{subject.title}</h3><p>{subject.copy}</p><small>Illustrative subject preview</small>
      </article>;
    })}</div>
    <div className="lb-section-end"><p>Have a particular question or area of practice in mind?</p><TextLink href={`${MAIN_ORIGIN}/courses/`}>Browse current courses</TextLink></div>
  </div></section>;
}

const learningOptions = [
  { eyebrow: "Choose a course", title: "A focused brief.", copy: "Explore one subject with a clear purpose for your next matter.", items: ["Read the published course outline", "Review the faculty and batch", "Check the listed fee before enrolling"], link: "Explore courses", href: `${MAIN_ORIGIN}/courses/` },
  { eyebrow: "Learn with purpose", title: "Your next area of practice.", copy: "Find the depth of study that fits the work you want to take on.", items: ["Compare the current subjects", "Choose a course and its batch", "Read the access and purchase terms"], link: "Find your course", href: `${MAIN_ORIGIN}/courses/` },
  { eyebrow: "For colleagues", title: "A shared question.", copy: "Discuss what you and your colleagues would like to learn.", items: ["Tell us the area of law", "Describe your learning requirements", "Ask about current course options"], link: "Contact us", href: `${MAIN_ORIGIN}/contact/` },
];

function LearningOptions() {
  return <section id="learning-options" className="lb-section lb-learning" aria-labelledby="learning-title"><div className="lb-wrap">
    <span className="lb-eyebrow"><b>02 /</b> Learning options</span>
    <div className="lb-section-head"><h2 id="learning-title">Start with the question<br /><em>on your desk.</em></h2><p>Choose a course for the work you want to do. Review its outline, batch and fee before making a commitment.</p></div>
    <div className="lb-learning-grid">{learningOptions.map(option => <article className="lb-option" key={option.title}>
      <span className="lb-eyebrow">{option.eyebrow}</span><h3>{option.title}</h3><p>{option.copy}</p><ul>{option.items.map(item => <li key={item}>{item}</li>)}</ul><TextLink href={option.href}>{option.link}</TextLink>
    </article>)}</div>
    <p className="lb-purchase-note">A planning guide, not a price list. Course purchases are one-time and tied to the selected course and batch. This page offers no membership or subscription. Refer to each published offer for its terms.</p>
  </div></section>;
}

const principles = [
  ["I", "Begin with the brief.", "The question in front of a lawyer gives legal knowledge its purpose. We put that practical context at the centre of learning."],
  ["II", "Make room for judgement.", "A provision is a starting point. The harder work is deciding how it applies, what it leaves open and which argument deserves to be made."],
  ["III", "Keep returning to the law.", "Practice changes. Thoughtful study gives advocates space to revisit their assumptions and approach the next matter with greater care."],
];

function About() {
  return <section id="about" className="lb-section lb-about" aria-labelledby="about-title"><div className="lb-wrap">
    <span className="lb-eyebrow"><b>03 /</b> About Lawyerbano</span>
    <div className="lb-about-grid">
      <div className="lb-about-statement">
        <h2 id="about-title">Knowing the law<br />is a beginning.<br /><em>Learning to practise<br />it is a discipline.</em></h2>
        <p>Lawyerbano is a place for serious legal learning, built around the questions advocates encounter in practice. Lawyerbano is a unit of Doctem Infra LLP.</p>
        <div className="lb-about-seal"><BookOpen strokeWidth={1.4} aria-hidden="true" /><p>A considered approach<br />to the practice of law.</p></div>
      </div>
      <div>{principles.map(([number, title, copy]) => <article className="lb-principle" key={number}><span aria-hidden="true">{number}</span><div><h3>{title}</h3><p>{copy}</p></div></article>)}<TextLink href={`${MAIN_ORIGIN}/about/`}>More about Lawyerbano</TextLink></div>
    </div>
  </div></section>;
}

export function MainHomepage() {
  return <div className="main-home">
    <HomepageHeader />
    <main id="main-content" tabIndex={-1}>
      <Hero /><Assessments /><Subjects /><LearningOptions /><About />
      <div className="lb-wrap"><section className="lb-help" aria-labelledby="help-title">
        <div><h2 id="help-title">Your next brief starts here.</h2><p>Choose a course, ask a question, or return to your learning.</p></div>
        <div className="lb-actions"><TextLink href={`${MAIN_ORIGIN}/contact/`}>Talk to us</TextLink><a className="lb-button" href={`${MAIN_ORIGIN}/dashboard/`}>My learning <ArrowUpRight size={18} aria-hidden="true" /></a></div>
      </section></div>
    </main>
    <HomepageFooter />
  </div>;
}
