import { useRef, useState, type FormEvent } from "react";
import { api, checkCode, checkUrl, errorCode, errorMessage, type Link } from "../api";
import { CopyButton } from "../components/CopyButton";
import { Field } from "../components/Field";

type FieldName = "url" | "code" | "password";

// Which field a server error belongs to, so it is shown (and focused) there.
function fieldFor(code: string): FieldName | null {
  switch (code) {
    case "invalid_url":
    case "self_link":
      return "url";
    case "invalid_code":
    case "code_reserved":
    case "code_taken":
      return "code";
    case "password_required":
    case "wrong_password":
      return "password";
    default:
      return null;
  }
}

export function MakePage() {
  const [url, setUrl] = useState("");
  const [code, setCode] = useState("");
  const [password, setPassword] = useState(""); // kept in memory only, never stored
  const [busy, setBusy] = useState(false);
  const [errors, setErrors] = useState<Partial<Record<FieldName, string>>>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [made, setMade] = useState<Link | null>(null);

  const refs = {
    url: useRef<HTMLInputElement>(null),
    code: useRef<HTMLInputElement>(null),
    password: useRef<HTMLInputElement>(null),
  };
  const resultRef = useRef<HTMLHeadingElement>(null);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setFormError(null);

    const found: Partial<Record<FieldName, string>> = {};
    const urlErr = checkUrl(url);
    if (urlErr) found.url = urlErr;
    if (code !== "") {
      const codeErr = checkCode(code);
      if (codeErr) found.code = codeErr;
    }
    if (password === "") found.password = "Enter the make password.";
    setErrors(found);
    const first = (["url", "code", "password"] as const).find((f) => found[f]);
    if (first) {
      refs[first].current?.focus();
      return;
    }

    setBusy(true);
    try {
      const res = await api.make(url.trim(), code, password);
      setMade(res.link);
      setUrl("");
      setCode("");
      setErrors({});
      // Move focus to the result so screen readers announce it and keyboard users can copy.
      window.setTimeout(() => resultRef.current?.focus(), 0);
    } catch (err) {
      const field = fieldFor(errorCode(err));
      setMade(null);
      if (field) {
        setErrors({ [field]: errorMessage(err) });
        refs[field].current?.focus();
      } else {
        setFormError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card narrow" aria-labelledby="make-title">
      <h1 id="make-title">Make a short link</h1>

      {made ? (
        <div className="result" role="status">
          <h2 ref={resultRef} tabIndex={-1}>
            Your short link is ready
          </h2>
          <div className="result-row">
            <a className="short-url" href={made.short_url} target="_blank" rel="noopener noreferrer">
              {made.short_url}
            </a>
            <CopyButton text={made.short_url} />
          </div>
          <p className="hint break">
            Goes to <span className="mono">{made.url}</span>
          </p>
        </div>
      ) : null}

      <form onSubmit={onSubmit} noValidate aria-busy={busy}>
        <Field
          label="Original URL"
          name="url"
          type="url"
          inputMode="url"
          autoComplete="off"
          spellCheck={false}
          placeholder="https://example.com/a/long/path"
          required
          maxLength={2048}
          value={url}
          onChange={(e) => setUrl(e.target.value)}
          error={errors.url ?? null}
          inputRef={refs.url}
        />
        <Field
          label="Custom code"
          name="code"
          autoComplete="off"
          autoCapitalize="off"
          spellCheck={false}
          maxLength={8}
          placeholder="leave blank for a random one"
          hint="Up to 8 letters, digits, - or _. Case-sensitive. Used exactly as typed."
          value={code}
          onChange={(e) => setCode(e.target.value)}
          error={errors.code ?? null}
          inputRef={refs.code}
        />
        <Field
          label="Make password"
          name="password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={errors.password ?? null}
          inputRef={refs.password}
        />

        {formError ? (
          <p className="alert error" role="alert">
            {formError}
          </p>
        ) : null}

        <button type="submit" className="button primary" disabled={busy}>
          {busy ? "Making the link…" : "Make short link"}
        </button>
      </form>
    </section>
  );
}
