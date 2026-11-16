import { WorkspaceShell } from "@/components/workspace-shell";
export const metadata = {
  title: "Your learning space",
  robots: { index: false, follow: false },
};
export default async function Page({
  params,
}: {
  params: Promise<{ section?: string[] }>;
}) {
  return <WorkspaceShell role="student" section={(await params).section} />;
}
