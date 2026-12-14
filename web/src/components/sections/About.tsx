import { AboutImage } from "@/components/landing/about-image";
import { Container, Eyebrow } from "@/components/landing/primitives";
import { Reveal } from "@/components/landing/reveal";
import Link from "@/components/document-policy-link";

const principles = [
  ["I", "Begin with the brief.", "The question in front of a lawyer gives legal knowledge its purpose. We put that practical context at the centre of learning."],
  ["II", "Make room for judgement.", "A provision is a starting point. The harder work is deciding how it applies, what it leaves open and which argument deserves to be made."],
  ["III", "Keep returning to the law.", "Practice changes. Thoughtful study gives advocates space to revisit their assumptions and approach the next matter with greater care."],
] as const;

export function About() {
  return <section id="about" className="landing-section landing-about" aria-labelledby="about-heading"><Container>
    <Eyebrow>§ III · About LawyerBano</Eyebrow>
    <Reveal><h2 id="about-heading" className="landing-about-statement">Knowing the law is a beginning.<br /><em>Learning to practise it is a discipline.</em></h2></Reveal>
    <div className="landing-about-grid"><AboutImage />
      <div className="landing-principles"><p className="landing-about-intro">LawyerBano is a place for serious legal learning, built around the questions advocates encounter in practice. A unit of Docteem Infra LLP.</p>
        {principles.map(([number, title, copy]) => <article key={number}><span aria-hidden="true">{number}</span><div><h3>{title}</h3><p>{copy}</p></div></article>)}
        <Link href="/about" prefetch={false} className="landing-text-link">More about LawyerBano</Link>
      </div></div>
  </Container></section>;
}
