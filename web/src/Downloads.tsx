// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useMemo, useState } from "react";
import { call, type Download, type LogEntry, message } from "./api.ts";
import { AddDialog } from "./AddDialog.tsx";
import { bytes, clock, duration, title, tone } from "./format.ts";
import type { Live } from "./live.ts";
import { Confirm, Empty, Icon, IconButton, StatusBadge, useRun } from "./ui.tsx";

type Filter = "all" | "active" | "waiting" | "paused";
const running = (d: Download) => tone(d) === "active";
const match: Record<Filter, (d: Download) => boolean> = {
  all: () => true, active: running, paused: (d) => d.status === "paused", waiting: (d) => !running(d) && d.status !== "paused",
};
const sorts = {
  queue: null,
  name: (a: Download, b: Download) => title(a).localeCompare(title(b), undefined, { numeric: true }),
  progress: (a: Download, b: Download) => b.received / (b.size || 1) - a.received / (a.size || 1),
  size: (a: Download, b: Download) => b.size - a.size,
};
type Sort = keyof typeof sorts;

// Queue order, as the server has it: priority first, then the place.
function useQueue(live: Live, filter: Filter, search: string, sort: Sort) {
  return useMemo(() => {
    const words = search.toLowerCase().split(/\s+/).filter(Boolean);
    const l = live.downloads.filter((d) => match[filter](d) && words.every((w) => `${title(d)} ${d.bot} ${d.network} ${d.category}`.toLowerCase().includes(w)));
    const f = sorts[sort];
    return f ? l.sort(f) : l;
  }, [live.downloads, filter, search, sort]);
}

export function Downloads({ live, go }: { live: Live; go: (page: string) => void }) {
  const [filter, setFilter] = useState<Filter>("all");
  const [search, setSearch] = useState("");
  const [sort, setSort] = useState<Sort>("queue");
  const [adding, setAdding] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [open, setOpen] = useState("");
  const [cancelling, setCancelling] = useState<Download[]>([]);
  const run = useRun();
  const list = useQueue(live, filter, search, sort);
  const chosen = live.downloads.filter((d) => picked.has(d.id));
  const stoppable = chosen.filter((d) => d.status !== "finalizing"); // the server refuses the rest
  const s = live.stats;
  const connected = live.networks.filter((n) => n.state === "connected").length;

  const each = (l: Download[], action: string) => run(async () => {
    const res = await Promise.allSettled(l.map((d) => call("POST", `/downloads/${d.id}/${action}`)));
    const bad = res.filter((r) => r.status === "rejected");
    if (bad[0]) throw new Error(bad.length === 1 ? message(bad[0].reason) : `${bad.length} of ${l.length} didn't work: ${message(bad[0].reason)}`);
  });
  const move = (d: Download, by: -1 | 1) => {
    const same = live.downloads.filter((o) => o.priority === d.priority);
    const other = same[same.findIndex((o) => o.id === d.id) + by];
    if (other) void run(async () => { await call("POST", "/downloads/order", { ids: by < 0 ? [d.id, other.id] : [other.id, d.id] }); live.reload(); });
  };
  const priority = (d: Download, p: number) => run(async () => { await call("PATCH", `/downloads/${d.id}`, { priority: p }); live.reload(); });
  const pick = (id: string, on: boolean) => setPicked((p) => { const n = new Set(p); if (on) n.add(id); else n.delete(id); return n; });
  const count = (f: Filter) => live.downloads.filter(match[f]).length;

  return (
    <>
      <div className="page-head">
        <h1>Downloads</h1>
        <button type="button" className="primary" onClick={() => setAdding(true)}><Icon name="plus" />Add download</button>
      </div>
      <dl className="strip">
        <div className="speed"><dt>Speed</dt><dd>{bytes(s?.speed ?? 0)}/s</dd></div>
        <div><dt>Active</dt><dd>{count("active")}</dd></div>
        <div><dt>In bots' queues</dt><dd>{live.downloads.filter((d) => d.status === "bot_queued").length}</dd></div>
        <div><dt>Networks connected</dt><dd>{connected} of {live.networks.length}</dd></div>
        <div><dt>Received since start</dt><dd>{bytes(s?.received ?? 0)}</dd></div>
        <div><dt>Free space</dt><dd className={s && s.disk_total > 0 && s.disk_free / s.disk_total < 0.03 ? "bad" : ""}>{s ? bytes(s.disk_free) : "–"}</dd></div>
      </dl>
      {live.networks.filter((n) => n.state === "failed").map((n) => (
        <div key={n.id} className="notice" role="alert"><Icon name="warn" /><span><b>{n.name}</b> can't be used: {n.problem}</span><button type="button" onClick={() => go("networks")}>Open networks</button></div>
      ))}
      {live.ready && live.downloads.length === 0 ? (
        <Empty title="Nothing in the queue">
          {live.networks.length === 0
            ? <><p>Add the IRC network your bots are on. Then paste a request such as <code>/msg Bot xdcc send #12</code>.</p><button type="button" className="primary" onClick={() => go("networks")}>Add a network</button></>
            : <p>Paste a request such as <code>/msg Bot xdcc send #12</code> to start. Finished downloads are in the history.</p>}
        </Empty>
      ) : (
        <>
          <div className="tools">
            <div className="tabs" role="group" aria-label="Show">
              {(["all", "active", "waiting", "paused"] as const).map((f) => <button key={f} type="button" aria-pressed={filter === f} onClick={() => setFilter(f)}>{f[0]!.toUpperCase() + f.slice(1)} <span>{count(f)}</span></button>)}
            </div>
            <input type="search" aria-label="Filter by name, bot or category" placeholder="Filter" value={search} onChange={(e) => setSearch(e.target.value)} />
            <select aria-label="Sort by" value={sort} onChange={(e) => setSort(e.target.value as Sort)}>
              <option value="queue">Queue order</option><option value="name">Name</option><option value="progress">Progress</option><option value="size">Size</option>
            </select>
          </div>
          <div className="bulk">
            <label className="check"><input type="checkbox" checked={list.length > 0 && list.every((d) => picked.has(d.id))} onChange={(e) => setPicked(new Set(e.target.checked ? list.map((d) => d.id) : []))} /><span>{chosen.length ? `${chosen.length} selected` : "Select all"}</span></label>
            {chosen.length > 0 && <>
              <button type="button" disabled={!stoppable.some((d) => d.status !== "paused")} onClick={() => each(stoppable.filter((d) => d.status !== "paused"), "pause")}>Pause</button>
              <button type="button" onClick={() => each(chosen.filter((d) => d.status === "paused"), "resume")}>Resume</button>
              <button type="button" disabled={stoppable.length === 0} onClick={() => setCancelling(stoppable)}>Cancel</button>
            </>}
          </div>
          <ul className="rows">
            {list.map((d) => (
              <Row key={d.id} d={d} picked={picked.has(d.id)} pick={pick} open={open === d.id} toggle={() => setOpen(open === d.id ? "" : d.id)}
                act={(a) => each([d], a)} cancel={() => setCancelling([d])} move={move} priority={priority} />
            ))}
          </ul>
          {list.length === 0 && live.ready && <p className="quiet-line">No download matches this filter.</p>}
        </>
      )}
      {adding && <AddDialog live={live} onClose={() => setAdding(false)} go={go} />}
      {cancelling.length > 0 && <Confirm title={cancelling.length === 1 ? "Cancel this download?" : `Cancel ${cancelling.length} downloads?`}
        text="What has arrived so far is deleted. Pause keeps it instead." action={cancelling.length === 1 ? "Cancel download" : "Cancel downloads"} back="Keep"
        onDone={async () => { await each(cancelling, "cancel"); setPicked(new Set()); }} onClose={() => setCancelling([])} />}
    </>
  );
}

function Row({ d, picked, pick, open, toggle, act, cancel, move, priority }: {
  d: Download; picked: boolean; pick: (id: string, on: boolean) => void; open: boolean; toggle: () => void;
  act: (a: string) => void; cancel: () => void; move: (d: Download, by: -1 | 1) => void; priority: (d: Download, p: number) => void;
}) {
  const name = title(d), t = tone(d), part = d.size > 0 ? Math.min(1, d.received / d.size) : 0;
  return (
    <li className={`row ${t}`}>
      <input type="checkbox" aria-label={`Select ${name}`} checked={picked} onChange={(e) => pick(d.id, e.target.checked)} />
      <div className="main">
        <button type="button" className="name" aria-expanded={open} onClick={toggle}><Icon name="chev" /><span>{name}</span></button>
        <div className="meta">
          <span className="mono">{d.bot} #{d.pack}</span><span>{d.network}</span>{d.category && <span>{d.category}</span>}
          {d.priority !== 0 && <span>{d.priority > 0 ? "High priority" : "Low priority"}</span>}
        </div>
        {d.size > 0 && d.received > 0 && <div className="bar" role="progressbar" aria-label={`Progress of ${name}`} aria-valuenow={Math.floor(part * 100)} aria-valuemin={0} aria-valuemax={100}><i style={{ width: `${part * 100}%` }} /></div>}
        {d.reason && <p className="reason">{d.reason}</p>}
      </div>
      <div className="state"><StatusBadge d={d} /><small>{d.status === "downloading" ? `${bytes(d.speed)}/s${d.eta_seconds != null ? `, ${duration(d.eta_seconds)} left` : ""}` : ""}</small></div>
      <div className="amount">{d.size > 0 ? <>{d.received > 0 && <b>{Math.floor(part * 100)}%</b>}<small>{d.received > 0 ? `${bytes(d.received)} of ` : ""}{bytes(d.size)}</small></> : <small>Size unknown</small>}</div>
      <div className="actions">
        {d.status === "paused" ? <IconButton icon="play" label={`Resume ${name}`} onClick={() => act("resume")} /> : <IconButton icon="pause" label={`Pause ${name}`} disabled={d.status === "finalizing"} onClick={() => act("pause")} />}
        <IconButton icon="x" label={`Cancel ${name}`} disabled={d.status === "finalizing"} onClick={cancel} />
      </div>
      {open && <Details d={d}>
        <div className="detail-actions">
          <label>Priority <select value={d.priority} onChange={(e) => priority(d, Number(e.target.value))}><option value={1}>High</option><option value={0}>Normal</option><option value={-1}>Low</option></select></label>
          <button type="button" onClick={() => move(d, -1)}><Icon name="up" />Earlier</button>
          <button type="button" onClick={() => move(d, 1)}><Icon name="dn" />Later</button>
        </div>
      </Details>}
    </li>
  );
}

export function Details({ d, children }: { d: Download; children?: React.ReactNode }) {
  const [log, setLog] = useState<LogEntry[] | null>(null);
  const [error, setError] = useState("");
  const step = `${d.status} ${d.attempts} ${d.reason}`;
  useEffect(() => {
    let old = false;
    call<{ log: LogEntry[] }>("GET", `/downloads/${d.id}`).then((r) => { if (!old) { setLog(r.log); setError(""); } }, (e) => { if (!old) setError(message(e)); });
    return () => { old = true; };
  }, [d.id, step]);
  return (
    <div className="details">
      {children}
      <dl>
        <div><dt>Request</dt><dd className="mono">/msg {d.bot} xdcc send #{d.pack}</dd></div>
        {d.channel && <div><dt>Channel</dt><dd className="mono">{d.channel}</dd></div>}
        <div><dt>Goes to</dt><dd className="mono">{d.full_path || `${d.folder || "the completed folder"}`}</dd></div>
        <div><dt>Attempts</dt><dd>{d.attempts}</dd></div>
      </dl>
      <h3>Log</h3>
      {error ? <p className="error">{error}</p> : <ol className="log">{log?.map((e, i) => <li key={i}><time>{clock(e.at)}</time>{e.text}</li>)}</ol>}
    </div>
  );
}
