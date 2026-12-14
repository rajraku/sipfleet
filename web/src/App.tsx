import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError } from "./api";
import { AudioEngine, microphones } from "./audio";
import { ChangePassword, Login } from "./components/Login";
import { LogDrawer } from "./components/LogDrawer";
import { PhoneCard, LISTEN_OFF, type ListenState } from "./components/PhoneCard";
import { PhoneDialog, PjsipDialog, ServersDialog } from "./components/Dialogs";
import { Live } from "./live";
import { startMeters } from "./meters";
import type { Phone, State } from "./types";

type Auth = "checking" | "out" | "change" | "in";
type Open = { id: number; what: "log" | "pjsip" | "edit" } | { what: "add" | "servers" } | null;

export function App() {
  const [auth, setAuth] = useState<Auth>("checking");
  useEffect(() => {
    api<{ must_change: boolean }>("GET", "/auth/me").then(
      (me) => setAuth(me.must_change ? "change" : "in"),
      () => setAuth("out"),
    );
  }, []);
  if (auth === "checking") return null;
  if (auth === "out") return <Login onDone={(must) => setAuth(must ? "change" : "in")} />;
  if (auth === "change") return <ChangePassword onDone={() => setAuth("in")} />;
  return <Grid onSignedOut={() => setAuth("out")} />;
}

function Grid({ onSignedOut }: { onSignedOut: () => void }) {
  const [state, setState] = useState<State | null>(null);
  const [error, setError] = useState("");
  const [connected, setConnected] = useState(true);
  const [selected, setSelected] = useState<Set<number>>(new Set());
  const [listen, setListen] = useState<Map<number, ListenState>>(new Map());
  const [talking, setTalking] = useState<number[]>([]);
  const [open, setOpen] = useState<Open>(null);
  const [filter, setFilter] = useState("");
  const [mics, setMics] = useState<MediaDeviceInfo[]>([]);
  const [mic, setMic] = useState(() => localStorage.getItem("sipfleet.mic") ?? "");
  const [bulkTarget, setBulkTarget] = useState("");
  const [now, setNow] = useState(Date.now());
  const live = useMemo(() => new Live(), []);
  const audio = useMemo(() => new AudioEngine(), []);
  const talkingRef = useRef<number[]>([]);

  const load = useCallback(async () => {
    try {
      setState(await api<State>("GET", "/state"));
      setError("");
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) onSignedOut();
      else setError((e as Error).message);
    }
  }, [onSignedOut]);

  useEffect(() => {
    load();
    live.onReload = load;
    live.onConnected = (up) => {
      setConnected(up);
      if (up) load();
    };
    live.onStatus = (s, n) =>
      setState((st) =>
        st && { ...st, phones: st.phones.map((p) => (p.id === s.id ? { ...p, status: s, log_entries: n } : p)) },
      );
    live.onAudio = (samples) => audio.frame(samples);
    audio.onMicFrame = (frame) => {
      if (talkingRef.current.length) live.mic(frame);
    };
    live.connect();
    const stopMeters = startMeters(live);
    const tick = setInterval(() => setNow(Date.now()), 1000);
    return () => {
      live.close();
      stopMeters();
      clearInterval(tick);
      audio.closeMic();
    };
  }, [live, audio, load]);

  const phones = useMemo(() => {
    const q = filter.trim().toLowerCase();
    return (state?.phones ?? []).filter(
      (p) => !q || p.username.toLowerCase().includes(q) || p.display_name.toLowerCase().includes(q),
    );
  }, [state, filter]);
  const serverName = useMemo(() => new Map(state?.servers.map((s) => [s.id, s.name])), [state]);

  const action = useCallback(async (id: number, what: string, body?: unknown) => {
    try {
      await api("POST", `/phones/${id}/${what}`, body ?? {});
    } catch (e) {
      setError(`${what}: ${(e as Error).message}`);
    }
  }, []);

  const onListen = useCallback(
    async (id: number, l: ListenState) => {
      setListen((m) => new Map(m).set(id, l));
      if (l.on) await audio.start();
      live.listen(id, l.on, l.volume, l.mute, l.solo);
    },
    [audio, live],
  );

  const talk = useCallback(
    async (ids: number[], on: boolean) => {
      if (on) {
        if (!window.isSecureContext) {
          setError("Push-to-talk needs HTTPS or localhost. See docs/https.md.");
          return;
        }
        try {
          await audio.openMic(mic);
          if (!mics.length) setMics(await microphones());
        } catch (e) {
          setError(`Microphone: ${(e as Error).message}`);
          return;
        }
        talkingRef.current = ids;
        setTalking(ids);
        live.ptt(ids, true);
      } else if (talkingRef.current.length) {
        live.ptt(talkingRef.current, false);
        talkingRef.current = [];
        setTalking([]);
      }
    },
    [audio, live, mic, mics.length],
  );
  const onTalk = useCallback((id: number, on: boolean) => talk([id], on), [talk]);

  // Space talks to every selected phone that is in a call.
  useEffect(() => {
    const typing = (t: EventTarget | null) =>
      t instanceof HTMLElement && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT", "BUTTON"].includes(t.tagName));
    const down = (e: KeyboardEvent) => {
      if (e.code !== "Space" || e.repeat || typing(e.target)) return;
      const ids = (state?.phones ?? [])
        .filter((p) => selected.has(p.id) && p.status.call.state === "active")
        .map((p) => p.id);
      if (!ids.length) return;
      e.preventDefault();
      talk(ids, true);
    };
    const up = (e: KeyboardEvent) => {
      if (e.code === "Space" && talkingRef.current.length) {
        e.preventDefault();
        talk([], false);
      }
    };
    window.addEventListener("keydown", down);
    window.addEventListener("keyup", up);
    window.addEventListener("blur", () => talk([], false));
    return () => {
      window.removeEventListener("keydown", down);
      window.removeEventListener("keyup", up);
    };
  }, [state, selected, talk]);

  const onSelect = useCallback(
    (id: number, on: boolean) =>
      setSelected((s) => {
        const n = new Set(s);
        if (on) n.add(id);
        else n.delete(id);
        return n;
      }),
    [],
  );
  const onOpen = useCallback((id: number, what: "log" | "pjsip" | "edit") => setOpen({ id, what }), []);

  const bulk = async (what: "dial" | "hangup" | "listen") => {
    const ids = [...selected];
    if (what === "listen") {
      const on = ids.some((id) => !listen.get(id)?.on);
      for (const id of ids) await onListen(id, { ...(listen.get(id) ?? LISTEN_OFF), on });
      return;
    }
    await Promise.all(ids.map((id) => action(id, what, what === "dial" ? { target: bulkTarget } : undefined)));
  };

  const signOut = async () => {
    await api("POST", "/auth/logout").catch(() => {});
    onSignedOut();
  };

  const counts = useMemo(() => {
    const ps = state?.phones ?? [];
    return {
      reg: ps.filter((p) => p.status.reg === "registered").length,
      calls: ps.filter((p) => p.status.call.state !== "idle").length,
    };
  }, [state]);

  const openPhone: Phone | undefined =
    open && "id" in open ? state?.phones.find((p) => p.id === open.id) : undefined;

  return (
    <div className="app">
      {!window.isSecureContext && (
        <div className="banner">
          Push-to-talk and speaker choice need HTTPS or localhost. You can still watch and listen.{" "}
          <a href="https://github.com/rajraku/sipfleet/blob/main/docs/https.md" target="_blank" rel="noreferrer">
            How to open SipFleet over HTTPS
          </a>
        </div>
      )}
      {!connected && <div className="banner warn">Lost the live connection to SipFleet. Trying again…</div>}
      <header className="top">
        <h1>SipFleet</h1>
        <span className="muted small">
          {state?.phones.length ?? 0} phones · {counts.reg} registered · {counts.calls} in calls · SIP {state?.sip}
          {state?.lab && ` · Lab ${state.lab}`}
        </span>
        <div className="spacer" />
        <input className="search" placeholder="Find a phone" value={filter} onChange={(e) => setFilter(e.target.value)} />
        <button className="primary" onClick={() => setOpen({ what: "add" })}>
          Add phones
        </button>
        <button onClick={() => setOpen({ what: "servers" })}>Servers</button>
        <a className="button" href="/api/v1/pjsip?reveal=1">
          Download pjsip.conf
        </a>
        <select
          value={mic}
          onFocus={async () => setMics(await microphones())}
          onChange={(e) => {
            setMic(e.target.value);
            localStorage.setItem("sipfleet.mic", e.target.value);
            audio.closeMic();
          }}
          aria-label="Microphone for push-to-talk"
        >
          <option value="">Default microphone</option>
          {mics
            .filter((m) => m.deviceId && m.deviceId !== "default")
            .map((m, i) => (
              <option key={m.deviceId} value={m.deviceId}>
                {m.label || `Microphone ${i + 1}`}
              </option>
            ))}
        </select>
        <button className="link" onClick={signOut}>
          Sign out {state?.user}
        </button>
      </header>

      {selected.size > 0 && (
        <div className="bulk">
          <strong>{selected.size} selected</strong>
          <input value={bulkTarget} onChange={(e) => setBulkTarget(e.target.value)} placeholder="Number" aria-label="Number for selected phones" />
          <button disabled={!bulkTarget.trim()} onClick={() => bulk("dial")}>
            Call
          </button>
          <button onClick={() => bulk("hangup")}>Hang up</button>
          <button onClick={() => bulk("listen")}>Listen</button>
          <span className="muted small">Hold Space to talk to the selected phones that are in a call.</span>
          <button className="link" onClick={() => setSelected(new Set(phones.map((p) => p.id)))}>
            Select all shown
          </button>
          <button className="link" onClick={() => setSelected(new Set())}>
            Clear
          </button>
        </div>
      )}

      {error && (
        <p className="error banner-error" onClick={() => setError("")}>
          {error} <span className="muted">(click to hide)</span>
        </p>
      )}

      <main className="grid">
        {phones.map((p) => (
          <PhoneCard
            key={p.id}
            phone={p}
            server={serverName.get(p.server_id) ?? ""}
            selected={selected.has(p.id)}
            listen={listen.get(p.id) ?? LISTEN_OFF}
            talking={talking.includes(p.id)}
            now={p.status.call.state === "active" ? now : 0}
            onSelect={onSelect}
            onListen={onListen}
            onTalk={onTalk}
            onAction={action}
            onOpen={onOpen}
          />
        ))}
        {state && !state.phones.length && <p className="muted">No phones yet. Add some to start.</p>}
      </main>

      {open?.what === "log" && openPhone && <LogDrawer phone={openPhone} onClose={() => setOpen(null)} />}
      {open?.what === "pjsip" && openPhone && <PjsipDialog phone={openPhone} onClose={() => setOpen(null)} />}
      {open?.what === "edit" && openPhone && state && (
        <PhoneDialog phone={openPhone} servers={state.servers} onClose={() => setOpen(null)} />
      )}
      {open?.what === "add" && state && <PhoneDialog servers={state.servers} onClose={() => setOpen(null)} />}
      {open?.what === "servers" && state && <ServersDialog servers={state.servers} onClose={() => setOpen(null)} />}
    </div>
  );
}
