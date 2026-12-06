import { useEffect, useMemo, useRef, useState } from "react";
import type { LogLine } from "./types";
import { Button } from "./ui";

export function LogView({ deploymentId, type }: { deploymentId: string; type: "build" | "runtime" }) {
  const [lines, setLines] = useState<LogLine[]>([]);
  const [search, setSearch] = useState("");
  const [paused, setPaused] = useState(false);
  const [connected, setConnected] = useState(false);
  const [error, setError] = useState("");
  const preRef = useRef<HTMLPreElement>(null);
  const pausedRef = useRef(false);
  pausedRef.current = paused;

  useEffect(() => {
    setLines([]);
    setError("");
    const source = new EventSource(
      `/api/deployments/${encodeURIComponent(deploymentId)}/logs/stream?type=${type}&after=0`,
    );
    source.onopen = () => { setConnected(true); setError(""); };
    source.onerror = () => {
      setConnected(false);
      setError("Stream disconnected. EventSource retries automatically; reconnect resumes after the last log id.");
    };
    const handler = (event: MessageEvent) => {
      try {
        const line = JSON.parse(event.data) as LogLine;
        setLines((current) => {
          const next = current.length >= 5000 ? current.slice(current.length - 4500) : current;
          return [...next, line];
        });
      } catch {
        // Ignore malformed frames; the server only sends JSON.
      }
    };
    source.addEventListener("log", handler as EventListener);
    return () => {
      source.removeEventListener("log", handler as EventListener);
      source.close();
      setConnected(false);
    };
  }, [deploymentId, type]);

  useEffect(() => {
    if (paused) return;
    const node = preRef.current;
    if (node) node.scrollTop = node.scrollHeight;
  }, [lines, paused]);

  const filtered = useMemo(() => {
    if (!search.trim()) return lines;
    const needle = search.toLowerCase();
    return lines.filter((l) => l.line.toLowerCase().includes(needle));
  }, [lines, search]);

  return (
    <div className="logs">
      <div className="logs-toolbar">
        <span className={`dot ${connected ? "dot-on" : "dot-off"}`} aria-hidden="true" />
        <span className="logs-status" role="status">
          {connected ? "Live stream connected" : "Live stream disconnected"}
        </span>
        <span className="logs-count">{filtered.length} {filtered.length === 1 ? "line" : "lines"}</span>
        <label className="logs-search">
          <span className="sr-only">Filter log lines</span>
          <input
            type="search"
            placeholder="Filter lines"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </label>
        <Button variant="ghost" className="btn-xs" onClick={() => setPaused((p) => !p)} aria-pressed={paused}>
          {paused ? "Resume autoscroll" : "Pause autoscroll"}
        </Button>
        <a className="btn btn-ghost btn-xs" href={`/api/deployments/${deploymentId}/logs?type=${type}&format=text&limit=2000`}>
          Download
        </a>
      </div>
      {error ? <p className="logs-error" role="alert">{error}</p> : null}
      <pre className="logpane" ref={preRef} tabIndex={0} aria-label={`${type} logs`}>
        {filtered.length === 0 ? (
          <span className="log-empty">
            {lines.length === 0 ? "Waiting for log output…" : "No lines match the filter."}
          </span>
        ) : (
          filtered.map((l) => (
            <div className={`logline ${l.stream === "stderr" ? "logline-err" : ""}`} key={`${l.id}`}>
              <span className="log-ts">{new Date(l.ts).toLocaleTimeString([], { hour12: false })}</span>
              <span className="log-stream">{l.stream}</span>
              <span className="log-text">{l.line}</span>
            </div>
          ))
        )}
      </pre>
      <p className="logs-note">
        Lines are read from PostgreSQL by increasing id. Build output comes from the Docker BuildKit process;
        runtime output comes from the container log stream. Events older than 7 days are pruned.
      </p>
    </div>
  );
}
