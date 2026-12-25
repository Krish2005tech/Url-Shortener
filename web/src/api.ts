// Small typed client for the Go API. Passwords only ever travel in request bodies over HTTPS;
// nothing here stores them.

export interface Link {
  id: number;
  code: string;
  url: string;
  short_url: string;
  click_count: number;
  created_at: string; // UTC ISO time
  updated_at: string;
}

export interface ClickStats {
  queued: number;
  written: number;
  dropped: number;
  skipped: number;
}

export interface Session {
  expires_at: string;
  clicks: ClickStats;
}

export interface LinkPage {
  links: Link[];
  total: number;
  page: number;
  per_page: number;
}

export type SortKey = "code" | "url" | "created_at" | "updated_at" | "clicks";
export type SortOrder = "asc" | "desc";

export class ApiError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

function isErrorBody(v: unknown): v is { error: { code: string; message: string } } {
  if (typeof v !== "object" || v === null || !("error" in v)) return false;
  const e = (v as { error: unknown }).error;
  return (
    typeof e === "object" &&
    e !== null &&
    typeof (e as { code?: unknown }).code === "string" &&
    typeof (e as { message?: unknown }).message === "string"
  );
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = {
    method,
    credentials: "same-origin",
    cache: "no-store",
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
  };
  if (body !== undefined) init.body = JSON.stringify(body);

  let res: Response;
  try {
    res = await fetch(path, init);
  } catch {
    throw new ApiError(0, "network", "Could not reach the server. Check your connection and try again.");
  }
  if (res.status === 204) return undefined as T;

  let data: unknown = null;
  const text = await res.text();
  if (text !== "") {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    if (isErrorBody(data)) throw new ApiError(res.status, data.error.code, data.error.message);
    if (res.status === 429) {
      throw new ApiError(429, "rate_limited", "Too many attempts. Wait a minute and try again.");
    }
    throw new ApiError(res.status, "http_" + res.status, `The server answered with an error (${res.status}).`);
  }
  return data as T;
}

export const api = {
  make: (url: string, code: string, password: string) =>
    request<{ link: Link }>("POST", "/api/make", { url, code, password }),

  login: (password: string) => request<{ expires_at: string }>("POST", "/api/admin/login", { password }),
  logout: () => request<void>("POST", "/api/admin/logout"),
  session: () => request<Session>("GET", "/api/admin/session"),

  links: (p: { q: string; sort: SortKey; order: SortOrder; page: number; perPage: number }) => {
    const qs = new URLSearchParams({
      sort: p.sort,
      order: p.order,
      page: String(p.page),
      per_page: String(p.perPage),
    });
    if (p.q !== "") qs.set("q", p.q);
    return request<LinkPage>("GET", "/api/admin/links?" + qs.toString());
  },
  updateLink: (id: number, change: { code?: string; url?: string }) =>
    request<{ link: Link }>("PATCH", `/api/admin/links/${id}`, change),
  deleteLink: (id: number) => request<void>("DELETE", `/api/admin/links/${id}`),

  setMakePassword: (newPassword: string) =>
    request<void>("PUT", "/api/admin/passwords/make", { new_password: newPassword }),
  setAdminPassword: (currentPassword: string, newPassword: string) =>
    request<{ expires_at: string }>("PUT", "/api/admin/passwords/admin", {
      current_password: currentPassword,
      new_password: newPassword,
    }),
};

export function errorMessage(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  return "Something went wrong. Try again.";
}

export function errorCode(e: unknown): string {
  return e instanceof ApiError ? e.code : "unknown";
}

// Same rules as the server, checked early so mistakes show before a round trip.
export const CODE_PATTERN = /^[A-Za-z0-9_-]{1,8}$/;
export const RESERVED = ["make", "admin", "api", "assets", "healthz"];

export function checkCode(code: string): string | null {
  if (!CODE_PATTERN.test(code)) return "The code must be 1-8 characters: letters, digits, - and _.";
  if (RESERVED.includes(code.toLowerCase())) return "This code is reserved. Choose another one.";
  return null;
}

export function checkUrl(url: string): string | null {
  const s = url.trim();
  if (s === "") return "Enter the URL to shorten.";
  if (!/^https?:\/\//i.test(s)) return "Enter an absolute URL that starts with http:// or https://.";
  if (s.length > 2048) return "The URL is too long (at most 2048 characters).";
  return null;
}

export function passwordBytes(pw: string): number {
  return new TextEncoder().encode(pw).length;
}

export function checkNewPassword(pw: string, repeat: string): string | null {
  const n = passwordBytes(pw);
  if (n < 12 || n > 72) return `The password must be 12 to 72 bytes long (this one is ${n}).`;
  if (pw !== repeat) return "The two new passwords are not the same.";
  return null;
}

export function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}
