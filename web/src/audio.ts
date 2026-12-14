import { FRAME } from "./protocol";

// AudioEngine plays the mixed 8 kHz stream the service sends for the
// phones you listen to, and turns your mic into 20 ms frames for
// push-to-talk. Browsers only start audio after a click, so start() is
// called from the first Listen or Talk press.
export class AudioEngine {
  private ctx: AudioContext | null = null;
  private play: AudioWorkletNode | null = null;
  private mic: AudioWorkletNode | null = null;
  private micStream: MediaStream | null = null;
  private micDevice = "";
  onMicFrame: ((frame: Int16Array, peak: number) => void) | null = null;

  async start(): Promise<AudioContext> {
    if (this.ctx) {
      if (this.ctx.state === "suspended") await this.ctx.resume();
      return this.ctx;
    }
    const ctx = new AudioContext({ latencyHint: "interactive" });
    await ctx.audioWorklet.addModule("/playback-worklet.js");
    await ctx.audioWorklet.addModule("/mic-worklet.js");
    this.play = new AudioWorkletNode(ctx, "sipfleet-playback");
    this.play.connect(ctx.destination);
    this.ctx = ctx;
    return ctx;
  }

  frame(samples: Int16Array) {
    this.play?.port.postMessage(samples);
  }

  // openMic asks for the mic once and keeps it open until closeMic, so
  // each press of Talk starts at once.
  async openMic(deviceId: string): Promise<void> {
    const ctx = await this.start();
    if (this.micStream && this.micDevice === deviceId) return;
    this.closeMic();
    const stream = await navigator.mediaDevices.getUserMedia({
      audio: {
        deviceId: deviceId ? { exact: deviceId } : undefined,
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
        channelCount: 1,
      },
    });
    const src = ctx.createMediaStreamSource(stream);
    const node = new AudioWorkletNode(ctx, "sipfleet-mic");
    node.port.onmessage = (e: MessageEvent<{ frame: Int16Array; peak: number }>) => {
      if (e.data.frame.length === FRAME) this.onMicFrame?.(e.data.frame, e.data.peak);
    };
    src.connect(node);
    // A worklet only runs while connected to the output; send it nowhere audible.
    const mute = ctx.createGain();
    mute.gain.value = 0;
    node.connect(mute).connect(ctx.destination);
    this.mic = node;
    this.micStream = stream;
    this.micDevice = deviceId;
  }

  closeMic() {
    this.micStream?.getTracks().forEach((t) => t.stop());
    this.mic?.disconnect();
    this.micStream = null;
    this.mic = null;
  }
}

export async function microphones(): Promise<MediaDeviceInfo[]> {
  if (!navigator.mediaDevices?.enumerateDevices) return [];
  const all = await navigator.mediaDevices.enumerateDevices();
  return all.filter((d) => d.kind === "audioinput");
}
