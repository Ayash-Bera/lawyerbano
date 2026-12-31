import metrics from "./certificate-font-metrics.json";

export function certificateRecipientScale(name: string): number {
  const advances: Record<string, number> = metrics.advances;
  const advance = [...name].reduce((sum, character) => sum + (advances[String(character.codePointAt(0))] ?? metrics.fallback_advance), 0);
  // Keep this calculation aligned with the script-free download renderer.
  const width = advance / metrics.units_per_em * 7.304995 * 1.02;
  return width > 83.4 ? Math.floor(83.4 / width * 1e6) / 1e6 : 1;
}
