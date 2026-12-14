import { Container, Eyebrow, LandingButton } from "@/components/landing/primitives";
import { Reveal } from "@/components/landing/reveal";
import { coursePreviews } from "@/content/courses";
import { platformUrl } from "@/lib/platform";
import { siteConfig } from "@/site.config";

export function Courses() {
  return <section id="courses" className="landing-section" aria-labelledby="courses-heading"><Container>
    <Reveal className="landing-section-heading"><div><Eyebrow>§ I · Courses</Eyebrow><h2 id="courses-heading">The work behind<br /><em>the argument.</em></h2></div><p>From a carefully drafted clause to a question put in court. Study the decisions that shape legal practice.</p></Reveal>
    <p className="landing-preview-notice">{siteConfig.previewNotice}</p>
    <div className="landing-course-grid">{coursePreviews.map(course => <article className="landing-course-card" key={course.numeral}>
      <span className="landing-course-numeral" aria-hidden="true">{course.numeral}</span>
      <p className="landing-course-area">{course.area}</p>
      <h3>{course.title}</h3><p className="landing-course-outcome">{course.outcome}</p>
      <div className="landing-course-bottom"><span>Illustrative curriculum</span><a href={platformUrl("/courses")} aria-label={`Check published courses for ${course.title}`}>See available courses</a></div>
    </article>)}</div>
    <div className="landing-section-action"><LandingButton secondary href={platformUrl("/courses")}>View all courses</LandingButton></div>
  </Container></section>;
}
