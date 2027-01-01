// SPDX-License-Identifier: GPL-3.0-or-later

export type Theme = "system" | "dark" | "light";

export function theme(): Theme {
  try { const t = localStorage.getItem("theme"); return t === "dark" || t === "light" ? t : "system"; } catch { return "system"; }
}

export function applyTheme(t: Theme) {
  if (t === "system") delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = t;
  try { localStorage.setItem("theme", t); } catch { /* lasts for this visit */ }
}
