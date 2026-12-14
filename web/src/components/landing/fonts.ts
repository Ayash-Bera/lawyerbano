import localFont from "next/font/local";

export const displayFont = localFont({
  src: [
    { path: "../../fonts/switzer-variable.woff2", weight: "100 900", style: "normal" },
    { path: "../../fonts/switzer-variable-italic.woff2", weight: "100 900", style: "italic" },
  ],
  variable: "--font-landing-display",
  display: "swap",
  adjustFontFallback: false,
});

export const bodyFont = localFont({
  src: "../../fonts/inter.woff2",
  weight: "400 500",
  variable: "--font-landing-body",
  display: "swap",
  adjustFontFallback: "Arial",
});
