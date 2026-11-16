import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "Grievance support" };
export default function Page() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="Support"
        title="Raise a concern."
        description="Please send your concern to support.lawyerbano@gmail.com with enough detail for the team to understand what happened."
      />
      <section className="surface max-w-2xl p-8">
        <h2 className="font-display text-2xl">Contact LawyerBano</h2>
        <p className="mt-4 text-sm leading-7 text-muted-foreground">
          Include the relevant course or page and a way to contact you. Do not
          send passwords, payment credentials or sensitive client documents.
        </p>
        <a
          href="mailto:support.lawyerbano@gmail.com"
          className="text-link mt-5 break-all"
        >
          support.lawyerbano@gmail.com
        </a>
        <p className="mt-6 text-sm leading-7 text-muted-foreground">
          The formal grievance officer details and applicable process are under
          review and will be published before enrollment opens.
        </p>
      </section>
    </main>
  );
}
