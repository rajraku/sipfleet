import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { api } from "../api";
import { copy } from "../format";
import type { Created, Phone, Server } from "../types";

function Modal({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  useEffect(() => {
    const key = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [onClose]);
  return (
    <div className="backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal" role="dialog" aria-modal="true" aria-label={title}>
        <header>
          <h2>{title}</h2>
          <button className="link" onClick={onClose} aria-label="Close">
            Close
          </button>
        </header>
        {children}
      </div>
    </div>
  );
}

export function PjsipDialog({ phone, onClose }: { phone: Phone; onClose: () => void }) {
  const [text, setText] = useState("");
  const [reveal, setReveal] = useState(false);
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    api<string>("GET", `/phones/${phone.id}/pjsip${reveal ? "?reveal=1" : ""}`).then(setText, (e) => setText(String(e)));
  }, [phone.id, reveal]);
  return (
    <Modal title={`pjsip.conf for ${phone.username}`} onClose={onClose}>
      <p className="muted small">
        Paste this into your Asterisk pjsip.conf, or download every phone's block as one file to #include.
      </p>
      <pre className="conf">{text}</pre>
      <div className="row-actions">
        <label className="check">
          <input type="checkbox" checked={reveal} onChange={(e) => setReveal(e.target.checked)} />
          Show password
        </label>
        <button
          onClick={async () => {
            setCopied(await copy(text));
            setTimeout(() => setCopied(false), 1500);
          }}
        >
          {copied ? "Copied" : "Copy"}
        </button>
        <a href={`/api/v1/pjsip?server=${phone.server_id}&reveal=1`}>Download all for this server</a>
      </div>
    </Modal>
  );
}

type PhoneForm = {
  server_id: number;
  username: string;
  count: number;
  password: string;
  display_name: string;
  codecs: string[];
  expiry: number;
  nat: boolean;
  context: string;
  auto_answer: boolean;
  enabled: boolean;
};

export function PhoneDialog({
  phone,
  servers,
  onClose,
}: {
  phone?: Phone;
  servers: Server[];
  onClose: () => void;
}) {
  const [f, setF] = useState<PhoneForm>(() => ({
    server_id: phone?.server_id ?? servers[0]?.id ?? 0,
    username: phone?.username ?? "",
    count: 1,
    password: "",
    display_name: phone?.display_name ?? "",
    codecs: phone?.codecs ?? ["ulaw", "alaw"],
    expiry: phone?.expiry ?? 300,
    nat: phone?.nat ?? false,
    context: phone?.context ?? "from-sipfleet",
    auto_answer: phone?.auto_answer ?? false,
    enabled: phone?.enabled ?? true,
  }));
  const [error, setError] = useState("");
  const [created, setCreated] = useState<Created[] | null>(null);
  const set = (change: Partial<PhoneForm>) => setF({ ...f, ...change });

  const codecChoice = f.codecs.join(",");
  const save = async (e: FormEvent) => {
    e.preventDefault();
    setError("");
    const body = { ...f, dtmf: "rfc4733", transport: "udp" };
    try {
      if (phone) {
        await api("PUT", `/phones/${phone.id}`, body);
        onClose();
      } else {
        setCreated(await api<Created[]>("POST", "/phones", body));
      }
    } catch (err) {
      setError((err as Error).message);
    }
  };
  const remove = async () => {
    if (!phone || !confirm(`Delete phone ${phone.username}? It stops registering and its log is cleared.`)) return;
    try {
      await api("DELETE", `/phones/${phone.id}`);
      onClose();
    } catch (err) {
      setError((err as Error).message);
    }
  };

  if (created) {
    const lines = created.map((c) => `${c.username}\t${c.password}`).join("\n");
    return (
      <Modal title={`${created.length} phone${created.length === 1 ? "" : "s"} added`} onClose={onClose}>
        <p>These passwords are shown only now. The pjsip.conf blocks hold them too, so you can also get them there.</p>
        <pre className="conf">{lines}</pre>
        <div className="row-actions">
          <button onClick={() => copy(lines)}>Copy</button>
          <button className="primary" onClick={onClose}>
            Done
          </button>
        </div>
      </Modal>
    );
  }

  return (
    <Modal title={phone ? `Edit ${phone.username}` : "Add phones"} onClose={onClose}>
      <form className="form" onSubmit={save}>
        <label>
          Server
          <select value={f.server_id} onChange={(e) => set({ server_id: Number(e.target.value) })}>
            {servers.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} ({s.host}:{s.port})
              </option>
            ))}
          </select>
        </label>
        <label>
          {phone ? "Username" : "First username"}
          <input value={f.username} onChange={(e) => set({ username: e.target.value })} disabled={!!phone} required />
        </label>
        {!phone && (
          <label>
            How many
            <input type="number" min={1} max={1000} value={f.count} onChange={(e) => set({ count: Number(e.target.value) })} />
            <span className="hint">
              With 3 and first username 3001, you get 3001, 3002 and 3003. Zeros at the front are kept.
            </span>
          </label>
        )}
        <label>
          {phone ? "New password (leave empty to keep)" : "Password (leave empty for a random one each)"}
          <input value={f.password} onChange={(e) => set({ password: e.target.value })} autoComplete="new-password" />
        </label>
        <label>
          Caller name
          <input value={f.display_name} onChange={(e) => set({ display_name: e.target.value })} />
        </label>
        <label>
          Codecs
          <select value={codecChoice} onChange={(e) => set({ codecs: e.target.value.split(",") })}>
            <option value="ulaw,alaw">G.711 µ-law, then A-law</option>
            <option value="alaw,ulaw">G.711 A-law, then µ-law</option>
            <option value="ulaw">G.711 µ-law only</option>
            <option value="alaw">G.711 A-law only</option>
          </select>
        </label>
        <label>
          Asterisk context
          <input value={f.context} onChange={(e) => set({ context: e.target.value })} />
        </label>
        <label>
          Register every (seconds)
          <input type="number" min={60} max={86400} value={f.expiry} onChange={(e) => set({ expiry: Number(e.target.value) })} />
        </label>
        <label className="check">
          <input type="checkbox" checked={f.nat} onChange={(e) => set({ nat: e.target.checked })} />
          SipFleet is behind NAT from Asterisk (adds NAT options to pjsip.conf)
        </label>
        <label className="check">
          <input type="checkbox" checked={f.auto_answer} onChange={(e) => set({ auto_answer: e.target.checked })} />
          Answer incoming calls by itself
        </label>
        <label className="check">
          <input type="checkbox" checked={f.enabled} onChange={(e) => set({ enabled: e.target.checked })} />
          Register while SipFleet runs
        </label>
        <p className="muted small">DTMF is RFC 4733 and transport is UDP in this version.</p>
        {error && <p className="error">{error}</p>}
        <div className="row-actions">
          {phone && (
            <button type="button" className="danger" onClick={remove}>
              Delete
            </button>
          )}
          <button className="primary">{phone ? "Save" : "Add"}</button>
        </div>
      </form>
    </Modal>
  );
}

export function ServersDialog({ servers, onClose }: { servers: Server[]; onClose: () => void }) {
  const empty = { id: 0, name: "", kind: "sip" as const, host: "", port: 5060, domain: "", transport: "udp" };
  const [edit, setEdit] = useState<Server>(empty);
  const [error, setError] = useState("");
  const set = (change: Partial<Server>) => setEdit({ ...edit, ...change });

  const save = async (e: FormEvent) => {
    e.preventDefault();
    setError("");
    try {
      await api(edit.id ? "PUT" : "POST", edit.id ? `/servers/${edit.id}` : "/servers", edit);
      setEdit(empty);
    } catch (err) {
      setError((err as Error).message);
    }
  };
  const remove = async (s: Server) => {
    if (!confirm(`Delete server ${s.name}?`)) return;
    try {
      await api("DELETE", `/servers/${s.id}`);
    } catch (err) {
      setError((err as Error).message);
    }
  };
  const lab = edit.kind === "lab";

  return (
    <Modal title="Servers" onClose={onClose}>
      <table className="servers">
        <tbody>
          {servers.map((s) => (
            <tr key={s.id}>
              <td>{s.name}</td>
              <td className="muted">
                {s.kind === "lab" ? "Built-in Lab" : "SIP"} · {s.host}:{s.port}
              </td>
              <td>
                <button className="link" onClick={() => setEdit(s)}>
                  Edit
                </button>
                {s.kind !== "lab" && (
                  <button className="link danger" onClick={() => remove(s)}>
                    Delete
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <form className="form" onSubmit={save}>
        <h3>{edit.id ? `Edit ${edit.name}` : "Add an Asterisk server"}</h3>
        <label>
          Name
          <input value={edit.name} onChange={(e) => set({ name: e.target.value })} required />
        </label>
        <label>
          Host or IP
          <input value={edit.host} onChange={(e) => set({ host: e.target.value })} disabled={lab} required />
        </label>
        <label>
          Port
          <input type="number" value={edit.port} onChange={(e) => set({ port: Number(e.target.value) })} disabled={lab} />
        </label>
        <label>
          SIP domain (leave empty to use the host)
          <input value={edit.domain} onChange={(e) => set({ domain: e.target.value })} disabled={lab} />
        </label>
        {lab && <p className="muted small">The Lab's address comes from SipFleet's settings, so only its name can change.</p>}
        {error && <p className="error">{error}</p>}
        <div className="row-actions">
          {edit.id !== 0 && (
            <button type="button" onClick={() => setEdit(empty)}>
              Cancel
            </button>
          )}
          <button className="primary">{edit.id ? "Save" : "Add"}</button>
        </div>
      </form>
    </Modal>
  );
}
