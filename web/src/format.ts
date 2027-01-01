// SPDX-License-Identifier: GPL-3.0-or-later

import type { Download, Status } from "./api.ts";

export function bytes(n: number): string {
  if (n < 1024) return `${Math.round(n)} B`;
  const units = ["KiB", "MiB", "GiB", "TiB", "PiB"];
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1023.5 && i < units.length - 1);
  return `${n < 10 ? n.toFixed(1) : Math.round(n)} ${units[i]}`;
}

export function duration(s: number): string {
  if (s < 60) return `${Math.max(1, Math.round(s))} s`;
  if (s < 3600) return `${Math.round(s / 60)} min`;
  const h = Math.floor(s / 3600), m = Math.round((s % 3600) / 60);
  return h < 48 ? `${h} h ${m} min` : `${Math.round(h / 24)} days`;
}

export const time = (at: number) => new Date(at * 1000).toLocaleString([], { dateStyle: "medium", timeStyle: "short" });
export const clock = (at: number) => new Date(at * 1000).toLocaleTimeString();

export const statusText: Record<Status, string> = {
  queued: "Queued", waiting_network: "Waiting for network", waiting_channel: "Waiting for channel", requesting: "Requesting",
  awaiting_offer: "Waiting for bot", bot_queued: "In bot's queue", negotiating: "Negotiating", connecting: "Connecting",
  downloading: "Downloading", finalizing: "Finishing", retrying: "Retrying", paused: "Paused", completed: "Completed",
  failed: "Failed", cancelled: "Cancelled",
};

export type Tone = "active" | "wait" | "good" | "bad" | "quiet";

export function tone(d: Pick<Download, "status" | "needs_attention">): Tone {
  if (d.needs_attention || d.status === "failed") return "bad";
  switch (d.status) {
    case "completed": return "good";
    case "paused": case "cancelled": case "queued": return "quiet";
    case "waiting_network": case "waiting_channel": case "bot_queued": case "retrying": return "wait";
    default: return "active";
  }
}

export const finished = (s: Status) => s === "completed" || s === "failed" || s === "cancelled";

// The queue's order, as the server lists it.
export const inOrder = <T extends Pick<Download, "priority" | "position">>(l: T[]): T[] =>
  l.toSorted((a, b) => b.priority - a.priority || a.position - b.position);

export function title(d: Pick<Download, "name" | "pack">): string { return d.name || `Pack #${d.pack}`; }

export const integrityText: Record<string, string> = {
  size: "Size only", crc32: "CRC32 in the file name", md5: "MD5 from the bot", sha256: "SHA-256",
};

// Channels as typed: "#a, #b key". A key follows its channel after a space.
export function parseChannels(text: string): { name: string; key?: string }[] {
  return text.split(/[,\n]/).map((s) => s.trim()).filter(Boolean).map((s) => {
    const [name = "", key] = s.split(/\s+/, 2);
    return key === undefined ? { name } : { name, key };
  });
}
