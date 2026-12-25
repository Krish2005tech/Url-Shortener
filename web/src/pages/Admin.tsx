import { useCallback, useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from "react";
import { api, ApiError, errorMessage, type Session } from "../api";
import { Field } from "../components/Field";
import { LinksPanel } from "./LinksPanel";
import { SettingsPanel } from "./SettingsPanel";

type State =
  | { kind: "checking" }
  | { kind: "error"; message: string }
  | { kind: "signed-out"; message: string | null }
  | { kind: "signed-in"; session: Session };

type Tab = "links" | "settings";

export function AdminPage() {
  const [state, setState] = useState<State>({ kind: "checking" });

  const check = useCallback(async () => {
    setState({ kind: "checking" });
    try {
      setState({ kind: "signed-in", session: await api.session() });
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) setState({ kind: "signed-out", message: null });
      else setState({ kind: "error", message: errorMessage(e) });
    }
  }, []);

  useEffect(() => {
    void check();
  }, [check]);

  const onUnauthorized = useCallback(() => {
    setState({ kind: "signed-out", message: "Your session has ended. Sign in again." });
  }, []);

  switch (state.kind) {
    case "checking":
      return (
        <p className="card narrow muted" aria-busy="true">
          Loading…
        </p>
      );
    case "error":
      return (
        <div className="card narrow alert error" role="alert">
          <p>{state.message}</p>
          <button type="button" className="button secondary" onClick={() => void check()}>
            Try again
          </button>
        </div>
      );
    case "signed-out":
      return <Login message={state.message} onSignedIn={() => void check()} />;
    case "signed-in":
      return (
        <Dashboard
          session={state.session}
          onUnauthorized={onUnauthorized}
          onLoggedOut={() => setState({ kind: "signed-out", message: "You are signed out." })}
        />
      );
  }
}

function Login({ message, onSignedIn }: { message: string | null; onSignedIn: () => void }) {
  const [password, setPassword] = useState(""); // memory only
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const ref = useRef<HTMLInputElement>(null);

  useEffect(() => ref.current?.focus(), []);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (password === "") {
      setError("Enter the admin password.");
      ref.current?.focus();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api.login(password);
      setPassword("");
      onSignedIn();
    } catch (err) {
      setError(errorMessage(err));
      ref.current?.focus();
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card narrow" aria-labelledby="login-title">
      <h1 id="login-title">Admin sign-in</h1>
      {message ? (
        <p className="alert info" role="status">
          {message}
        </p>
      ) : null}
      <form onSubmit={submit} noValidate aria-busy={busy}>
        <input type="text" name="username" value="admin" autoComplete="username" readOnly hidden />
        <Field
          label="Admin password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={error}
          inputRef={ref}
        />
        <button type="submit" className="button primary" disabled={busy}>
          {busy ? "Signing in…" : "Sign in"}
        </button>
      </form>
    </section>
  );
}

interface DashboardProps {
  session: Session;
  onUnauthorized: () => void;
  onLoggedOut: () => void;
}

const TABS: { id: Tab; label: string }[] = [
  { id: "links", label: "Links" },
  { id: "settings", label: "Settings" },
];

function Dashboard({ session, onUnauthorized, onLoggedOut }: DashboardProps) {
  const [tab, setTab] = useState<Tab>("links");
  const [current, setCurrent] = useState(session);
  const tabRefs = useRef<Record<Tab, HTMLButtonElement | null>>({ links: null, settings: null });

  useEffect(() => setCurrent(session), [session]);

  // Fresh click counters and expiry when Settings opens; the tab itself stays put.
  const refresh = useCallback(async () => {
    try {
      setCurrent(await api.session());
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) onUnauthorized();
    }
  }, [onUnauthorized]);

  // Arrow keys move between tabs (WAI-ARIA tabs pattern).
  function onTabKey(e: KeyboardEvent<HTMLButtonElement>) {
    const i = TABS.findIndex((t) => t.id === tab);
    let next = i;
    if (e.key === "ArrowRight") next = (i + 1) % TABS.length;
    else if (e.key === "ArrowLeft") next = (i - 1 + TABS.length) % TABS.length;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = TABS.length - 1;
    else return;
    e.preventDefault();
    const t = TABS[next];
    if (!t) return;
    setTab(t.id);
    tabRefs.current[t.id]?.focus();
  }

  return (
    <div className="dashboard">
      <div className="dash-head">
        <h1>Admin</h1>
        <div role="tablist" aria-label="Admin sections" className="tabs">
          {TABS.map((t) => (
            <button
              key={t.id}
              id={`tab-${t.id}`}
              ref={(el) => {
                tabRefs.current[t.id] = el;
              }}
              type="button"
              role="tab"
              aria-selected={tab === t.id}
              aria-controls={`panel-${t.id}`}
              tabIndex={tab === t.id ? 0 : -1}
              className="tab"
              onClick={() => {
                setTab(t.id);
                if (t.id === "settings") void refresh();
              }}
              onKeyDown={onTabKey}
            >
              {t.label}
            </button>
          ))}
        </div>
      </div>

      <div id="panel-links" role="tabpanel" aria-labelledby="tab-links" hidden={tab !== "links"}>
        {tab === "links" ? <LinksPanel onUnauthorized={onUnauthorized} /> : null}
      </div>
      <div id="panel-settings" role="tabpanel" aria-labelledby="tab-settings" hidden={tab !== "settings"}>
        {tab === "settings" ? (
          <SettingsPanel
            session={current}
            onUnauthorized={onUnauthorized}
            onLoggedOut={onLoggedOut}
            onSessionRenewed={(expiresAt) => setCurrent({ ...current, expires_at: expiresAt })}
          />
        ) : null}
      </div>
    </div>
  );
}
