import { describe, expect, it } from "vitest";
import { encodeMic, FRAME, parseAudio, parseLevels } from "./protocol";

describe("protocol", () => {
  it("reads levels", () => {
    const buf = new ArrayBuffer(3 + 12);
    const v = new DataView(buf);
    v.setUint8(0, 1);
    v.setUint16(1, 2, true);
    v.setUint32(3, 7, true);
    v.setUint8(7, 200);
    v.setUint8(8, 3);
    v.setUint32(9, 70000, true);
    const got = parseLevels(buf);
    expect(got.get(7)).toEqual([200, 3]);
    expect(got.get(70000)).toEqual([0, 0]);
  });

  it("reads an audio frame and writes a mic frame", () => {
    const s = new Int16Array(FRAME).map((_, i) => i * 100 - 8000);
    const mic = encodeMic(s);
    expect(mic.byteLength).toBe(1 + 2 * FRAME);
    const audio = new Uint8Array(2 + 2 * FRAME);
    audio.set([2, 0]);
    audio.set(new Uint8Array(mic).subarray(1), 2);
    const got = parseAudio(audio.buffer);
    expect(got?.output).toBe(0);
    expect(Array.from(got!.samples)).toEqual(Array.from(s));
    expect(parseAudio(new ArrayBuffer(10))).toBeNull();
  });
});
