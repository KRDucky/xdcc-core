// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useState } from "react";
import { call, type Download, message } from "./api.ts";
import { Details } from "./Downloads.tsx";
import { bytes, duration, integrityText, time, title } from "./format.ts";
import type { Live } from "./live.ts";
import { Check, Dialog, Empty, Form, Icon, IconButton, StatusBadge, useRun } from "./ui.tsx";

const page = 100;

export function History({ live }: { live: Live }) {
  const [status, setStatus] = useState("finished");
  const [search, setSearch] = useState("");
  const [limit, setLimit] = useState(page);
  const [data, setData] = useState<{ downloads: Download[]; more: boolean } | null>(null);
  const [error, setError] = useState("");
  const [open, setOpen] = useState("");
  const [removing, setRemoving] = useState<Download | null>(null);
  const run = useRun();

  useEffect(() => {
    let old = false;
    const t = setTimeout(() => {
      const q = new URLSearchParams({ status, search, limit: String(limit) });
      call<{ downloads: Download[]; more: boolean }>("GET", `/downloads?${q}`).then((r) => { if (!old) { setData(r); setError(""); } }, (e) => { if (!old) setError(message(e)); });
    }, 150);
    return () => { old = true; clearTimeout(t); };
  }, [status, search, limit, live.finishedCount]);

  return (
    <>
      <div className="page-head"><h1>History</h1></div>
      <div className="tools">
        <div className="tabs" role="group" aria-label="Show">
          {[["finished", "All"], ["completed", "Completed"], ["failed", "Failed"], ["cancelled", "Cancelled"]].map(([v, t]) => <button key={v} type="button" aria-pressed={status === v} onClick={() => { setStatus(v!); setLimit(page); }}>{t}</button>)}
        </div>
        <input type="search" aria-label="Search by name or bot" placeholder="Search by name or bot" value={search} onChange={(e) => { setSearch(e.target.value); setLimit(page); }} />
      </div>
      {error && <p className="error" role="alert">{error}</p>}
      {data && data.downloads.length === 0 && (search || status !== "finished" ? <p className="quiet-line">Nothing matches.</p> : <Empty title="No finished downloads yet" />)}
      <ul className="rows">
        {data?.downloads.map((d) => (
          <li key={d.id} className={`row past ${d.status === "failed" ? "bad" : ""}`}>
            <div className="main">
              <button type="button" className="name" aria-expanded={open === d.id} onClick={() => setOpen(open === d.id ? "" : d.id)}><Icon name="chev" /><span>{title(d)}</span></button>
              <div className="meta"><span className="mono">{d.bot} #{d.pack}</span><span>{d.network}</span>{d.category && <span>{d.category}</span>}</div>
              {d.reason && <p className="reason">{d.reason}</p>}
            </div>
            <div className="state"><StatusBadge d={d} /><small>{time(d.finished_at)}</small></div>
            <div className="amount">{d.size > 0 && <small>{bytes(d.size)}</small>}{d.status === "completed" && d.started_at > 0 && <small>{duration(d.finished_at - d.started_at)}</small>}</div>
            <div className="actions">
              {d.status !== "completed" && <IconButton icon="retry" label={`Retry ${title(d)}`} onClick={() => run(() => call("POST", `/downloads/${d.id}/resume`), "Back in the queue")} />}
              <IconButton icon="trash" label={`Remove ${title(d)}`} onClick={() => setRemoving(d)} />
            </div>
            {open === d.id && <Details d={d}>{d.status === "completed" && <p>Checked: {integrityText[d.integrity] ?? d.integrity}</p>}</Details>}
          </li>
        ))}
      </ul>
      {data?.more && limit < 500 && <button type="button" onClick={() => setLimit(Math.min(500, limit + page))}>Show more</button>}
      {removing && <Remove d={removing} onClose={() => setRemoving(null)} />}
    </>
  );
}

function Remove({ d, onClose }: { d: Download; onClose: () => void }) {
  const [files, setFiles] = useState(false);
  return (
    <Dialog title="Remove from history?" onClose={onClose}>
      <Form submit={files ? "Remove and delete file" : "Remove"} danger={files} onCancel={onClose} onSubmit={async () => { await call("DELETE", `/downloads/${d.id}?delete_files=${files}`); onClose(); }}>
        <p className="wrap">{title(d)}</p>
        {d.status === "completed" ? <Check label="Also delete the file" hint={d.full_path} value={files} set={setFiles} /> : <p>Any part of the file that arrived is deleted.</p>}
      </Form>
    </Dialog>
  );
}
