/* eslint-disable @next/next/no-img-element -- ImageResponse requires plain image elements. */
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { ImageResponse } from "next/og";

export async function GET() {
  const [statue, logo, font] = await Promise.all([
    readFile(join(process.cwd(), "public/images/lady-justice.jpg")),
    readFile(join(process.cwd(), "public/lawyerbano-logo.png")),
    readFile(join(process.cwd(), "src/fonts/switzer-social-500.ttf")),
  ]);
  return new ImageResponse(<div style={{ width: "100%", height: "100%", display: "flex", background: "#0a0a0a", color: "#f2ede4", position: "relative" }}>
    <img alt="" src={`data:image/jpeg;base64,${statue.toString("base64")}`} style={{ position: "absolute", right: 0, top: 0, height: 720, width: 540, objectFit: "cover" }} />
    <div style={{ display: "flex", flexDirection: "column", justifyContent: "center", padding: 72, width: 850 }}>
      <div style={{ display: "flex", background: "#e8d9b0", padding: "12px 20px", width: 268 }}><img alt="LawyerBano" src={`data:image/png;base64,${logo.toString("base64")}`} width={228} height={55} /></div>
      <div style={{ marginTop: 60, fontFamily: "Switzer", fontSize: 64, letterSpacing: -2, lineHeight: 1.08, display: "flex", flexDirection: "column" }}><span>Law, taught by</span><span style={{ color: "#e8d9b0" }}>those who practise it.</span></div>
      <div style={{ fontSize: 22, marginTop: 36, color: "#c9a961" }}>Practical legal learning for working lawyers</div>
    </div>
  </div>, { width: 1200, height: 630, fonts: [{ name: "Switzer", data: new Uint8Array(font).buffer, weight: 500, style: "normal" }] });
}
