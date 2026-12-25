import { useRef, useState, type FormEvent } from "react";
import { api, ApiError, checkNewPassword, errorCode, errorMessage, formatTime, type Session } from "../api";
import { Field } from "../components/Field";

interface Props {
  session: Session;
  onUnauthorized: () => void;
  onLoggedOut: () => void;
  onSessionRenewed: (expiresAt: string) => void;
}

export function SettingsPanel({ session, onUnauthorized, onLoggedOut, onSessionRenewed }: Props) {
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutError, setLogoutError] = useState<string | null>(null);

  async function logout() {
    setLoggingOut(true);
    setLogoutError(null);
    try {
      await api.logout();
      onLoggedOut();
    } catch (e) {
      setLogoutError(errorMessage(e));
      setLoggingOut(false);
    }
  }

  return (
    <div className="settings">
      <MakePasswordForm onUnauthorized={onUnauthorized} />
      <AdminPasswordForm onUnauthorized={onUnauthorized} onSessionRenewed={onSessionRenewed} />

      <section className="card" aria-labelledby="session-title">
        <h2 id="session-title">Session</h2>
        <p>
          This sign-in lasts until <time dateTime={session.expires_at}>{formatTime(session.expires_at)}</time>.
        </p>
        <p className="hint">
          Clicks since the service started: {session.clicks.written.toLocaleString()} saved
          {session.clicks.queued > 0 ? `, ${session.clicks.queued.toLocaleString()} waiting` : ""}
          {session.clicks.dropped > 0 ? `, ${session.clicks.dropped.toLocaleString()} dropped because the queue was full` : ""}
          {session.clicks.skipped > 0 ? `, ${session.clicks.skipped.toLocaleString()} skipped for deleted links` : ""}.
        </p>
        {logoutError ? (
          <p className="alert error" role="alert">
            {logoutError}
          </p>
        ) : null}
        <button type="button" className="button secondary" onClick={() => void logout()} disabled={loggingOut}>
          {loggingOut ? "Signing out…" : "Log out"}
        </button>
      </section>
    </div>
  );
}

function MakePasswordForm({ onUnauthorized }: { onUnauthorized: () => void }) {
  const [pw, setPw] = useState("");
  const [repeat, setRepeat] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const firstRef = useRef<HTMLInputElement>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setDone(false);
    const problem = checkNewPassword(pw, repeat);
    if (problem) {
      setError(problem);
      firstRef.current?.focus();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api.setMakePassword(pw);
      setPw("");
      setRepeat("");
      setDone(true);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setError(errorMessage(err));
      firstRef.current?.focus();
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card" aria-labelledby="makepw-title">
      <h2 id="makepw-title">Make password</h2>
      <p className="hint">The password for /make. A new one works at once; the old one stops working.</p>
      <form onSubmit={submit} noValidate aria-busy={busy}>
        {/* Lets password managers file this under the right entry. */}
        <input type="text" name="username" value="make" autoComplete="username" readOnly hidden />
        <Field
          label="New make password"
          type="password"
          autoComplete="new-password"
          required
          value={pw}
          onChange={(e) => setPw(e.target.value)}
          hint="12 to 72 bytes. It must differ from the admin password."
          error={error}
          inputRef={firstRef}
        />
        <Field
          label="Repeat the new make password"
          type="password"
          autoComplete="new-password"
          required
          value={repeat}
          onChange={(e) => setRepeat(e.target.value)}
        />
        {done ? (
          <p className="alert success" role="status">
            The make password was changed.
          </p>
        ) : null}
        <button type="submit" className="button primary" disabled={busy}>
          {busy ? "Saving…" : "Change make password"}
        </button>
      </form>
    </section>
  );
}

function AdminPasswordForm({
  onUnauthorized,
  onSessionRenewed,
}: {
  onUnauthorized: () => void;
  onSessionRenewed: (expiresAt: string) => void;
}) {
  const [current, setCurrent] = useState("");
  const [pw, setPw] = useState("");
  const [repeat, setRepeat] = useState("");
  const [busy, setBusy] = useState(false);
  const [currentError, setCurrentError] = useState<string | null>(null);
  const [newError, setNewError] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const currentRef = useRef<HTMLInputElement>(null);
  const newRef = useRef<HTMLInputElement>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setDone(false);
    setCurrentError(null);
    setNewError(null);
    setFormError(null);
    if (current === "") {
      setCurrentError("Enter the current admin password.");
      currentRef.current?.focus();
      return;
    }
    const problem = checkNewPassword(pw, repeat);
    if (problem) {
      setNewError(problem);
      newRef.current?.focus();
      return;
    }
    setBusy(true);
    try {
      const res = await api.setAdminPassword(current, pw);
      setCurrent("");
      setPw("");
      setRepeat("");
      setDone(true);
      onSessionRenewed(res.expires_at);
    } catch (err) {
      const code = errorCode(err);
      if (err instanceof ApiError && err.status === 401 && code === "unauthorized") {
        onUnauthorized();
        return;
      }
      if (code === "wrong_password" || code === "password_required") {
        setCurrentError(errorMessage(err));
        currentRef.current?.focus();
      } else if (code === "invalid_password_length" || code === "passwords_must_differ") {
        setNewError(errorMessage(err));
        newRef.current?.focus();
      } else {
        setFormError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card" aria-labelledby="adminpw-title">
      <h2 id="adminpw-title">Admin password</h2>
      <p className="hint">Changing it signs out every other device. This one stays signed in.</p>
      <form onSubmit={submit} noValidate aria-busy={busy}>
        <input type="text" name="username" value="admin" autoComplete="username" readOnly hidden />
        <Field
          label="Current admin password"
          type="password"
          autoComplete="current-password"
          required
          value={current}
          onChange={(e) => setCurrent(e.target.value)}
          error={currentError}
          inputRef={currentRef}
        />
        <Field
          label="New admin password"
          type="password"
          autoComplete="new-password"
          required
          value={pw}
          onChange={(e) => setPw(e.target.value)}
          hint="12 to 72 bytes. It must differ from the make password."
          error={newError}
          inputRef={newRef}
        />
        <Field
          label="Repeat the new admin password"
          type="password"
          autoComplete="new-password"
          required
          value={repeat}
          onChange={(e) => setRepeat(e.target.value)}
        />
        {formError ? (
          <p className="alert error" role="alert">
            {formError}
          </p>
        ) : null}
        {done ? (
          <p className="alert success" role="status">
            The admin password was changed. Every other session was signed out.
          </p>
        ) : null}
        <button type="submit" className="button primary" disabled={busy}>
          {busy ? "Saving…" : "Change admin password"}
        </button>
      </form>
    </section>
  );
}
