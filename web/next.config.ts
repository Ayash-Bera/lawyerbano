import type { NextConfig } from "next";
import { liveSDKHeaders } from "./live-sdk/headers.mjs";
import { resolveSiteMode } from "./src/lib/site-mode";

resolveSiteMode(process.env.LAWYERBANO_SITE_MODE);

const nextConfig: NextConfig = {
  devIndicators: false,
  async headers() {
    return liveSDKHeaders(process.env.LIVE_SDK_NETWORK_ENABLED);
  },
  async redirects() {
    const policies: Record<string, string> = {
      "website-details": "/contact#operator",
      terms: "/policies/terms",
      "privacy-policy": "/policies/privacy",
      "payment-terms": "/policies/terms#payments",
      refund_returns: "/policies/refunds",
      "course-enrollment-and-access": "/policies/terms#enrollment-access",
      "service-delivery": "/policies/digital-delivery",
      "grievance-redressal": "/grievance",
      disclaimer: "/policies/terms#education-disclaimer",
      "intellectual-property-and-copyright":
        "/policies/terms#intellectual-property",
      "user-account-and-acceptable-use": "/policies/terms#acceptable-use",
      "shipping-and-delivery": "/policies/digital-delivery",
      "subscription-and-auto-renewal": "/policies/terms#payments",
      "certificate-and-assessment": "/policies/terms#certificates",
      "instructor-and-third-party-services":
        "/policies/terms#instructors-third-parties",
      "accessibility-and-technical-support":
        "/support#accessibility-technical-support",
      "about-us": "/about",
    };
    return Object.entries(policies).map(([source, destination]) => ({
      source: `/${source}`,
      destination,
      permanent: true,
    }));
  },
  turbopack: {
    rules: {
      "*.css": {
        loaders: ["@tailwindcss/turbopack"],
        as: "*.css",
      },
    },
  },
};

export default nextConfig;
