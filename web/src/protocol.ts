// The binary WebSocket messages; see internal/api/ws.go.
export const MSG_LEVELS = 0x01;
export const MSG_AUDIO = 0x02;
export const MSG_MIC = 0x03;
export const FRAME = 160; // 20 ms at 8 kHz

export type Levels = Map<number, [number, number]>;

export function parseLevels(buf: ArrayBuffer): Levels {
  const v = new DataView(buf);
  const out: Levels = new Map();
  const n = v.getUint16(1, true);
  for (let i = 0; i < n; i++) {
    const o = 3 + 6 * i;
    if (o + 6 > buf.byteLength) break;
    out.set(v.getUint32(o, true), [v.getUint8(o + 4), v.getUint8(o + 5)]);
  }
  return out;
}

export function parseAudio(buf: ArrayBuffer): { output: number; samples: Int16Array } | null {
  if (buf.byteLength !== 2 + 2 * FRAME) return null;
  const v = new DataView(buf);
  const samples = new Int16Array(FRAME);
  for (let i = 0; i < FRAME; i++) samples[i] = v.getInt16(2 + 2 * i, true);
  return { output: v.getUint8(1), samples };
}

export function encodeMic(samples: Int16Array): ArrayBuffer {
  const buf = new ArrayBuffer(1 + 2 * FRAME);
  const v = new DataView(buf);
  v.setUint8(0, MSG_MIC);
  for (let i = 0; i < FRAME; i++) v.setInt16(1 + 2 * i, samples[i] ?? 0, true);
  return buf;
}
