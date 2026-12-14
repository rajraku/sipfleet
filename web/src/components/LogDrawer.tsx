import { useEffect, useMemo, useRef, useState } from "react";
import { api } from "../api";
import { time } from "../format";
import type { LogEntry, Phone } from "../types";

type Kinds = { sip: boolean; event: boolean; rtp: boolean };

function label(e: LogEntry): string {
  if (e.kind === "sip") return e.start ?? "";
  if (e.kind === "rtp" && e.rtp)
    return `RTP ${e.rtp.codec ?? ""} sent ${e.rtp.sent}, got ${e.rtp.received}, lost ${e.rtp.lost}, jitter ${e.rtp.jitter_ms.toFixed(1)} ms`;
  return e.text ?? "";
}

function short(e: LogEntry): string {
  if (e.method) return e.method;
  if (e.status) return (e.start ?? "").replace(/^SIP\/2\.0\s+/, "");
  return e.start ?? "";
}

export function LogDrawer({ phone, onClose }: { phone: Phone; onClose: () => void }) {
  const [entries, setEntries] = useState<LogEntry[]>([]);
  const [view, setView] = useState<"list" | "ladder">("list");
  const [kinds, setKinds] = useState<Kinds>({ sip: true, event: true, rtp: true });
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState<number | null>(null);
  const [follow, setFollow] = useState(true);
  const last = useRef(0);
  const bottom = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let stop = false;
    last.current = 0;
    setEntries([]);
    const poll = async () => {
      try {
        const more = await api<LogEntry[]>("GET", `/phones/${phone.id}/log?after=${last.current}`);
        if (stop) return;
        if (more.length) {
          last.current = more[more.length - 1].seq;
          setEntries((es) => [...es, ...more].slice(-5000));
        }
      } catch {
        /* the next poll tries again */
      }
      if (!stop) timer = setTimeout(poll, 1000);
    };
    let timer = setTimeout(poll, 0);
    return () => {
      stop = true;
      clearTimeout(timer);
    };
  }, [phone.id]);

  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return entries.filter(
      (e) => kinds[e.kind] && (!q || `${label(e)} ${e.raw ?? ""} ${e.call_id ?? ""}`.toLowerCase().includes(q)),
    );
  }, [entries, kinds, query]);

  useEffect(() => {
    if (follow) bottom.current?.scrollIntoView({ block: "end" });
  }, [shown.length, follow, view]);

  const clear = async () => {
    await api("DELETE", `/phones/${phone.id}/log`);
    setEntries([]);
  };

  const toggle = (k: keyof Kinds) => setKinds({ ...kinds, [k]: !kinds[k] });
  const remote = shown.find((e) => e.remote)?.remote ?? "server";

  return (
    <aside className="drawer" aria-label={`Log for ${phone.username}`}>
      <header>
        <h2>Log: {phone.username}</h2>
        <button className="link" onClick={onClose} aria-label="Close log">
          Close
        </button>
      </header>
      <div className="toolbar">
        <div className="seg">
          <button className={view === "list" ? "on" : ""} onClick={() => setView("list")}>
            List
          </button>
          <button className={view === "ladder" ? "on" : ""} onClick={() => setView("ladder")}>
            Ladder
          </button>
        </div>
        {(["sip", "event", "rtp"] as const).map((k) => (
          <label key={k} className="check">
            <input type="checkbox" checked={kinds[k]} onChange={() => toggle(k)} />
            {k === "sip" ? "SIP" : k === "event" ? "Events" : "RTP"}
          </label>
        ))}
        <input className="search" placeholder="Search" value={query} onChange={(e) => setQuery(e.target.value)} />
        <label className="check">
          <input type="checkbox" checked={follow} onChange={(e) => setFollow(e.target.checked)} />
          Follow
        </label>
      </div>
      <div className="toolbar">
        <a href={`/api/v1/phones/${phone.id}/log?format=text`}>Export text</a>
        <a href={`/api/v1/phones/${phone.id}/log?format=jsonl`}>Export JSON lines</a>
        <button className="link danger" onClick={clear}>
          Clear
        </button>
        <span className="muted small">{shown.length} of {entries.length} entries</span>
      </div>

      <div className="log">
        {view === "ladder" && (
          <div className="ladder-head">
            <span>{phone.username} (SipFleet)</span>
            <span>{remote}</span>
          </div>
        )}
        {shown.map((e) =>
          view === "list" ? (
            <div key={e.seq} className={`entry kind-${e.kind}`}>
              <button className="row" onClick={() => setOpen(open === e.seq ? null : e.seq)} disabled={!e.raw}>
                <span className="t">{time(e.at)}</span>
                <span className="dir">{e.dir === "out" ? "→" : e.dir === "in" ? "←" : "•"}</span>
                <span className="what">{label(e)}</span>
              </button>
              {open === e.seq && e.raw && <pre>{e.raw}</pre>}
            </div>
          ) : (
            <div key={e.seq} className={`ladder-row kind-${e.kind}`}>
              <span className="t">{time(e.at)}</span>
              {e.kind === "sip" ? (
                <button className={`arrow ${e.dir}`} onClick={() => setOpen(open === e.seq ? null : e.seq)}>
                  <span>{short(e)}</span>
                </button>
              ) : (
                <span className="note">{label(e)}</span>
              )}
              {open === e.seq && e.raw && <pre>{e.raw}</pre>}
            </div>
          ),
        )}
        <div ref={bottom} />
      </div>
    </aside>
  );
}
