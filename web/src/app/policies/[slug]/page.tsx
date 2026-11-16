import Link from "next/link";
import { notFound } from "next/navigation";
import { PageHeading } from "@/components/page-heading";
const policies: Record<
  string,
  { title: string; sections: [string, string, string][] }
> = {
  terms: {
    title: "Terms & course access",
    sections: [
      [
        "enrollment-access",
        "Selected batch and access",
        "The planned purchase covers one selected live batch and five years of that batch’s recordings and materials from purchase. Future batches are purchased separately.",
      ],
      [
        "payments",
        "Course payments",
        "Courses use one-time payments. Displayed course prices include applicable tax. Online enrollment and payments are not available yet.",
      ],
      [
        "certificates",
        "Attendance and certificates",
        "Certificate eligibility requires presence in at least 45% of held classes in the batch. Presence requires at least 45% of the actual duration of a class. Assignment marks do not affect eligibility. Certificates are evaluated after batch completion.",
      ],
      [
        "acceptable-use",
        "Account and acceptable use",
        "The account conduct, upload and enforcement terms are being reviewed. Account access is not available yet.",
      ],
      [
        "intellectual-property",
        "Content and intellectual property",
        "Permissions for course content, instructor materials and learner submissions will be stated in the approved terms before enrollment opens.",
      ],
      [
        "instructors-third-parties",
        "Instructors and external services",
        "Teaching responsibilities, applicable external providers and their terms will be disclosed with the approved course terms.",
      ],
      [
        "education-disclaimer",
        "Educational scope",
        "Course participation does not itself establish professional qualification, accreditation or eligibility to practise law. No placement or professional outcome is guaranteed.",
      ],
    ],
  },
  privacy: {
    title: "Privacy information",
    sections: [
      [
        "contact",
        "Contact enquiries",
        "The callback form requests your name and phone, with optional email and a message, so the team can respond to your enquiry. Callback permission does not sign you up for promotional messages.",
      ],
      [
        "policy-review",
        "Full policy under review",
        "The complete privacy notice, retention periods, rights process, supplier disclosures and applicable age requirements are being reviewed before enrollment opens. For privacy questions, contact support.lawyerbano@gmail.com.",
      ],
    ],
  },
  refunds: {
    title: "Refund information",
    sections: [
      [
        "course-policy",
        "Course-specific policy",
        "The applicable refund terms will be shown before purchase and preserved with the purchase. Refund requests require a manual super-admin decision. No refund period or eligibility bracket is promised on this preview.",
      ],
      [
        "availability",
        "Enrollment status",
        "Online enrollment is not available yet. No payment can be made through this site at this stage.",
      ],
    ],
  },
  "digital-delivery": {
    title: "Digital course delivery",
    sections: [
      [
        "delivery",
        "Online learning",
        "The planned course format combines scheduled live classes, streamed recordings and downloadable study materials. No physical goods are shipped.",
      ],
      [
        "access",
        "Access and availability",
        "Your purchase is for one selected batch. Its recordings and materials have a five-year access term from purchase. Online enrollment and account access are not available yet.",
      ],
    ],
  },
  recordings: {
    title: "Recording information",
    sections: [
      [
        "recordings",
        "Class recordings",
        "Course recordings are intended for streaming within the purchased batch’s access period. Video downloads and offline video access are not included.",
      ],
      [
        "notice",
        "Recording notices",
        "The participant notice, consent handling and content rights will be published before live classes and enrollment open.",
      ],
    ],
  },
};
function getPolicy(slug: string) {
  if (!Object.hasOwn(policies, slug)) notFound();
  return policies[slug];
}
export async function generateMetadata({
  params,
}: {
  params: Promise<{ slug: string }>;
}) {
  return { title: getPolicy((await params).slug).title };
}
export default async function Page({
  params,
}: {
  params: Promise<{ slug: string }>;
}) {
  const { slug } = await params;
  const policy = getPolicy(slug);
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="Information & policies"
        title={policy.title}
        description="Current service information. Final policy wording requires operator review before enrollment opens."
      />
      <div className="max-w-3xl space-y-5">
        {policy.sections.map(([id, title, text]) => (
          <section id={id} key={id} className="surface p-7">
            <h2 className="font-display text-2xl">{title}</h2>
            <p className="mt-4 text-sm leading-7 text-muted-foreground">
              {text}
            </p>
            {((slug === "privacy" && id === "policy-review") ||
              (slug === "terms" && id === "enrollment-access")) && (
              <Link href="/policies/recordings" className="text-link mt-4">
                Class recording information
              </Link>
            )}
          </section>
        ))}
      </div>
      <Link href="/contact#operator" className="text-link mt-9">
        Operator and contact details
      </Link>
    </main>
  );
}
