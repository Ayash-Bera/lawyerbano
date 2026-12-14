import { Container } from "@/components/landing/primitives";

export function ProofStrip() {
  return <section className="landing-proof" aria-label="Our learning priorities"><Container>
    <div><span>Practice</span><p>Beyond the textbook</p></div>
    <div><span>Perspective</span><p>Questions worth asking</p></div>
    <div><span>Purpose</span><p>Learning for your next brief</p></div>
  </Container></section>;
}
