import { MSG_AUDIO, MSG_LEVELS, encodeMic, parseAudio, parseLevels } from "./protocol";
import type { Status } from "./types";

export const HISTORY = 64; // level samples kept per phone (about 4 s at 15 Hz)

export type History = { rx: Uint8Array; tx: Uint8Array; at: number };

// Live holds the WebSocket to the service. Levels arrive 15 times a
// second for every phone, so they go into plain arrays that the cards'
// canvases read on each animation frame, and never through React state.
export class Live {
  private ws: WebSocket | null = null;
  private closed = false;
  private retry = 500;
  history = new Map<number, History>();
  onStatus: ((s: Status, logEntries: number) => void) | null = null;
  onReload: (() => void) | null = null;
  onAudio: ((samples: Int16Array) => void) | null = null;
  onConnected: ((up: boolean) => void) | null = null;
  private wanted = new Map<string, string>(); // listen state to resend after a reconnect

  connect() {
    this.closed = false;
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/api/v1/ws`);
    ws.binaryType = "arraybuffer";
    ws.onopen = () => {
      this.retry = 500;
      this.onConnected?.(true);
      for (const msg of this.wanted.values()) ws.send(msg);
    };
    ws.onclose = () => {
      this.onConnected?.(false);
      this.ws = null;
      if (!this.closed) {
        setTimeout(() => this.connect(), this.retry);
        this.retry = Math.min(this.retry * 2, 8000);
      }
    };
    ws.onmessage = (e) => {
      if (typeof e.data === "string") {
        const m = JSON.parse(e.data);
        if (m.type === "status") this.onStatus?.(m.status, m.log_entries ?? 0);
        else if (m.type === "reload") this.onReload?.();
        return;
      }
      const buf = e.data as ArrayBuffer;
      const kind = new Uint8Array(buf, 0, 1)[0];
      if (kind === MSG_LEVELS) this.levels(buf);
      else if (kind === MSG_AUDIO) {
        const a = parseAudio(buf);
        if (a) this.onAudio?.(a.samples);
      }
    };
    this.ws = ws;
  }

  close() {
    this.closed = true;
    this.ws?.close();
  }

  private levels(buf: ArrayBuffer) {
    const now = performance.now();
    for (const [id, [rx, tx]] of parseLevels(buf)) {
      let h = this.history.get(id);
      if (!h) {
        h = { rx: new Uint8Array(HISTORY), tx: new Uint8Array(HISTORY), at: now };
        this.history.set(id, h);
      }
      h.rx.copyWithin(0, 1);
      h.tx.copyWithin(0, 1);
      h.rx[HISTORY - 1] = rx;
      h.tx[HISTORY - 1] = tx;
      h.at = now;
    }
  }

  listen(phone: number, on: boolean, volume: number, mute: boolean, solo: boolean) {
    const msg = JSON.stringify({ type: "listen", phone, on, volume, mute, solo });
    if (on) this.wanted.set(`listen:${phone}`, msg);
    else this.wanted.delete(`listen:${phone}`);
    this.ws?.send(msg);
  }

  ptt(targets: number[], on: boolean) {
    this.ws?.send(JSON.stringify({ type: "ptt", targets, on }));
  }

  mic(frame: Int16Array) {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(encodeMic(frame));
  }
}
