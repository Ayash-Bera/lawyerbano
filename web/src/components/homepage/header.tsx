import { LandingHeader } from "@/components/landing/header";
import { BUNDLES_ORIGIN, MAIN_ORIGIN } from "./content";

const navigation = [["Assessments", "#assessments"], ["Courses", "#courses"], ["Pricing", "#pricing"], ["About", "#about"]] as const;
const mobileLinks = [
  ["Contact", `${MAIN_ORIGIN}/contact/`],
  ["My account", `${MAIN_ORIGIN}/my-account/`],
  ["Register", `${MAIN_ORIGIN}/student-registration/`],
  ["Cart", `${MAIN_ORIGIN}/cart-2/`],
] as const;

export function HomepageHeader({ fontClass = "" }: { fontClass?: string }) {
  return <LandingHeader fontClass={fontClass} navigation={navigation}
    accountHref={`${MAIN_ORIGIN}/dashboard/`} accountLabel="My learning"
    actionHref={`${BUNDLES_ORIGIN}/`} actionLabel="Explore assessments" mobileLinks={mobileLinks} />;
}
