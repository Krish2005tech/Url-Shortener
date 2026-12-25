import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import {
  api,
  ApiError,
  checkCode,
  checkUrl,
  errorCode,
  errorMessage,
  formatTime,
  type Link,
  type LinkPage,
  type SortKey,
  type SortOrder,
} from "../api";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { CopyButton } from "../components/CopyButton";

interface Props {
  onUnauthorized: () => void;
}

const COLUMNS: { key: SortKey; label: string }[] = [
  { key: "code", label: "Code" },
  { key: "url", label: "Original URL" },
  { key: "created_at", label: "Created" },
  { key: "updated_at", label: "Updated" },
  { key: "clicks", label: "Clicks" },
];

const PER_PAGE_OPTIONS = [10, 25, 50, 100];

export function LinksPanel({ onUnauthorized }: Props) {
  const [search, setSearch] = useState("");
  const [query, setQuery] = useState(""); // the debounced search text actually sent
  const [sort, setSort] = useState<SortKey>("created_at");
  const [order, setOrder] = useState<SortOrder>("desc");
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(25);

  const [data, setData] = useState<LinkPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [editing, setEditing] = useState<number | null>(null);
  const [deleting, setDeleting] = useState<Link | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const requestSeq = useRef(0);

  const handle = useCallback(
    (e: unknown): boolean => {
      if (e instanceof ApiError && e.status === 401) {
        onUnauthorized();
        return true;
      }
      return false;
    },
    [onUnauthorized],
  );

  // Wait until typing pauses before searching.
  useEffect(() => {
    const t = window.setTimeout(() => {
      setQuery(search.trim());
      setPage(1);
    }, 300);
    return () => window.clearTimeout(t);
  }, [search]);

  const load = useCallback(async () => {
    const seq = ++requestSeq.current;
    setLoading(true);
    setLoadError(null);
    try {
      const res = await api.links({ q: query, sort, order, page, perPage });
      if (seq !== requestSeq.current) return; // a newer request has started
      const lastPage = Math.max(1, Math.ceil(res.total / res.per_page));
      if (page > lastPage) {
        setPage(lastPage); // e.g. the last row of the last page was deleted
        return;
      }
      setData(res);
    } catch (e) {
      if (seq !== requestSeq.current || handle(e)) return;
      setLoadError(errorMessage(e));
    } finally {
      if (seq === requestSeq.current) setLoading(false);
    }
  }, [query, sort, order, page, perPage, handle]);

  useEffect(() => {
    void load();
  }, [load]);

  function sortBy(key: SortKey) {
    if (key === sort) {
      setOrder(order === "asc" ? "desc" : "asc");
    } else {
      setSort(key);
      setOrder(key === "code" || key === "url" ? "asc" : "desc");
    }
    setPage(1);
  }

  async function confirmDelete() {
    if (!deleting) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await api.deleteLink(deleting.id);
      setNotice(`Deleted ${deleting.short_url}. The code "${deleting.code}" is free again.`);
      setDeleting(null);
      void load();
    } catch (e) {
      if (handle(e)) return;
      if (errorCode(e) === "not_found") {
        setDeleting(null);
        setNotice("That link was already deleted.");
        void load();
      } else {
        setDeleteError(errorMessage(e));
      }
    } finally {
      setDeleteBusy(false);
    }
  }

  const totalPages = data ? Math.max(1, Math.ceil(data.total / data.per_page)) : 1;
  const links = data?.links ?? [];

  return (
    <section aria-labelledby="links-title" className="card">
      <div className="panel-head">
        <h2 id="links-title">Links</h2>
        <div className="search">
          <label htmlFor="search" className="visually-hidden">
            Search links
          </label>
          <input
            id="search"
            type="search"
            placeholder="Search code or URL"
            autoComplete="off"
            spellCheck={false}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>
      </div>

      {notice ? (
        <p className="alert success" role="status">
          {notice}{" "}
          <button type="button" className="link-button" onClick={() => setNotice(null)}>
            Dismiss
          </button>
        </p>
      ) : null}

      {loadError ? (
        <div className="alert error" role="alert">
          <p>{loadError}</p>
          <button type="button" className="button secondary" onClick={() => void load()}>
            Try again
          </button>
        </div>
      ) : null}

      <div className="table-wrap" aria-busy={loading}>
        {loading && !data ? <p className="muted">Loading links…</p> : null}

        {data && links.length === 0 && !loading ? (
          <div className="empty">
            {query ? (
              <p>No links match “{query}”.</p>
            ) : (
              <p>
                No links yet. <a href="/make">Make the first one</a>.
              </p>
            )}
          </div>
        ) : null}

        {links.length > 0 ? (
          <table className="links">
            <caption className="visually-hidden">
              Links, sorted by {COLUMNS.find((c) => c.key === sort)?.label} {order === "asc" ? "ascending" : "descending"}
            </caption>
            <thead>
              <tr>
                {COLUMNS.map((c) => (
                  <th
                    key={c.key}
                    scope="col"
                    aria-sort={sort === c.key ? (order === "asc" ? "ascending" : "descending") : "none"}
                  >
                    <button type="button" className="sort" onClick={() => sortBy(c.key)}>
                      {c.label}
                      <span aria-hidden="true" className="sort-mark">
                        {sort === c.key ? (order === "asc" ? "▲" : "▼") : ""}
                      </span>
                    </button>
                  </th>
                ))}
                <th scope="col">
                  <span className="visually-hidden">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {links.map((l) =>
                editing === l.id ? (
                  <EditRow
                    key={l.id}
                    link={l}
                    onCancel={() => setEditing(null)}
                    onSaved={(saved) => {
                      setEditing(null);
                      setNotice(`Saved ${saved.short_url}.`);
                      void load();
                    }}
                    onError={handle}
                  />
                ) : (
                  <tr key={l.id}>
                    <td data-label="Code">
                      <a href={l.short_url} className="mono" target="_blank" rel="noopener noreferrer">
                        {l.code}
                      </a>
                    </td>
                    <td data-label="Original URL" className="url-cell">
                      <a href={l.url} target="_blank" rel="noopener noreferrer" className="break">
                        {l.url}
                      </a>
                    </td>
                    <td data-label="Created">
                      <time dateTime={l.created_at}>{formatTime(l.created_at)}</time>
                    </td>
                    <td data-label="Updated">
                      <time dateTime={l.updated_at}>{formatTime(l.updated_at)}</time>
                    </td>
                    <td data-label="Clicks" className="num">
                      {l.click_count.toLocaleString()}
                    </td>
                    <td className="row-actions">
                      <CopyButton text={l.short_url} />
                      <button
                        type="button"
                        className="button secondary"
                        onClick={() => setEditing(l.id)}
                        aria-label={`Edit ${l.code}`}
                      >
                        Edit
                      </button>
                      <button
                        type="button"
                        className="button danger-outline"
                        onClick={() => {
                          setDeleteError(null);
                          setDeleting(l);
                        }}
                        aria-label={`Delete ${l.code}`}
                      >
                        Delete
                      </button>
                    </td>
                  </tr>
                ),
              )}
            </tbody>
          </table>
        ) : null}
      </div>

      {data && data.total > 0 ? (
        <nav className="pager" aria-label="Pages">
          <button type="button" className="button secondary" disabled={page <= 1 || loading} onClick={() => setPage(page - 1)}>
            Previous
          </button>
          <span aria-live="polite">
            Page {page} of {totalPages} · {data.total.toLocaleString()} {data.total === 1 ? "link" : "links"}
          </span>
          <button
            type="button"
            className="button secondary"
            disabled={page >= totalPages || loading}
            onClick={() => setPage(page + 1)}
          >
            Next
          </button>
          <label className="per-page">
            Per page{" "}
            <select
              value={perPage}
              onChange={(e) => {
                setPerPage(Number(e.target.value));
                setPage(1);
              }}
            >
              {PER_PAGE_OPTIONS.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </select>
          </label>
        </nav>
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title="Delete this link?"
        confirmLabel="Delete"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onCancel={() => setDeleting(null)}
      >
        {deleting ? (
          <>
            <p>
              <span className="mono">{deleting.short_url}</span> will stop working and its{" "}
              {deleting.click_count.toLocaleString()} recorded {deleting.click_count === 1 ? "click is" : "clicks are"} deleted.
              The code “{deleting.code}” becomes free for a new link.
            </p>
            <p className="hint break">It goes to {deleting.url}</p>
          </>
        ) : null}
      </ConfirmDialog>
    </section>
  );
}

interface EditProps {
  link: Link;
  onCancel: () => void;
  onSaved: (l: Link) => void;
  onError: (e: unknown) => boolean;
}

function EditRow({ link, onCancel, onSaved, onError }: EditProps) {
  const [code, setCode] = useState(link.code);
  const [url, setUrl] = useState(link.url);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const codeRef = useRef<HTMLInputElement>(null);
  const errId = `edit-${link.id}-error`;

  useEffect(() => codeRef.current?.focus(), []);

  async function save(e: FormEvent) {
    e.preventDefault();
    const change: { code?: string; url?: string } = {};
    if (code !== link.code) change.code = code;
    if (url.trim() !== link.url) change.url = url.trim();
    if (change.code === undefined && change.url === undefined) {
      onCancel();
      return;
    }
    const problem = (change.code !== undefined ? checkCode(change.code) : null) ?? (change.url !== undefined ? checkUrl(change.url) : null);
    if (problem) {
      setError(problem);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await api.updateLink(link.id, change);
      onSaved(res.link);
    } catch (err) {
      if (onError(err)) return;
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <tr className="editing">
      <td colSpan={6}>
        <form className="edit-form" onSubmit={save} onKeyDown={(e) => e.key === "Escape" && !busy && onCancel()} aria-busy={busy}>
          <div className="field">
            <label htmlFor={`edit-code-${link.id}`}>Code</label>
            <input
              id={`edit-code-${link.id}`}
              ref={codeRef}
              value={code}
              maxLength={8}
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
              onChange={(e) => setCode(e.target.value)}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? errId : undefined}
            />
          </div>
          <div className="field grow">
            <label htmlFor={`edit-url-${link.id}`}>Original URL</label>
            <input
              id={`edit-url-${link.id}`}
              type="url"
              value={url}
              maxLength={2048}
              autoComplete="off"
              spellCheck={false}
              onChange={(e) => setUrl(e.target.value)}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? errId : undefined}
            />
          </div>
          <div className="actions">
            <button type="button" className="button secondary" onClick={onCancel} disabled={busy}>
              Cancel
            </button>
            <button type="submit" className="button primary" disabled={busy}>
              {busy ? "Saving…" : "Save"}
            </button>
          </div>
          {error ? (
            <p id={errId} className="alert error full" role="alert">
              {error}
            </p>
          ) : null}
          <p className="hint full">Changing the code keeps the click history. The old code stops working at once.</p>
        </form>
      </td>
    </tr>
  );
}
