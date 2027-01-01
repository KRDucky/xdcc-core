// SPDX-License-Identifier: GPL-3.0-or-later

import { useEffect, useState } from "react";
import { call, message, type Settings as S, type System } from "./api.ts";
import type { Live } from "./live.ts";
import { applyTheme, theme, type Theme } from "./theme.ts";
import { Check, Confirm, Form, Num, Select, Text, useRun, useToast } from "./ui.tsx";

export function Settings({ live }: { live: Live }) {
  const [s, setS] = useState<S | null>(null);
  const [sys, setSys] = useState<System | null>(null);
  const [error, setError] = useState("");
  const toast = useToast();
  useEffect(() => {
    Promise.all([call<S>("GET", "/settings"), call<System>("GET", "/system")]).then(([a, b]) => { setS(a); setSys(b); }, (e) => setError(message(e)));
  }, []);
  if (error) return <p className="error" role="alert">{error}</p>;
  if (!s || !sys) return null;
  const on = <K extends keyof S>(k: K) => (v: S[K]) => setS({ ...s, [k]: v });
  return (
    <div className="settings">
      <div className="page-head"><h1>Settings</h1></div>
      <section>
        <h2>Downloads</h2>
        <Form submit="Save" onSubmit={async () => { setS(await call<S>("PUT", "/settings", Object.fromEntries(Object.entries(s).map(([k, v]) => [k, typeof v === "number" ? Math.round(v) || 0 : v])))); toast("Settings saved"); }}>
          <div className="two">
            <Num label="Downloads at once" hint="Waiting in a bot's queue doesn't count. Each bot sends one file at a time." value={s.max_active} set={on("max_active")} min={1} max={50} />
            <Num label="Of those, from one network" hint="0 is no separate limit" value={s.max_per_network} set={on("max_per_network")} min={0} max={50} />
            <Num label="Speed limit" hint="For all downloads together. 0 is no limit" unit="MiB/s" value={Math.round(s.speed_limit / 1048576 * 100) / 100} set={(v) => on("speed_limit")(v * 1048576)} min={0} max={100000} />
            <Num label="Automatic retries" hint="For each download" value={s.max_attempts} set={on("max_attempts")} min={0} max={50} />
            <Num label="Wait in a bot's queue for up to" unit="hours" value={s.queue_wait_hours} set={on("queue_wait_hours")} min={1} max={720} />
            <Num label="Leave a network after" hint="Once no download needs it" unit="idle minutes" value={s.idle_minutes} set={on("idle_minutes")} min={1} max={1440} />
          </div>
          <h3>Connections to bots</h3>
          <Check label="Accept bots on private addresses" hint="Only for a bot on your own network" value={s.allow_private} set={on("allow_private")} />
          <Check label="Accept passive DCC" hint="The bot connects to you, so the ports below must be reachable from the internet. Most bots don't need this." value={s.passive_enabled} set={on("passive_enabled")} />
          {s.passive_enabled && <div className="three">
            <Text label="Your public IP address" mono value={s.passive_address} set={on("passive_address")} />
            <Num label="First port" value={s.passive_first_port} set={on("passive_first_port")} min={1024} max={65535} />
            <Num label="Last port" value={s.passive_last_port} set={on("passive_last_port")} min={1024} max={65535} />
          </div>}
        </Form>
      </section>
      <Categories live={live} dir={sys.complete_dir} />
      <ApiKey />
      <Password />
      <section>
        <h2>Appearance</h2>
        <ThemePicker />
      </section>
      <section>
        <h2>About</h2>
        <p>Packwright {sys.version}. Finished downloads go to <code>{sys.complete_dir}</code>. The API is described in <a href="/api/v1/openapi.yaml">openapi.yaml</a>.</p>
        <div><button type="button" onClick={() => call("POST", "/auth/logout").then(() => location.reload(), (e) => toast(message(e), true))}>Sign out</button></div>
      </section>
    </div>
  );
}

function ThemePicker() {
  const [v, set] = useState<Theme>(theme());
  return <Select label="Theme" value={v} set={(x) => { set(x as Theme); applyTheme(x as Theme); }} options={[["system", "Same as the system"], ["dark", "Dark"], ["light", "Light"]]} />;
}

function Categories({ live, dir }: { live: Live; dir: string }) {
  const [name, setName] = useState("");
  const [folder, setFolder] = useState("");
  const run = useRun();
  return (
    <section>
      <h2>Categories</h2>
      <p>Each category has a folder below <code>{dir}</code>.</p>
      {live.categories.length > 0 && <ul className="plain">{live.categories.map((c) => (
        <li key={c.name}><b>{c.name}</b><code>{c.folder || "/"}</code><button type="button" aria-label={`Remove ${c.name}`} onClick={() => run(async () => { await call("DELETE", `/categories/${encodeURIComponent(c.name)}`); live.reload(); })}>Remove</button></li>
      ))}</ul>}
      <Form submit="Add category" disabled={!name.trim()} onSubmit={async () => { await call("PUT", `/categories/${encodeURIComponent(name.trim())}`, { folder }); setName(""); setFolder(""); live.reload(); }}>
        <div className="two"><Text label="Name" value={name} set={setName} /><Text label="Folder" mono value={folder} set={setFolder} placeholder={name.trim() || "Same as the name"} /></div>
      </Form>
    </section>
  );
}

function ApiKey() {
  const [key, setKey] = useState("");
  const [asking, setAsking] = useState(false);
  const run = useRun();
  const toast = useToast();
  const copy = () => navigator.clipboard?.writeText(key).then(() => toast("Copied"), () => toast("The browser didn't allow copying; select the key instead", true));
  return (
    <section>
      <h2>API key</h2>
      <p>For Curator and other programs, in the <code>X-Api-Key</code> header. Whoever has it can manage downloads and networks.</p>
      <div className="key">
        {key ? <><code>{key}</code>{window.isSecureContext && <button type="button" onClick={copy}>Copy</button>}</> : <button type="button" onClick={() => run(async () => setKey((await call<{ api_key: string }>("GET", "/auth/key")).api_key))}>Show key</button>}
        <button type="button" onClick={() => setAsking(true)}>Replace key</button>
      </div>
      {asking && <Confirm title="Replace the API key?" text="Programs that use the current key stop working until you give them the new one." action="Replace key" onClose={() => setAsking(false)} onDone={async () => setKey((await call<{ api_key: string }>("POST", "/auth/key")).api_key)} />}
    </section>
  );
}

function Password() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const toast = useToast();
  return (
    <section>
      <h2>Password</h2>
      <Form submit="Change password" disabled={!current || !next} onSubmit={async () => { await call("POST", "/auth/password", { current, new: next }); setCurrent(""); setNext(""); toast("Password changed. Other browsers are signed out"); }}>
        <div className="two">
          <Text label="Current password" type="password" autoComplete="current-password" value={current} set={setCurrent} />
          <Text label="New password" hint="At least 8 characters" type="password" autoComplete="new-password" value={next} set={setNext} />
        </div>
      </Form>
    </section>
  );
}
