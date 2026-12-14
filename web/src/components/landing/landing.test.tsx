import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { Hero } from "@/components/sections/Hero";
import { Courses } from "@/components/sections/Courses";
import { Pricing } from "@/components/sections/Pricing";
import { About } from "@/components/sections/About";
import { FinalCta } from "@/components/sections/FinalCta";
import { Footer } from "@/components/sections/Footer";

beforeEach(() => { vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", "local"); vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "http://127.0.0.1:3187"); });
afterEach(() => vi.unstubAllEnvs());

it("renders readable hero content and same-tab destinations before hydration", () => {
  const html = renderToStaticMarkup(<Hero />);
  expect(html).toContain("Law, taught by");
  expect(html).toContain("those who practise it.");
  expect(html).toContain("Practical courses for working lawyers.");
  expect(html.match(/<h1\b/g)).toHaveLength(1);
  expect(html).toContain('href="http://127.0.0.1:3187/courses"');
  expect(html).toContain('href="#pricing"');
  expect(html).not.toContain('target="_blank"');
  expect(html).not.toContain('data-motion="true"');
  expect(html).not.toContain('data-scrub="true"');
  expect(html).toContain("mask-image:none");
  expect(html).not.toContain('class="landing-hero-copy" style="opacity:0');
});

it("qualifies every curriculum preview and keeps fees and faculty unasserted", () => {
  const html = renderToStaticMarkup(<Courses />);
  expect(html).toContain("not published course offers");
  expect(html.match(/Illustrative curriculum/g)).toHaveLength(6);
  expect(html).not.toMatch(/₹|2,000|rating|Professor/);
  expect(html.match(/href="http:\/\/127\.0\.0\.1:3187\/courses"/g)).toHaveLength(7);
});

it("uses course-specific purchase guidance and real contact and policy destinations", () => {
  const html = renderToStaticMarkup(<><Pricing /><About /><FinalCta /><Footer /></>);
  expect(html).toContain("Planning guide, not a price list");
  expect(html).toContain("One-time, course-specific purchase");
  for (const href of ["/contact", "/about", "/policies/terms", "/policies/privacy", "/policies/refunds", "/support", "http://127.0.0.1:3187/login"]) expect(html).toContain(`href="${href}"`);
  expect(html).not.toContain('href="#"');
  expect(html).not.toMatch(/MOST CHOSEN|₹|money.back|guarantee/i);
});
