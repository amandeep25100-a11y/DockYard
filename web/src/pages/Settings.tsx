import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import type { Meta, Session } from "../types";
import { Button, Card, ErrorNote, Field, Modal, Note, PageHeader, Tag, useToast } from "../ui";

export function SettingsPage({ session, meta }: { session: Session; meta: Meta | undefined }) {
  const qc = useQueryClient();
  const toast = useToast();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [error, setError] = useState<unknown>(null);
  const system = useQuery({ queryKey: ["system-info"], queryFn: api.systemInfo });

  const changePassword = useMutation({
    mutationFn: () => api.changePassword(current, next),
    onSuccess: () => {
      toast("Password changed. Other sessions were revoked.", "ok");
      setCurrent("");
      setNext("");
    },
    onError: (e) => setError(e),
  });

  return (
    <>
      <PageHeader title="Settings" subtitle="Account, integrations and instance information." />
      <div className="two-col">
        <Card title="Account">
          <dl className="kv">
            <div><dt>Email</dt><dd>{session.user.email}</dd></div>
            <div><dt>Username</dt><dd className="mono">{session.user.username}</dd></div>
            <div><dt>Display name</dt><dd>{session.user.display_name}</dd></div>
            <div><dt>Role</dt><dd>{session.user.is_admin ? <Tag tone="ok">instance administrator</Tag> : <Tag>member</Tag>}</dd></div>
            <div><dt>Workspace</dt><dd>{session.org?.name} <span className="mono muted">({session.org?.role})</span></dd></div>
          </dl>
        </Card>

        <Card title="Change password" subtitle="Argon2id · changing it revokes every other session">
          <form className="form" onSubmit={(e) => { e.preventDefault(); setError(null); changePassword.mutate(); }}>
            <Field label="Current password" htmlFor="pw-current" required>
              <input id="pw-current" type="password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} />
            </Field>
            <Field label="New password" htmlFor="pw-new" required hint="At least 12 characters.">
              <input id="pw-new" type="password" autoComplete="new-password" value={next} onChange={(e) => setNext(e.target.value)} />
            </Field>
            {error ? <ErrorNote error={error} /> : null}
            <Button type="submit" variant="primary" loading={changePassword.isPending}>Update password</Button>
          </form>
        </Card>
      </div>

      <Card title="GitHub integration" subtitle="Optional. Without credentials, GitHub features report 'not configured'.">
        {meta?.github_configured ? (
          <>
            <p>
              Connect a GitHub account to list repositories and install a webhook for automatic deployments.
              Dockyard stores the access token encrypted with the instance key.
            </p>
            <a className="btn btn-primary" href={session.org ? api.githubStartURL(session.org.id) : "#"}>Connect GitHub</a>
            {meta.webhooks_configured ? (
              <Note tone="info">
                Webhook endpoint: <span className="mono">/api/webhooks/github</span>. Signature verification and
                delivery replay protection are enabled.
              </Note>
            ) : (
              <Note tone="warn">
                <span className="mono">GITHUB_WEBHOOK_SECRET</span> is not set, so webhook deliveries are rejected with 503.
                Set it to enable automatic deployments.
              </Note>
            )}
          </>
        ) : (
          <Note tone="warn">
            Unavailable — not configured. Set <span className="mono">GITHUB_CLIENT_ID</span> and{" "}
            <span className="mono">GITHUB_CLIENT_SECRET</span>, then restart the API. Git URL projects work without GitHub.
          </Note>
        )}
      </Card>

      <div className="two-col">
        <Card title="Instance" subtitle={system.data ? "Reported by the running API process" : undefined}>
          <dl className="kv">
            <div><dt>Version</dt><dd className="mono">{meta?.version ?? "—"}</dd></div>
            <div><dt>Public host</dt><dd className="mono">{meta?.public_host}:{meta?.proxy_port}</dd></div>
            <div><dt>Local-only domain</dt><dd>{meta?.local_only_domain ? "yes (*.localhost)" : "no"}</dd></div>
            <div><dt>TLS</dt><dd>{meta?.tls ? "enabled" : "not configured (plain HTTP behind your terminator)"}</dd></div>
            <div><dt>Registration</dt><dd>{meta?.registration_open ? "open" : "closed after the first account"}</dd></div>
            {system.data ? <div><dt>DB connections</dt><dd className="mono">{JSON.stringify(system.data.database)}</dd></div> : null}
          </dl>
        </Card>
        <DangerZone session={session} />
      </div>
    </>
  );
}

function DangerZone({ session }: { session: Session }) {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState<unknown>(null);
  const del = useMutation({
    mutationFn: () => api.deleteAccount(password, confirm),
    onSuccess: () => {
      qc.clear();
      window.location.hash = "#/";
      window.location.reload();
    },
    onError: (e) => setError(e),
  });
  return (
    <Card title="Delete account" subtitle="Data deletion with confirmation">
      <p>
        Account deletion removes this user, all sessions and any workspace owned solely by this account,
        together with its projects, deployments, logs and metrics through database cascades.
      </p>
      <p className="hint">
        Database backups are not rewritten; they expire according to the operator's backup policy. Container
        removal is performed by the worker during reconciliation.
      </p>
      <Button variant="danger" onClick={() => setOpen(true)}>Delete my account</Button>
      <Modal
        open={open}
        title="Delete account"
        description={`This permanently deletes ${session.user.email}. Type DELETE and confirm your password.`}
        onClose={() => setOpen(false)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
            <Button variant="danger" loading={del.isPending} onClick={() => { setError(null); del.mutate(); }}>
              Delete account
            </Button>
          </>
        }
      >
        <form className="form">
          <Field label="Password" htmlFor="del-password" required>
            <input id="del-password" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
          </Field>
          <Field label="Type DELETE" htmlFor="del-confirm" required>
            <input id="del-confirm" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </Field>
          {error ? <ErrorNote error={error} /> : null}
        </form>
      </Modal>
    </Card>
  );
}
