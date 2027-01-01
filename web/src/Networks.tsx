// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from "react";
import { call, type Network } from "./api.ts";
import { clock, parseChannels, type Tone } from "./format.ts";
import type { Live } from "./live.ts";
import { Check, Confirm, Dialog, Empty, Field, Form, Icon, Num, Text, useRun } from "./ui.tsx";

const states: Record<Network["state"], [string, Tone]> = {
  off: ["Turned off", "quiet"], idle: ["Connects when needed", "quiet"], connecting: ["Connecting", "wait"],
  connected: ["Connected", "good"], disconnecting: ["Disconnecting", "wait"], failed: ["Can't connect", "bad"],
};

export function Networks({ live }: { live: Live }) {
  const [editing, setEditing] = useState<Network | "new" | null>(null);
  const [removing, setRemoving] = useState<Network | null>(null);
  const run = useRun();
  return (
    <>
      <div className="page-head"><h1>Networks</h1><button type="button" className="primary" onClick={() => setEditing("new")}><Icon name="plus" />Add network</button></div>
      {live.ready && live.networks.length === 0 && <Empty title="No networks yet"><p>Add the IRC network that your bots are on, and the channels they ask you to be in.</p></Empty>}
      <ul className="cards">
        {live.networks.map((n) => {
          const [text, t] = states[n.state];
          const on = n.state === "connected" || n.state === "connecting";
          return (
            <li key={n.id} className="card">
              <header><h2>{n.name}</h2><span className={`badge ${t}`}>{text}</span></header>
              <p className="mono">{n.host}:{n.port}{n.tls ? "" : ", no encryption"}</p>
              <p>Nick <b className="mono">{n.current_nick || n.nick}</b>{n.current_nick && n.current_nick !== n.nick ? ` (${n.nick} is taken)` : ""}{n.sasl_user ? `, signs in as ${n.sasl_user}` : ""}</p>
              <p className="chips">{n.channels.map((c) => <span key={c.name} className={n.refused_channels.includes(c.name) ? "chip bad" : "chip"}>{c.name}{n.refused_channels.includes(c.name) ? ": refused" : ""}</span>)}</p>
              {n.problem && <p className="reason">{n.problem}</p>}
              {n.log.length > 0 && <details><summary>Connection log</summary><ol className="log">{n.log.map((e, i) => <li key={i}><time>{clock(e.at)}</time>{e.text}</li>)}</ol></details>}
              <footer>
                {n.enabled && (on ? <button type="button" onClick={() => run(() => call("POST", `/networks/${n.id}/disconnect`))}>Disconnect</button>
                  : <button type="button" disabled={n.state === "disconnecting"} onClick={() => run(() => call("POST", `/networks/${n.id}/connect`))}>{n.state === "failed" ? "Try again" : "Connect now"}</button>)}
                <button type="button" onClick={() => setEditing(n)}>Edit</button>
                <button type="button" onClick={() => setRemoving(n)}>Remove</button>
              </footer>
            </li>
          );
        })}
      </ul>
      {editing && <Edit n={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
      {removing && <Confirm title={`Remove ${removing.name}?`} text="Its settings and passwords are deleted. The history stays." action="Remove network" onDone={() => call("DELETE", `/networks/${removing.id}`)} onClose={() => setRemoving(null)} />}
    </>
  );
}

function Edit({ n, onClose }: { n: Network | null; onClose: () => void }) {
  const [name, setName] = useState(n?.name ?? "");
  const [host, setHost] = useState(n?.host ?? "");
  const [port, setPort] = useState(n?.port ?? 6697);
  const [tls, setTls] = useState(n?.tls ?? true);
  const [nick, setNick] = useState(n?.nick ?? "");
  const [alt, setAlt] = useState(n?.alt_nicks.join(", ") ?? "");
  const [channels, setChannels] = useState(n?.channels.map((c) => c.name).join(", ") ?? "");
  const [user, setUser] = useState(n?.sasl_user ?? "");
  const [pass, setPass] = useState("");
  const [server, setServer] = useState("");
  const [clearServer, setClearServer] = useState(false);
  const [enabled, setEnabled] = useState(n?.enabled ?? true);
  const [always, setAlways] = useState(n?.always_on ?? false);
  const keyed = n?.channels.some((c) => c.has_key);
  const save = () => call(n ? "PUT" : "POST", n ? `/networks/${n.id}` : "/networks", {
    name, host, port: port || 0, tls, nick: nick.trim(), alt_nicks: alt.split(",").map((s) => s.trim()).filter(Boolean), real_name: n?.real_name ?? "",
    channels: parseChannels(channels), sasl_user: user.trim(), enabled, always_on: always,
    ...(pass ? { sasl_password: pass } : {}), ...(server ? { server_password: server } : clearServer ? { server_password: "" } : {}),
  }).then(onClose);
  return (
    <Dialog title={n ? `Edit ${n.name}` : "Add network"} onClose={onClose} wide>
      <Form submit="Save" onSubmit={save} onCancel={onClose}>
        <div className="two">
          <Text label="Name" value={name} set={setName} autoFocus={!n} placeholder="Example" />
          <Text label="Nick" value={nick} set={setNick} mono />
          <Text label="Server" value={host} set={setHost} mono placeholder="irc.example.net" />
          <Num label="Port" value={port} set={setPort} min={1} max={65535} />
        </div>
        <Check label="Use TLS" hint="Most networks take it on port 6697" value={tls} set={setTls} />
        <Field label="Channels" hint={<>Separate them with commas. A channel's key follows it after a space.{keyed ? " Saved keys aren't shown, and stay unless you enter others." : ""}</>}>
          {(id, h) => <textarea id={id} aria-describedby={h} className="mono" rows={2} spellCheck={false} placeholder="#packs, #private key" value={channels} onChange={(e) => setChannels(e.target.value)} />}
        </Field>
        <details open={!!(n?.sasl_user || n?.has_server_password)}>
          <summary>Sign-in and other nicks</summary>
          <div className="two">
            <Text label="Account (SASL)" hint="For networks where your nick is registered" value={user} set={setUser} autoComplete="off" />
            <Text label="Account password" type="password" autoComplete="new-password" value={pass} set={setPass} placeholder={n?.has_sasl_password ? "Saved" : ""} />
            <Text label="Other nicks" hint="Used in order when yours is taken" value={alt} set={setAlt} mono />
            <Text label="Server password" type="password" autoComplete="new-password" value={server} set={setServer} placeholder={n?.has_server_password ? "Saved" : ""} />
          </div>
          {n?.has_server_password && <Check label="Forget the saved server password" value={clearServer} set={setClearServer} />}
        </details>
        <Check label="Use this network" value={enabled} set={setEnabled} />
        <Check label="Stay connected" hint="Otherwise it connects when a download needs it, and leaves when idle" value={always} set={setAlways} />
      </Form>
    </Dialog>
  );
}
