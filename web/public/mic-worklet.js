// Cuts the mic into 20 ms frames of 8 kHz int16 for push-to-talk.
// Averages each block of input samples, which also filters out most
// sound above 4 kHz before it is dropped.
class Mic extends AudioWorkletProcessor {
  constructor() {
    super();
    this.ratio = sampleRate / 8000;
    this.acc = 0;
    this.n = 0;
    this.want = this.ratio;
    this.frame = new Int16Array(160);
    this.fill = 0;
    this.peak = 0;
  }
  process(inputs) {
    const ch = inputs[0] && inputs[0][0];
    if (!ch) return true;
    for (let i = 0; i < ch.length; i++) {
      this.acc += ch[i];
      this.n++;
      if (this.n >= this.want) {
        const v = Math.max(-1, Math.min(1, this.acc / this.n));
        const s = Math.round(v * 32767);
        this.frame[this.fill++] = s;
        this.peak = Math.max(this.peak, Math.abs(s));
        this.acc = 0;
        this.want += this.ratio - this.n;
        this.n = 0;
        if (this.fill === 160) {
          this.port.postMessage({ frame: this.frame, peak: this.peak });
          this.frame = new Int16Array(160);
          this.fill = 0;
          this.peak = 0;
        }
      }
    }
    return true;
  }
}
registerProcessor("sipfleet-mic", Mic);
