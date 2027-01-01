// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useRef, useState } from "react";
import { call, type Category, type Download, message, type Network, type Stats } from "./api.ts";
import { finished, inOrder } from "./format.ts";

export interface Live {
  ready: boolean;
  online: boolean;
  downloads: Download[]; // unfinished, in queue order
  networks: Network[];
  categories: Category[];
  stats: Stats | null;
  finishedCount: number; // changes when a download finishes or a finished one goes
  reload: () => void;
}

// useLive reads the state when the event stream opens, and again after each
// interruption; in between it applies the events.
export function useLive(): Live {
  const [ready, setReady] = useState(false);
  const [online, setOnline] = useState(true);
  const [list, setList] = useState<Download[]>([]);
  const [networks, setNetworks] = useState<Network[]>([]);
  const [categories, setCategories] = useState<Category[]>([]);
  const [stats, setStats] = useState<Stats | null>(null);
  const [finishedCount, setFinished] = useState(0);
  const load = useRef<() => void>(() => {});

  useEffect(() => {
    let stop = false;
    // Events that arrive while the list loads are applied on top of it.
    let pending: ((l: Download[]) => Download[])[] | null = null;
    const apply = (f: (l: Download[]) => Download[]) => { pending?.push(f); setList(f); };
    const loadNetworks = () => call<{ networks: Network[] }>("GET", "/networks").then((r) => { if (!stop) setNetworks(r.networks); });
    load.current = async () => {
      const mine: typeof pending = (pending = []);
      try {
        const all: Download[] = [];
        for (let more = true; more; ) {
          const page = await call<{ downloads: Download[]; more: boolean }>("GET", `/downloads?status=unfinished&limit=500&offset=${all.length}`);
          all.push(...page.downloads);
          more = page.more && page.downloads.length > 0;
        }
        const cats = await call<{ categories: Category[] }>("GET", "/categories");
        await loadNetworks();
        if (stop || pending !== mine) return;
        setList(mine.reduce((l, f) => f(l), all));
        pending = null;
        setCategories(cats.categories);
        setFinished((n) => n + 1);
        setReady(true);
        setOnline(true);
      } catch (e) {
        console.warn(message(e)); // the stream's own retry loads again
      }
    };
    const es = new EventSource("/api/v1/events");
    es.addEventListener("hello", () => load.current());
    es.addEventListener("download", (ev) => {
      const d = JSON.parse((ev as MessageEvent).data) as Download;
      if (finished(d.status)) setFinished((n) => n + 1);
      apply((l) => {
        const i = l.findIndex((o) => o.id === d.id);
        if (finished(d.status)) return i < 0 ? l : l.filter((o) => o.id !== d.id);
        return inOrder(i < 0 ? [...l, d] : l.with(i, d));
      });
    });
    es.addEventListener("removed", (ev) => {
      const id = JSON.parse((ev as MessageEvent).data) as string;
      setFinished((n) => n + 1);
      apply((l) => l.filter((o) => o.id !== id));
    });
    let timer = 0;
    es.addEventListener("networks", () => { clearTimeout(timer); timer = window.setTimeout(() => void loadNetworks().catch(() => {}), 100); });
    es.addEventListener("stats", (ev) => setStats(JSON.parse((ev as MessageEvent).data)));
    let reopen = 0;
    es.onerror = () => {
      setOnline(false);
      // A refusal ends the stream for good; find out why, and say so.
      if (es.readyState === EventSource.CLOSED && !reopen) reopen = window.setTimeout(() => void call("GET", "/system").then(() => location.reload()).catch(() => {}), 2000);
    };
    return () => { stop = true; clearTimeout(timer); clearTimeout(reopen); es.close(); };
  }, []);

  return { ready, online, downloads: list, networks, categories, stats, finishedCount, reload: () => load.current() };
}
