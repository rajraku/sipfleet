import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In dev, Vite serves the UI on :5173 and forwards /api (including the
// WebSocket) to SipFleet on :8080. Start SipFleet with
// SIPFLEET_DEV_ORIGINS=localhost:5173 so it accepts the dev WebSocket.
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      "/api": { target: "http://127.0.0.1:8080", ws: true, changeOrigin: true },
    },
  },
  build: { outDir: "dist", emptyOutDir: true },
});
