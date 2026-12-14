import type { Metadata } from "next";
import "./globals.css";
import "@fontsource/inter/400.css";
import "@fontsource/inter/500.css";
import "@fontsource/inter/600.css";
import "@fontsource/inter/700.css";
import "@fontsource/playfair-display/400.css";
import "@fontsource/playfair-display/400-italic.css";
import "@/styles/brand.css";
import { SiteHeader } from "@/components/site-header";
import { SiteFooter } from "@/components/site-footer";
import { SessionProvider } from "@/components/session-provider";
import { StandardChrome } from "@/components/standard-chrome";

export const metadata: Metadata = {
  title: {
    default: "LawyerBano | Legal learning, thoughtfully taught",
    template: "%s | LawyerBano",
  },
  description:
    "Explore legal education with LawyerBano. Find courses, learn about upcoming batches, and speak with us about your learning interests.",
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" data-scroll-behavior="smooth">
      <body>
        <a className="skip-link" href="#main-content">
          Skip to content
        </a>
        <SessionProvider>
          <StandardChrome><SiteHeader /></StandardChrome>
          {children}
          <StandardChrome><SiteFooter /></StandardChrome>
        </SessionProvider>
      </body>
    </html>
  );
}
