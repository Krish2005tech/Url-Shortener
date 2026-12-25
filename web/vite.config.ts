import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// In development, run the Go server with -dev on 127.0.0.1:8003 and open http://localhost:5173.
// The proxy keeps the browser's Origin (http://localhost:5173), which the Go server allows only in -dev.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "dist",
    assetsDir: "assets",
    emptyOutDir: true,
    sourcemap: false,
    // Never inline files as data: URLs except tiny images; scripts and styles stay separate files,
    // which the Content-Security-Policy requires.
    assetsInlineLimit: 0,
  },
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      "/api": { target: "http://127.0.0.1:8003", changeOrigin: false },
      "/healthz": { target: "http://127.0.0.1:8003", changeOrigin: false },
    },
  },
});
