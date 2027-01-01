// SPDX-License-Identifier: GPL-3.0-or-later

import "@fontsource-variable/hanken-grotesk";
import "@fontsource-variable/jetbrains-mono";
import { useCallback, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { call, message, session } from "./api.ts";
import { Downloads } from "./Downloads.tsx";
import { bytes } from "./format.ts";
import { History } from "./History.tsx";
import { useLive } from "./live.ts";
import { Networks } from "./Networks.tsx";
import { Settings } from "./Settings.tsx";
import "./style.css";
import { applyTheme, theme } from "./theme.ts";
import { Form, Icon, type IconName, Text, ToastProvider, useRun } from "./ui.tsx";

const pages: [string, string, IconName][] = [["", "Downloads", "down"], ["history", "History", "history"], ["networks", "Networks", "net"], ["settings", "Settings", "gear"]];

function usePage(): [string, (p: string) => void] {
  const now = () => location.pathname.replace(/^\/+|\/+$/g, "");
  const [page, set] = useState(now);
  useEffect(() => { const f = () => set(now()); addEventListener("popstate", f); return () => removeEventListener("popstate", f); }, []);
  return [page, useCallback((p: string) => { history.pushState(null, "", `/${p}`); set(p); scrollTo(0, 0); }, [])];
}

const Logo = () => <img src="/icon.svg" alt="" width="28" height="28" />;

function App({ signedOut }: { signedOut: () => void }) {
  const live = useLive();
  const [page, go] = usePage();
  const run = useRun();
  const label = pages.find(([p]) => p === page)?.[1] ?? "Not found";
  const speed = live.stats?.speed ?? 0;
  useEffect(() => { document.title = speed > 0 ? `${bytes(speed)}/s – Packwright` : `${label} – Packwright`; }, [speed, label]);
  const trouble = live.networks.filter((n) => n.state === "failed" || n.refused_channels.length > 0).length;
  return (
    <div className="app">
      <nav aria-label="Main">
        <div className="brand"><Logo /><span>Packwright</span></div>
        {pages.map(([p, t, i]) => (
          <a key={p} href={`/${p}`} aria-current={page === p ? "page" : undefined} onClick={(e) => { if (e.ctrlKey || e.metaKey || e.shiftKey) return; e.preventDefault(); go(p); }}>
            <Icon name={i} /><span>{t}</span>
            {p === "" && live.downloads.length > 0 && <em>{live.downloads.length}</em>}
            {p === "networks" && trouble > 0 && <em className="bad" aria-label={`${trouble} with a problem`}>{trouble}</em>}
          </a>
        ))}
        <button type="button" className="signout" onClick={() => run(async () => { await call("POST", "/auth/logout"); signedOut(); })}>Sign out</button>
      </nav>
      <main>
        {!live.online && <div className="notice" role="alert"><Icon name="warn" /><span>No connection to the app. Trying again; what you see may be out of date.</span></div>}
        {page === "" && <Downloads live={live} go={go} />}
        {page === "history" && <History live={live} />}
        {page === "networks" && <Networks live={live} />}
        {page === "settings" && <Settings live={live} />}
        {label === "Not found" && <div className="empty"><h1>There is no such page</h1><button type="button" onClick={() => go("")}>Go to downloads</button></div>}
      </main>
    </div>
  );
}

function SignIn({ setup, done }: { setup: boolean; done: () => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  return (
    <div className="signin">
      <div className="card">
        <Logo />
        <h1>{setup ? "Create your account" : "Sign in"}</h1>
        {setup && <p>It protects this app's queue, IRC passwords and API key.</p>}
        <Form submit={setup ? "Create account" : "Sign in"} onSubmit={async () => { await call("POST", setup ? "/auth/setup" : "/auth/login", setup ? { username, password, code } : { username, password }); done(); }}>
          <Text label="User name" value={username} set={setUsername} autoFocus autoComplete="username" />
          <Text label="Password" hint={setup ? "At least 8 characters" : undefined} type="password" value={password} set={setPassword} autoComplete={setup ? "new-password" : "current-password"} />
          {setup && <Text label="Setup code" hint="It's in the app's log: docker compose logs packwright" value={code} set={setCode} autoComplete="off" />}
        </Form>
      </div>
    </div>
  );
}

function Root() {
  const [state, setState] = useState<"" | "setup" | "out" | "in">("");
  const [error, setError] = useState("");
  const check = useCallback(() => {
    setError("");
    call<{ setup_needed: boolean; signed_in: boolean }>("GET", "/auth").then((r) => setState(r.signed_in ? "in" : r.setup_needed ? "setup" : "out"), (e) => setError(message(e)));
  }, []);
  useEffect(() => { session.lost = () => setState("out"); check(); }, [check]);
  if (error) return <div className="signin"><div className="card"><p role="alert">{error}</p><button type="button" onClick={check}>Try again</button></div></div>;
  if (state === "") return null;
  return state === "in" ? <App signedOut={() => setState("out")} /> : <SignIn key={state} setup={state === "setup"} done={check} />;
}

applyTheme(theme());
createRoot(document.getElementById("root")!).render(<ToastProvider><Root /></ToastProvider>);
