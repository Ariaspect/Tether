const GENERIC_FAMILIES: ReadonlySet<string> = new Set([
  "serif",
  "sans-serif",
  "monospace",
  "cursive",
  "fantasy",
  "math",
  "emoji",
  "fangsong",
  "system-ui",
  "ui-serif",
  "ui-sans-serif",
  "ui-monospace",
  "ui-rounded",
]);

/** Keep user families ahead of the built-in stack and generic keywords unquoted. */
export function monoFontStack(setting: string, fallback = "var(--font-mono-stack)"): string {
  const families = setting
    .split(",")
    .map((f) => f.trim().replace(/^(["'])(.*)\1$/, "$2").trim())
    .filter(Boolean)
    .map((f) => (GENERIC_FAMILIES.has(f.toLowerCase()) ? f : `"${f.replace(/["\\]/g, "\\$&")}"`));
  return [...families, fallback].join(", ");
}

/** Monaco and xterm need a concrete family list, including before React
 * has applied the latest code font setting to the root CSS variable. */
export function resolvedMonoFont(setting: string): string {
  const stack = getComputedStyle(document.documentElement).getPropertyValue("--font-mono-stack").trim();
  return monoFontStack(setting, stack || "ui-monospace, Menlo, Consolas, monospace");
}
