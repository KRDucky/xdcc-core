// SPDX-License-Identifier: GPL-3.0-or-later

export type Status =
  | "queued" | "waiting_network" | "waiting_channel" | "requesting" | "awaiting_offer" | "bot_queued" | "negotiating"
  | "connecting" | "downloading" | "finalizing" | "retrying" | "paused" | "completed" | "failed" | "cancelled";

export interface Download {
  id: string; priority: number; position: number; network_id: string; network: string; channel: string; bot: string; pack: number;
  name: string; category: string; folder: string; status: Status; needs_attention: boolean; reason: string; error: string;
  size: number; received: number; bot_queue_position: number; attempts: number; integrity: string; path: string; full_path: string;
  speed: number; eta_seconds: number | null; created_at: number; started_at: number; finished_at: number;
}
export interface LogEntry { at: number; text: string }
export interface Channel { name: string; has_key: boolean }
export interface Network {
  id: string; name: string; host: string; port: number; tls: boolean; nick: string; alt_nicks: string[]; real_name: string;
  channels: Channel[]; sasl_user: string; has_sasl_password: boolean; has_server_password: boolean; enabled: boolean; always_on: boolean;
  state: "off" | "idle" | "connecting" | "connected" | "disconnecting" | "failed";
  current_nick: string; problem: string; refused_channels: string[]; log: LogEntry[];
}
export interface Category { name: string; folder: string }
export interface Stats { speed: number; received: number; disk_free: number; disk_total: number }
export interface System { version: string; complete_dir: string; stats: Stats; totals: { completed: number; completed_bytes: number; failed: number } }
export interface Settings {
  max_active: number; max_per_network: number; speed_limit: number; max_attempts: number; idle_minutes: number; queue_wait_hours: number;
  allow_private: boolean; passive_enabled: boolean; passive_address: string; passive_first_port: number; passive_last_port: number;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) { super(message); this.status = status; }
}

// Called when the server no longer knows this browser.
export const session = { lost: () => {} };

export async function call<T = void>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch("/api/v1" + path, {
      method,
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
  } catch {
    throw new ApiError(0, "The app can't be reached");
  }
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith("/auth")) session.lost();
    throw new ApiError(res.status, data?.error?.message ?? `The app answered ${res.status}`);
  }
  return data as T;
}

export const message = (e: unknown) => (e instanceof Error ? e.message : String(e));
