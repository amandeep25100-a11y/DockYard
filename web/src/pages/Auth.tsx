import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import type { Meta } from "../types";
import { Button, ErrorNote, Field } from "../ui";

export function AuthPage({ meta }: { meta: Meta | undefined }) {
  const qc = useQueryClient();
  const firstRun = Boolean(meta?.first_run);
  const [mode, setMode] = useState<"login" | "register">(firstRun ? "register" : "login");
  const [email, setEmail] = useState("");
  const [username, setUsername] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<unknown>(null);

  const login = useMutation({
    mutationFn: () => api.login(email, password),
    onSuccess: (session) => {
      qc.setQueryData(["me"], session);
      void qc.invalidateQueries();
    },
    onError: (err) => setError(err),
  });
  const register = useMutation({
    mutationFn: () => api.register({ email, username, password, display_name: displayName || username }),
    onSuccess: (session) => {
      qc.setQueryData(["me"], session);
      void qc.invalidateQueries();
    },
    onError: (err) => setError(err),
  });
  const busy = login.isPending || register.isPending;

  return (
    <main className="auth">
      <div className="auth-panel">
        <div className="brand brand-lg">
          <span className="brand-mark" aria-hidden="true" />
          <span className="brand-name">Dockyard</span>
        </div>
        <p className="auth-tagline">Ship applications. Own your infrastructure.</p>
        <p className="auth-desc">
          A self-hosted deployment platform: Git-driven builds, real Docker containers,
          health-aware routing and measured resource usage.
        </p>

        <h2 className="auth-title">
          {firstRun ? "Create the operator account" : mode === "login" ? "Sign in" : "Create an account"}
        </h2>
        {firstRun ? (
          <p className="hint auth-hint">
            This is a fresh instance. The first account is the instance administrator and can open
            registration in <span className="mono">DOCKYARD_ALLOW_REGISTRATION</span>.
          </p>
        ) : null}
        <form
          className="auth-form"
          onSubmit={(e) => {
            e.preventDefault();
            setError(null);
            if (mode === "login") login.mutate();
            else register.mutate();
          }}
        >
          <Field label="Email" htmlFor="auth-email" required>
            <input id="auth-email" type="email" autoComplete="email" required value={email}
              onChange={(e) => setEmail(e.target.value)} />
          </Field>
          {mode === "register" ? (
            <>
              <Field label="Username" htmlFor="auth-username" required hint="3–39 characters: a–z, 0–9, dot, underscore, hyphen.">
                <input id="auth-username" autoComplete="username" required value={username}
                  onChange={(e) => setUsername(e.target.value)} />
              </Field>
              <Field label="Display name" htmlFor="auth-display">
                <input id="auth-display" autoComplete="name" value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)} />
              </Field>
            </>
          ) : null}
          <Field
            label="Password"
            htmlFor="auth-password"
            required
            hint={mode === "register" ? "At least 12 characters. Hashed with Argon2id." : undefined}
          >
            <input id="auth-password" type="password" autoComplete={mode === "login" ? "current-password" : "new-password"}
              required value={password} onChange={(e) => setPassword(e.target.value)} />
          </Field>
          {error ? <ErrorNote error={error} /> : null}
          <Button type="submit" variant="primary" loading={busy} className="btn-block">
            {firstRun ? "Create account" : mode === "login" ? "Sign in" : "Create account"}
          </Button>
        </form>
        {!firstRun && meta?.registration_open ? (
          <p className="auth-switch">
            {mode === "login" ? (
              <>No account? <button className="linkish" onClick={() => { setMode("register"); setError(null); }}>Register</button></>
            ) : (
              <>Already registered? <button className="linkish" onClick={() => { setMode("login"); setError(null); }}>Sign in</button></>
            )}
          </p>
        ) : null}
        <dl className="auth-facts">
          <div><dt>Runtime</dt><dd>Docker Engine + BuildKit</dd></div>
          <div><dt>Data</dt><dd>PostgreSQL, local to this host</dd></div>
          <div><dt>Version</dt><dd className="mono">{meta?.version ?? "…"}</dd></div>
        </dl>
      </div>
      <div className="auth-aside" aria-hidden="true">
        <div className="auth-grid">
          <p className="auth-quote">
            “Deployments are state machines, not scripts.”
          </p>
          <ul className="auth-list">
            <li>Immutable deployment records</li>
            <li>Health-checked traffic switching</li>
            <li>Reconciliation against the Docker engine</li>
            <li>Every metric sampled, never synthesised</li>
          </ul>
        </div>
      </div>
    </main>
  );
}
