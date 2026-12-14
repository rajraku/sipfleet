import { HISTORY, type Live } from "./live";

// One animation loop draws every visible card's level history, so a
// grid of hundreds of phones costs one frame callback, not hundreds.
const canvases = new Map<number, HTMLCanvasElement>();

export function registerMeter(id: number, c: HTMLCanvasElement | null) {
  if (c) canvases.set(id, c);
  else canvases.delete(id);
}

export function startMeters(live: Live): () => void {
  let raf = 0;
  const visible = new Set<Element>();
  const io = new IntersectionObserver((es) => {
    for (const e of es) {
      if (e.isIntersecting) visible.add(e.target);
      else visible.delete(e.target);
    }
  });
  const watched = new Set<HTMLCanvasElement>();
  const css = getComputedStyle(document.documentElement);
  const rxColor = css.getPropertyValue("--rx").trim() || "#3fb950";
  const txColor = css.getPropertyValue("--tx").trim() || "#58a6ff";

  const draw = () => {
    for (const [id, c] of canvases) {
      if (!watched.has(c)) {
        io.observe(c);
        watched.add(c);
      }
      if (!visible.has(c)) continue;
      const h = live.history.get(id);
      const ctx = c.getContext("2d");
      if (!ctx) continue;
      const w = c.width;
      const hh = c.height;
      ctx.clearRect(0, 0, w, hh);
      if (!h) continue;
      const bw = w / HISTORY;
      const mid = hh / 2;
      // Heard audio (rx) grows up from the middle line, sent audio (tx) grows down.
      ctx.fillStyle = rxColor;
      for (let i = 0; i < HISTORY; i++) {
        const v = (h.rx[i] / 255) * (mid - 1);
        if (v > 0.5) ctx.fillRect(i * bw, mid - v, Math.max(1, bw - 1), v);
      }
      ctx.fillStyle = txColor;
      for (let i = 0; i < HISTORY; i++) {
        const v = (h.tx[i] / 255) * (mid - 1);
        if (v > 0.5) ctx.fillRect(i * bw, mid + 1, Math.max(1, bw - 1), v);
      }
    }
    for (const c of watched) {
      if (![...canvases.values()].includes(c)) {
        io.unobserve(c);
        watched.delete(c);
        visible.delete(c);
      }
    }
    raf = requestAnimationFrame(draw);
  };
  raf = requestAnimationFrame(draw);
  return () => {
    cancelAnimationFrame(raf);
    io.disconnect();
  };
}
