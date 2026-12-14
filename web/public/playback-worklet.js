// Plays 8 kHz int16 frames posted from the page, resampled to the
// AudioContext's rate. Waits for 60 ms of audio before it starts, and
// again after it runs dry, so an uneven network doesn't crackle.
class Playback extends AudioWorkletProcessor {
  constructor() {
    super();
    this.queue = [];
    this.cur = null;
    this.pos = 0;
    this.primed = false;
    this.step = 8000 / sampleRate;
    this.port.onmessage = (e) => {
      this.queue.push(e.data);
      if (this.queue.length > 25) this.queue.splice(0, this.queue.length - 10); // fell behind: catch up
    };
  }
  next() {
    if (this.cur && this.pos < this.cur.length - 1) return true;
    if (this.cur) {
      this.pos -= this.cur.length - 1;
      const last = this.cur[this.cur.length - 1];
      this.cur = this.queue.shift() || null;
      if (this.cur) {
        const joined = new Int16Array(this.cur.length + 1);
        joined[0] = last;
        joined.set(this.cur, 1);
        this.cur = joined;
      }
      return !!this.cur;
    }
    this.cur = this.queue.shift() || null;
    this.pos = 0;
    return !!this.cur;
  }
  process(_in, outputs) {
    const out = outputs[0][0];
    if (!this.primed) {
      if (this.queue.length < 3) return true;
      this.primed = true;
    }
    for (let i = 0; i < out.length; i++) {
      if (!this.next()) {
        this.primed = false;
        this.cur = null;
        out.fill(0, i);
        break;
      }
      const j = Math.floor(this.pos);
      const f = this.pos - j;
      out[i] = ((this.cur[j] * (1 - f) + this.cur[j + 1] * f) / 32768);
      this.pos += this.step;
    }
    return true;
  }
}
registerProcessor("sipfleet-playback", Playback);
