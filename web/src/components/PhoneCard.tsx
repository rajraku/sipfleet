import { memo, useState, type FormEvent } from "react";
import { since } from "../format";
import { registerMeter } from "../meters";
import type { Phone } from "../types";

export type ListenState = { on: boolean; volume: number; mute: boolean; solo: boolean };
export const LISTEN_OFF: ListenState = { on: false, volume: 1, mute: false, solo: false };

type Props = {
  phone: Phone;
  server: string;
  selected: boolean;
  listen: ListenState;
  talking: boolean;
  now: number;
  onSelect: (id: number, on: boolean) => void;
  onListen: (id: number, l: ListenState) => void;
  onTalk: (id: number, on: boolean) => void;
  onAction: (id: number, action: string, body?: unknown) => void;
  onOpen: (id: number, what: "log" | "pjsip" | "edit") => void;
};

const KEYS = "123456789*0#".split("");

function regLabel(p: Phone) {
  switch (p.status.reg) {
    case "registered":
      return "Registered";
    case "registering":
      return "Registering";
    case "failed":
      return "Not registered";
    default:
      return "Off";
  }
}

export const PhoneCard = memo(function PhoneCard(props: Props) {
  const { phone: p, listen } = props;
  const [target, setTarget] = useState("");
  const [keypad, setKeypad] = useState(false);
  const call = p.status.call;
  const inCall = call.state !== "idle";

  const dial = (e: FormEvent) => {
    e.preventDefault();
    if (target.trim()) props.onAction(p.id, "dial", { target: target.trim() });
  };
  const setListen = (change: Partial<ListenState>) => props.onListen(p.id, { ...listen, ...change });
  const talk = (on: boolean) => props.onTalk(p.id, on);

  return (
    <article className={`card call-${call.state}${props.selected ? " selected" : ""}${props.talking ? " talking" : ""}`}>
      <header>
        <input
          type="checkbox"
          checked={props.selected}
          onChange={(e) => props.onSelect(p.id, e.target.checked)}
          aria-label={`Select ${p.username}`}
        />
        <div className="title">
          <strong>{p.username}</strong>
          {p.display_name && <span className="muted"> {p.display_name}</span>}
          <div className="muted small">{props.server}</div>
        </div>
        <span className={`badge reg-${p.status.reg}`} title={p.status.reg_error || undefined}>
          {regLabel(p)}
        </span>
      </header>

      {p.status.reg === "failed" && p.status.reg_error && <p className="error small">{p.status.reg_error}</p>}

      <div className="call">
        <span className={`state state-${call.state}`}>{call.state === "idle" ? "Idle" : call.state}</span>
        {call.peer && <span className="peer">{call.direction === "in" ? "from " : "to "}{call.peer}</span>}
        {call.state === "active" && <span className="muted">{since(call.since, props.now)}</span>}
      </div>

      <canvas
        className="meter"
        width={256}
        height={48}
        ref={(c) => registerMeter(p.id, c)}
        aria-label="Audio level: heard above the line, sent below"
      />

      {call.state === "active" && (
        <div className="rtp small muted">
          {call.codec || call.rtp.codec} · sent {call.rtp.sent} · got {call.rtp.received} · lost {call.rtp.lost} · jitter{" "}
          {call.rtp.jitter_ms.toFixed(1)} ms
        </div>
      )}

      <div className="controls">
        {!inCall && (
          <form onSubmit={dial} className="dial">
            <input
              value={target}
              onChange={(e) => setTarget(e.target.value)}
              placeholder="Number"
              aria-label="Number to call"
              disabled={p.status.reg !== "registered"}
            />
            <button disabled={p.status.reg !== "registered" || !target.trim()}>Call</button>
          </form>
        )}
        {call.state === "incoming" && (
          <button className="primary" onClick={() => props.onAction(p.id, "answer")}>
            Answer
          </button>
        )}
        {inCall && (
          <button className="danger" onClick={() => props.onAction(p.id, "hangup")}>
            Hang up
          </button>
        )}
        {call.state === "active" && (
          <button onClick={() => setKeypad(!keypad)} aria-pressed={keypad}>
            Keypad
          </button>
        )}
      </div>

      {keypad && call.state === "active" && (
        <div className="keypad">
          {KEYS.map((k) => (
            <button key={k} onClick={() => props.onAction(p.id, "dtmf", { digits: k })}>
              {k}
            </button>
          ))}
        </div>
      )}

      <div className="audio">
        <button
          className={listen.on ? "on" : ""}
          aria-pressed={listen.on}
          onClick={() => setListen({ on: !listen.on })}
          title="Hear what this phone hears"
        >
          Listen
        </button>
        {listen.on && (
          <>
            <input
              type="range"
              min={0}
              max={2}
              step={0.05}
              value={listen.volume}
              onChange={(e) => setListen({ volume: Number(e.target.value) })}
              aria-label="Volume"
            />
            <button className={listen.mute ? "on" : ""} aria-pressed={listen.mute} onClick={() => setListen({ mute: !listen.mute })}>
              Mute
            </button>
            <button className={listen.solo ? "on" : ""} aria-pressed={listen.solo} onClick={() => setListen({ solo: !listen.solo })}>
              Solo
            </button>
          </>
        )}
        <button
          className={`talk${props.talking ? " on" : ""}`}
          disabled={call.state !== "active"}
          onPointerDown={(e) => {
            e.currentTarget.setPointerCapture(e.pointerId);
            talk(true);
          }}
          onPointerUp={() => talk(false)}
          onPointerCancel={() => talk(false)}
          onKeyDown={(e) => {
            if ((e.key === "Enter" || e.key === " ") && !e.repeat) talk(true);
          }}
          onKeyUp={(e) => {
            if (e.key === "Enter" || e.key === " ") talk(false);
          }}
          title="Hold to talk into this phone"
        >
          Hold to talk
        </button>
      </div>

      <footer>
        <button className="link" onClick={() => props.onOpen(p.id, "log")}>
          Log ({p.log_entries})
        </button>
        <button className="link" onClick={() => props.onOpen(p.id, "pjsip")}>
          pjsip.conf
        </button>
        <button className="link" onClick={() => props.onOpen(p.id, "edit")}>
          Edit
        </button>
        <button className="link" onClick={() => props.onAction(p.id, "register", { on: p.status.reg === "off" })}>
          {p.status.reg === "off" ? "Register" : "Unregister"}
        </button>
      </footer>
    </article>
  );
});
