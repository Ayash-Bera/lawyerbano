import { CatalogueSkeleton } from "@/components/course-catalogue";
export default function Loading() {
  return (
    <main id="main-content" className="site-container section-space">
      <p className="eyebrow mb-8">Loading the course catalogue</p>
      <CatalogueSkeleton />
    </main>
  );
}
