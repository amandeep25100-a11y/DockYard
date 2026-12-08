import {
  createContext, useCallback, useContext, useEffect, useId, useRef, useState,
  type ButtonHTMLAttributes, type ReactNode,
} from "react";

// ---------- buttons ----------

type ButtonProps = ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: "primary" | "secondary" | "ghost" | "danger";
  loading?: boolean;
};

export function Button({ variant = "secondary", loading, className = "", children, ...rest }: ButtonProps) {
  return (
    <button
      className={`btn btn-${variant} ${className}`.trim()}
      {...rest}
      disabled={rest.disabled || loading}
      aria-busy={loading || undefined}
    >
      {loading ? <span className="spinner" aria-hidden="true" /> : null}
      {children}
    </button>
  );
}

// ---------- state badge ----------

const STATE_TONE: Record<string, string> = {
  RUNNING: "ok",
  HEALTH_CHECKING: "busy",
  DEPLOYING: "busy",
  STARTING: "busy",
  BUILDING: "busy",
  CLONING: "busy",
  INSPECTING: "busy",
  PREFLIGHT: "busy",
  VERIFYING_IMAGE: "busy",
  DIAGNOSING: "warn",
  REMEDIATION_PLANNED: "warn",
  REMEDIATING: "warn",
  QUEUED: "idle",
  IMAGE_READY: "idle",
  FAILED: "bad",
  CANCELLED: "muted",
  SUPERSEDED: "muted",
  STOPPED: "muted",
  ROLLING_BACK: "busy",
};

export function StateBadge({ state }: { state: string }) {
  const tone = STATE_TONE[state] ?? "idle";
  return (
    <span className={`badge tone-${tone}`} title={`Deployment state: ${state}`}>
      <span className="badge-dot" aria-hidden="true" />
      <span className="mono">{state.replace(/_/g, " ")}</span>
    </span>
  );
}

export function Tag({ children, tone = "muted" }: { children: ReactNode; tone?: string }) {
  return <span className={`tag tone-${tone}`}>{children}</span>;
}

// ---------- layout ----------

export function Card({
  title, subtitle, actions, children, className = "", id,
}: {
  title?: ReactNode;
  subtitle?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
  id?: string;
}) {
  return (
    <section className={`card ${className}`.trim()} id={id}>
      {(title || actions) && (
        <header className="card-head">
          <div>
            {title ? <h2 className="card-title">{title}</h2> : null}
            {subtitle ? <p className="card-sub">{subtitle}</p> : null}
          </div>
          {actions ? <div className="card-actions">{actions}</div> : null}
        </header>
      )}
      {children}
    </section>
  );
}

export function PageHeader({ title, subtitle, actions }: { title: string; subtitle?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="page-head">
      <div>
        <h1 className="page-title">{title}</h1>
        {subtitle ? <p className="page-sub">{subtitle}</p> : null}
      </div>
      {actions ? <div className="page-actions">{actions}</div> : null}
    </div>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>;
}

export function ErrorNote({ error }: { error: unknown }) {
  const message = error instanceof Error ? error.message : String(error);
  return (
    <div className="note note-bad" role="alert">
      {message}
    </div>
  );
}

export function Note({ tone = "info", children }: { tone?: "info" | "warn" | "bad"; children: ReactNode }) {
  return <div className={`note note-${tone}`}>{children}</div>;
}

export function Unavailable({ children }: { children: ReactNode }) {
  return <span className="unavailable">{children}</span>;
}

// ---------- fields ----------

export function Field({
  label, hint, children, htmlFor, required,
}: { label: string; hint?: ReactNode; children: ReactNode; htmlFor: string; required?: boolean }) {
  return (
    <div className="field">
      <label htmlFor={htmlFor}>
        {label} {required ? <span className="req" aria-hidden="true">*</span> : null}
      </label>
      {children}
      {hint ? <p className="hint">{hint}</p> : null}
    </div>
  );
}

// ---------- modal ----------

export function Modal({
  open, title, description, onClose, children, footer,
}: {
  open: boolean;
  title: string;
  description?: ReactNode;
  onClose: () => void;
  children?: ReactNode;
  footer?: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const descId = useId();

  useEffect(() => {
    if (!open) return;
    const previous = document.activeElement as HTMLElement | null;
    const node = ref.current;
    const focusable = node?.querySelectorAll<HTMLElement>(
      'button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])',
    );
    focusable?.[0]?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.stopPropagation();
        onClose();
      }
      if (event.key === "Tab" && focusable && focusable.length > 0) {
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (event.shiftKey && document.activeElement === first) {
          event.preventDefault();
          last.focus();
        } else if (!event.shiftKey && document.activeElement === last) {
          event.preventDefault();
          first.focus();
        }
      }
    };
    document.addEventListener("keydown", onKey);
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.removeEventListener("keydown", onKey);
      document.body.style.overflow = overflow;
      previous?.focus();
    };
  }, [open, onClose]);

  if (!open) return null;
  return (
    <div className="overlay" onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div className="modal" role="dialog" aria-modal="true" aria-labelledby={titleId}
        aria-describedby={description ? descId : undefined} ref={ref}>
        <header className="modal-head">
          <h2 id={titleId}>{title}</h2>
          <button className="icon-btn" onClick={onClose} aria-label="Close dialog">×</button>
        </header>
        {description ? <p id={descId} className="modal-desc">{description}</p> : null}
        <div className="modal-body">{children}</div>
        {footer ? <footer className="modal-foot">{footer}</footer> : null}
      </div>
    </div>
  );
}

// ---------- toasts ----------

type Toast = { id: number; message: string; tone: "ok" | "bad" | "info" };
const ToastContext = createContext<(message: string, tone?: Toast["tone"]) => void>(() => {});

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const push = useCallback((message: string, tone: Toast["tone"] = "info") => {
    const id = Date.now() + Math.random();
    setToasts((list) => [...list, { id, message, tone }]);
    window.setTimeout(() => setToasts((list) => list.filter((t) => t.id !== id)), 5200);
  }, []);
  return (
    <ToastContext.Provider value={push}>
      {children}
      <div className="toasts" aria-live="polite" aria-atomic="false">
        {toasts.map((t) => (
          <div key={t.id} className={`toast toast-${t.tone}`}>{t.message}</div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast() {
  return useContext(ToastContext);
}

// ---------- confirm ----------

export function ConfirmButton({
  label, title, body, confirmLabel = "Confirm", onConfirm, variant = "danger", disabled,
}: {
  label: ReactNode;
  title: string;
  body: ReactNode;
  confirmLabel?: string;
  onConfirm: () => Promise<void> | void;
  variant?: "danger" | "secondary" | "primary";
  disabled?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const toast = useToast();
  return (
    <>
      <Button variant={variant} onClick={() => setOpen(true)} disabled={disabled}>{label}</Button>
      <Modal
        open={open}
        title={title}
        onClose={() => { if (!busy) setOpen(false); }}
        footer={
          <>
            <Button variant="ghost" onClick={() => setOpen(false)} disabled={busy}>Cancel</Button>
            <Button
              variant="danger"
              loading={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  await onConfirm();
                  setOpen(false);
                  toast("Request accepted.", "ok");
                } catch (err) {
                  toast(err instanceof Error ? err.message : "Request failed", "bad");
                } finally {
                  setBusy(false);
                }
              }}
            >
              {confirmLabel}
            </Button>
          </>
        }
      >
        <p className="confirm-body">{body}</p>
      </Modal>
    </>
  );
}

// ---------- copy ----------

export function CopyButton({ value, label = "Copy" }: { value: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <Button
      variant="ghost"
      className="btn-xs"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1500);
        } catch {
          setCopied(false);
        }
      }}
      aria-label={`${label}: ${value}`}
    >
      {copied ? "Copied" : label}
    </Button>
  );
}

// ---------- charts (real values only) ----------

export function Sparkline({
  values, label, height = 46, format,
}: { values: number[]; label: string; height?: number; format?: (n: number) => string }) {
  const points = values.filter((v) => Number.isFinite(v));
  if (points.length < 2) {
    return <div className="spark-empty">Not enough samples yet</div>;
  }
  const min = Math.min(...points);
  const max = Math.max(...points);
  const span = max - min || 1;
  const width = 260;
  const coords = points.map((v, i) => {
    const x = (i / (points.length - 1)) * width;
    const y = height - 4 - ((v - min) / span) * (height - 8);
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  const fmt = format ?? ((n: number) => n.toFixed(2));
  return (
    <figure className="spark" aria-label={`${label}: ${points.length} samples, min ${fmt(min)}, max ${fmt(max)}, latest ${fmt(points[points.length - 1])}`}>
      <svg viewBox={`0 0 ${width} ${height}`} width="100%" height={height} role="img" aria-hidden="true" focusable="false">
        <polyline className="spark-area" points={`0,${height} ${coords.join(" ")} ${width},${height}`} />
        <polyline className="spark-line" points={coords.join(" ")} fill="none" />
      </svg>
      <figcaption className="spark-cap">
        <span>{fmt(min)}</span>
        <span>{fmt(points[points.length - 1])} latest</span>
        <span>{fmt(max)}</span>
      </figcaption>
    </figure>
  );
}

export function TrafficBars({ points }: { points: { bucket: string; requests: number; errors: number }[] }) {
  if (points.length === 0) return <div className="spark-empty">No requests recorded in this window</div>;
  const max = Math.max(...points.map((p) => p.requests), 1);
  return (
    <figure className="bars" aria-label={`Requests per minute over ${points.length} buckets, peak ${max}`}>
      <div className="bars-plot">
        {points.map((p) => {
          const h = Math.max(2, (p.requests / max) * 100);
          const err = p.errors > 0 ? Math.max(2, (p.errors / max) * 100) : 0;
          return (
            <div key={p.bucket} className="bar-col"
              title={`${new Date(p.bucket).toLocaleTimeString()}: ${p.requests} requests, ${p.errors} errors`}>
              <div className="bar" style={{ height: `${h}%` }} />
              {err > 0 ? <div className="bar bar-err" style={{ height: `${err}%` }} /> : null}
            </div>
          );
        })}
      </div>
      <figcaption className="spark-cap">
        <span>{new Date(points[0].bucket).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
        <span>requests/min · peak {max}</span>
        <span>{new Date(points[points.length - 1].bucket).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
      </figcaption>
    </figure>
  );
}
