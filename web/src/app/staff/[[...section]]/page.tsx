import { WorkspaceShell } from "@/components/workspace-shell";
export const metadata = {
  title: "Staff workspace",
  robots: { index: false, follow: false },
};
export default async function Page({
  params,
}: {
  params: Promise<{ section?: string[] }>;
}) {
  return <WorkspaceShell role="staff" section={(await params).section} />;
}
