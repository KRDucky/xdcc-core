// SPDX-License-Identifier: GPL-3.0-or-later

import { createContext, type FormEvent, type ReactNode, useContext, useEffect, useId, useRef, useState } from "react";
import { type Download, message } from "./api.ts";
import { statusText, tone } from "./format.ts";

const icons = {
  down: "M12 4v12m-5-5 5 5 5-5M5 20h14", history: "M12 7v5l3 2M4.5 9A8 8 0 1 1 4 13M4 5v4h4", net: "M9 4 7 20M17 4l-2 16M4 9h16M3.5 15h16",
  gear: "M4 7h9m4 0h3M4 17h3m4 0h9M15 5v4M9 15v4", plus: "M12 5v14M5 12h14", pause: "M9 5v14M15 5v14", play: "M8 5v14l11-7z",
  x: "M6 6l12 12M18 6 6 18", up: "M12 19V5m-6 6 6-6 6 6", dn: "M12 5v14m-6-6 6 6 6-6", chev: "m9 6 6 6-6 6", trash: "M5 7h14M10 7V4h4v3M7 7l1 13h8l1-13",
  warn: "M12 9v5m0 3v.01M12 3 2.5 20h19z", search: "M10.5 4a6.5 6.5 0 1 1 0 13 6.5 6.5 0 0 1 0-13m5 11.500L20 20", retry: "M20 12a8 8 0 1 1-2.500-5.800M20 4v4h-4",
};
export type IconName = keyof typeof icons;
export const Icon = ({ name }: { name: IconName }) => (
  <svg className="icon" viewBox="0 0 24 24" aria-hidden="true"><path d={icons[name]} /></svg>
);

export function IconButton({ icon, label, onClick, disabled }: { icon: IconName; label: string; onClick: () => void; disabled?: boolean }) {
  return <button type="button" className="icon-button" aria-label={label} title={label} onClick={onClick} disabled={disabled}><Icon name={icon} /></button>;
}

export const StatusBadge = ({ d }: { d: Download }) => (
  <span className={`badge ${tone(d)}`}>
    {statusText[d.status]}{d.status === "bot_queued" && d.bot_queue_position > 0 ? `, ${d.bot_queue_position}` : ""}
  </span>
);

// --- messages

const Toasts = createContext<(text: string, bad?: boolean) => void>(() => {});
export const useToast = () => useContext(Toasts);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [list, setList] = useState<{ id: number; text: string; bad: boolean }[]>([]);
  const next = useRef(0);
  const show = useRef((text: string, bad = false) => {
    const id = next.current++;
    setList((l) => [...l.slice(-3), { id, text, bad }]);
    setTimeout(() => setList((l) => l.filter((t) => t.id !== id)), bad ? 8000 : 4000);
  });
  return (
    <Toasts value={show.current}>
      {children}
      <div className="toasts" role="status">{list.map((t) => <div key={t.id} className={t.bad ? "toast bad" : "toast"}>{t.text}</div>)}</div>
    </Toasts>
  );
}

// useRun runs an action and shows its error.
export function useRun() {
  const toast = useToast();
  return async (f: () => Promise<unknown>, done?: string) => {
    try { await f(); if (done) toast(done); return true; } catch (e) { toast(message(e), true); return false; }
  };
}

// --- dialogs and forms

export function Dialog({ title, onClose, children, wide }: { title: string; onClose: () => void; children: ReactNode; wide?: boolean }) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  useEffect(() => { const d = ref.current; d?.showModal(); return () => d?.close(); }, []);
  return (
    <dialog ref={ref} className={wide ? "wide" : ""} aria-labelledby={id} onCancel={(e) => { e.preventDefault(); onClose(); }}>
      <header><h2 id={id}>{title}</h2><IconButton icon="x" label="Close" onClick={onClose} /></header>
      {children}
    </dialog>
  );
}

export function Confirm({ title, text, action, back, onDone, onClose }: { title: string; text: ReactNode; action: string; back?: string; onDone: () => Promise<unknown>; onClose: () => void }) {
  return (
    <Dialog title={title} onClose={onClose}>
      <Form submit={action} danger onSubmit={async () => { await onDone(); onClose(); }} onCancel={onClose} back={back}><p>{text}</p></Form>
    </Dialog>
  );
}

// Form shows its own error and blocks a second submit while one runs.
export function Form({ children, submit, onSubmit, onCancel, back = "Cancel", danger, disabled }: {
  children: ReactNode; submit: string; onSubmit: () => Promise<unknown>; onCancel?: () => void; back?: string | undefined; danger?: boolean; disabled?: boolean;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const alive = useRef(true);
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const go = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true); setError("");
    try { await onSubmit(); } catch (x) { if (alive.current) setError(message(x)); }
    if (alive.current) setBusy(false);
  };
  return (
    <form onSubmit={go} noValidate>
      {children}
      {error && <p className="error" role="alert">{error}</p>}
      <footer>
        {onCancel && <button type="button" onClick={onCancel}>{back}</button>}
        <button type="submit" className={danger ? "danger" : "primary"} disabled={busy || disabled}>{submit}</button>
      </footer>
    </form>
  );
}

export function Field({ label, hint, children }: { label: string; hint?: ReactNode; children: (id: string, hintId: string | undefined) => ReactNode }) {
  const id = useId(), hid = `${id}h`;
  return <div className="field"><label htmlFor={id}>{label}</label>{children(id, hint ? hid : undefined)}{hint && <small id={hid}>{hint}</small>}</div>;
}

export function Text({ label, hint, value, set, ...rest }: {
  label: string; hint?: ReactNode; value: string; set: (v: string) => void; type?: string; placeholder?: string; autoFocus?: boolean; autoComplete?: string; mono?: boolean;
}) {
  const { mono, ...input } = rest;
  return <Field label={label} hint={hint}>{(id, h) => <input id={id} aria-describedby={h} className={mono ? "mono" : ""} value={value} onChange={(e) => set(e.target.value)} {...input} />}</Field>;
}

export function Num({ label, hint, value, set, min, max, unit }: { label: string; hint?: ReactNode; value: number; set: (v: number) => void; min: number; max: number; unit?: string }) {
  return (
    <Field label={label} hint={hint}>{(id, h) => (
      <span className="with-unit"><input id={id} aria-describedby={h} type="number" min={min} max={max} value={Number.isNaN(value) ? "" : value} onChange={(e) => set(e.target.valueAsNumber)} />{unit}</span>
    )}</Field>
  );
}

export function Select({ label, hint, value, set, options }: { label: string; hint?: ReactNode; value: string; set: (v: string) => void; options: [string, string][] }) {
  return <Field label={label} hint={hint}>{(id, h) => <select id={id} aria-describedby={h} value={value} onChange={(e) => set(e.target.value)}>{options.map(([v, t]) => <option key={v} value={v}>{t}</option>)}</select>}</Field>;
}

export function Check({ label, hint, value, set }: { label: string; hint?: ReactNode; value: boolean; set: (v: boolean) => void }) {
  return <label className="check"><input type="checkbox" checked={value} onChange={(e) => set(e.target.checked)} /><span>{label}{hint && <small>{hint}</small>}</span></label>;
}

export const Empty = ({ title, children }: { title: string; children?: ReactNode }) => <div className="empty"><h2>{title}</h2>{children}</div>;
