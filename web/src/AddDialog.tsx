// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from "react";
import { call, message } from "./api.ts";
import type { Live } from "./live.ts";
import { Check, Dialog, Empty, Field, Form, Select, Text, useToast } from "./ui.tsx";

const read = (k: string) => { try { return localStorage.getItem(k) ?? ""; } catch { return ""; } };
const write = (k: string, v: string) => { try { localStorage.setItem(k, v); } catch { /* only a convenience */ } };

export function AddDialog({ live, onClose, go }: { live: Live; onClose: () => void; go: (page: string) => void }) {
  const last = read("network");
  const [text, setText] = useState("");
  const [network, setNetwork] = useState(live.networks.some((n) => n.id === last) ? last : (live.networks[0]?.id ?? ""));
  const [channel, setChannel] = useState("");
  const [category, setCategory] = useState(() => live.categories.some((c) => c.name === read("category")) ? read("category") : "");
  const [priority, setPriority] = useState("0");
  const [paused, setPaused] = useState(false);
  const toast = useToast();

  if (live.networks.length === 0) {
    return <Dialog title="Add download" onClose={onClose}><Empty title="Add a network first"><p>A request goes to a bot on an IRC network.</p><button type="button" className="primary" onClick={() => go("networks")}>Open networks</button></Empty></Dialog>;
  }
  const submit = async () => {
    const { requests } = await call<{ requests: { bot: string; pack: number }[] }>("POST", "/downloads/parse", { text });
    let added = 0, had = 0;
    for (const r of requests) {
      try {
        const res = await call<{ existed: boolean }>("POST", "/downloads", { ...r, network_id: network, channel: channel.trim(), category, priority: Number(priority), paused });
        if (res.existed) had++; else added++;
      } catch (e) {
        throw new Error(added ? `Added ${added} of ${requests.length}, then stopped: ${message(e)}` : message(e));
      }
    }
    write("network", network); write("category", category);
    toast(`${added === 1 ? "1 download" : `${added} downloads`} added${had ? `, ${had} already in the queue` : ""}`);
    onClose();
  };
  return (
    <Dialog title="Add download" onClose={onClose}>
      <Form submit="Add" onSubmit={submit} onCancel={onClose} disabled={!text.trim()}>
        <Field label="Request" hint="One per line. Batches such as “xdcc batch 1-12” work too.">
          {(id, h) => <textarea id={id} aria-describedby={h} className="mono" rows={4} autoFocus spellCheck={false} placeholder="/msg Bot xdcc send #12" value={text} onChange={(e) => setText(e.target.value)} />}
        </Field>
        <div className="two">
          <Select label="Network" value={network} set={setNetwork} options={live.networks.map((n) => [n.id, n.enabled ? n.name : `${n.name} (turned off)`])} />
          <Text label="Channel" mono placeholder="Only if the bot needs it" value={channel} set={setChannel} />
          <Select label="Category" value={category} set={setCategory} options={[["", "None"], ...live.categories.map((c): [string, string] => [c.name, c.name])]} />
          <Select label="Priority" value={priority} set={setPriority} options={[["1", "High"], ["0", "Normal"], ["-1", "Low"]]} />
        </div>
        <Check label="Add paused" value={paused} set={setPaused} />
      </Form>
    </Dialog>
  );
}
