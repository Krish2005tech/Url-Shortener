import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { AdminPage } from "./pages/Admin";
import { MakePage } from "./pages/Make";
import "./styles.css";

// Two pages, each served by the Go server at its own path, so no client-side router is needed.
const page = window.location.pathname === "/admin" ? "admin" : "make";

function App() {
  return (
    <>
      <a className="skip-link" href="#main">
        Skip to content
      </a>
      <header className="site-header">
        <a className="brand" href="/make">
          go.krish.codes
        </a>
        <nav aria-label="Main">
          <a href="/make" aria-current={page === "make" ? "page" : undefined}>
            Make
          </a>
          <a href="/admin" aria-current={page === "admin" ? "page" : undefined}>
            Admin
          </a>
        </nav>
      </header>
      <main id="main" tabIndex={-1}>
        {page === "admin" ? <AdminPage /> : <MakePage />}
      </main>
    </>
  );
}

const root = document.getElementById("root");
if (root) {
  document.title = page === "admin" ? "Admin · go.krish.codes" : "Make a link · go.krish.codes";
  createRoot(root).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
}
