import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, ApiError, setCSRF } from "./api";
import { AuthPage } from "./pages/Auth";
import { AboutPage } from "./pages/About";
import { DeploymentsPage } from "./pages/Deployments";
import { InfrastructurePage } from "./pages/Infrastructure";
import { OverviewPage } from "./pages/Overview";
import { ProjectPage } from "./pages/Project";
import { ProjectsPage } from "./pages/Projects";
import { SecurityPage } from "./pages/Security";
import { ServicePage } from "./pages/Service";
import { SettingsPage } from "./pages/Settings";
import { navigate, useRoute } from "./router";
import type { Meta, Session } from "./types";
import { Button, ErrorNote } from "./ui";

const NAV = [
  { name: "overview", label: "Overview" },
  { name: "projects", label: "Projects" },
  { name: "deployments", label: "Deployments" },
  { name: "infrastructure", label: "Infrastructure" },
  { name: "security", label: "Security" },
  { name: "settings", label: "Settings" },
];

type Theme = "dark" | "light";

function initialTheme(): Theme {
  const stored = localStorage.getItem("dockyard-theme");
  if (stored === "dark" || stored === "light") return stored;
  return window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
}

export default function App() {
  const [theme, setTheme] = useState<Theme>(initialTheme);
  useEffect(() => {
    document.documentElement.dataset.theme = theme;
    localStorage.setItem("dockyard-theme", theme);
  }, [theme]);

  const meta = useQuery<Meta>({ queryKey: ["meta"], queryFn: api.meta, staleTime: 30_000 });
  const me = useQuery<Session>({
    queryKey: ["me"],
    queryFn: async () => {
      const session = await api.me();
      setCSRF(session.csrf_token);
      return session;
    },
    retry: (count, error) => !(error instanceof ApiError && error.status === 401) && count < 2,
    refetchOnWindowFocus: false,
    staleTime: 20_000,
  });

  if (me.isLoading) {
    return (
      <div className="boot" role="status" aria-live="polite">
        <span className="brand-mark" aria-hidden="true" />
        <p>Starting Dockyard…</p>
      </div>
    );
  }
  if (me.isError && !(me.error instanceof ApiError && me.error.status === 401)) {
    return <div className="boot"><ErrorNote error={me.error} /></div>;
  }
  if (!me.data) {
    return <AuthPage meta={meta.data} />;
  }
  return <Shell session={me.data} meta={meta.data} theme={theme} onTheme={setTheme} />;
}

function Shell({
  session, meta, theme, onTheme,
}: { session: Session; meta: Meta | undefined; theme: Theme; onTheme: (t: Theme) => void }) {
  const route = useRoute();
  const qc = useQueryClient();
  const [navOpen, setNavOpen] = useState(false);

  const logout = useMutation({
    mutationFn: api.logout,
    onSuccess: () => {
      qc.clear();
      window.location.hash = "#/";
      void qc.invalidateQueries({ queryKey: ["me"] });
    },
  });

  useEffect(() => { setNavOpen(false); }, [route.name, route.param]);

  const title = NAV.find((n) => n.name === route.name)?.label
    ?? (route.name === "about" ? "About" : route.name === "project" ? "Project" : "Dockyard");

  return (
    <div className="app">
      <a className="skip" href="#main">Skip to content</a>
      <aside className={`sidebar ${navOpen ? "sidebar-open" : ""}`}>
        <div className="brand">
          <span className="brand-mark" aria-hidden="true" />
          <span>
            <span className="brand-name">Dockyard</span>
            <span className="brand-sub">self-hosted PaaS</span>
          </span>
        </div>
        <nav aria-label="Primary">
          <ul className="nav">
            {NAV.map((item) => (
              <li key={item.name}>
                <a
                  href={`#/${item.name}`}
                  className={`nav-item ${route.name === item.name || (item.name === "projects" && route.name === "project") ? "nav-on" : ""}`}
                  aria-current={route.name === item.name ? "page" : undefined}
                >
                  <span className="nav-glyph" aria-hidden="true" />
                  {item.label}
                </a>
              </li>
            ))}
          </ul>
        </nav>
        <div className="sidebar-foot">
          <button className="nav-item nav-button" onClick={() => navigate("about")} aria-current={route.name === "about" ? "page" : undefined}>
            <span className="nav-glyph" aria-hidden="true" />
            About &amp; limits
          </button>
          <div className="theme-row">
            <span className="muted">Theme</span>
            <div className="segmented" role="group" aria-label="Colour theme">
              <button className={theme === "dark" ? "seg-on" : ""} aria-pressed={theme === "dark"} onClick={() => onTheme("dark")}>Dark</button>
              <button className={theme === "light" ? "seg-on" : ""} aria-pressed={theme === "light"} onClick={() => onTheme("light")}>Light</button>
            </div>
          </div>
          <p className="sidebar-version mono">v{meta?.version ?? "dev"}</p>
        </div>
      </aside>

      <div className="shell">
        <header className="topbar">
          <button
            className="icon-btn nav-toggle"
            aria-expanded={navOpen}
            aria-label="Toggle navigation"
            onClick={() => setNavOpen((v) => !v)}
          >
            ☰
          </button>
          <div className="topbar-title">
            <span className="eyebrow">{session.org?.name ?? "workspace"}</span>
            <span className="topbar-page">{title}</span>
          </div>
          <div className="topbar-actions">
            <span className="user-chip" title={session.user.email}>
              <span className="avatar" aria-hidden="true">{session.user.display_name.slice(0, 1).toUpperCase()}</span>
              <span className="user-meta">
                <span>{session.user.display_name}</span>
                <span className="muted">{session.user.email}</span>
              </span>
            </span>
            <Button variant="ghost" className="btn-sm" loading={logout.isPending} onClick={() => logout.mutate()}>
              Sign out
            </Button>
          </div>
        </header>
        <main id="main" className="main" tabIndex={-1}>
          {route.name === "overview" ? <OverviewPage /> : null}
          {route.name === "projects" ? <ProjectsPage /> : null}
          {route.name === "project" && route.param ? <ProjectPage id={route.param} /> : null}
          {route.name === "service" && route.param ? <ServicePage id={route.param} /> : null}
          {route.name === "deployments" ? <DeploymentsPage /> : null}
          {route.name === "infrastructure" ? <InfrastructurePage isAdmin={session.user.is_admin} /> : null}
          {route.name === "security" ? <SecurityPage /> : null}
          {route.name === "settings" ? <SettingsPage session={session} meta={meta} /> : null}
          {route.name === "about" ? <AboutPage /> : null}
          {!["overview", "projects", "project", "service", "deployments", "infrastructure", "security", "settings", "about"].includes(route.name) ? (
            <div className="empty"><p>Unknown page.</p><Button onClick={() => navigate("overview")}>Back to overview</Button></div>
          ) : null}
        </main>
      </div>
    </div>
  );
}
