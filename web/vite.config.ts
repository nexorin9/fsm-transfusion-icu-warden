import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import path from 'node:path';

// Vite config for the M5 timeline SPA.
//
// The build emits dist/index.html which loads dist/timeline.json via
// `fetch('/timeline.json')` (served from the publicDir). That JSON is
// produced by the Go engine's `fsm-warden render` subcommand; in
// production the SPA host is expected to place timeline.json next to
// index.html.
//
// In dev mode we set publicDir to point at the project-root dist/ so
// `vite dev` reuses whatever the Go engine just produced; in build
// mode we copy that file alongside the bundle so the static SPA is
// self-contained.

const ROOT = path.resolve(__dirname, '..');

export default defineConfig({
  root: __dirname,
  base: './',
  publicDir: path.join(ROOT, 'dist'),

  plugins: [react()],

  resolve: {
    alias: {
      '@': path.join(__dirname, 'src'),
    },
  },

  server: {
    port: 5173,
    strictPort: true,
    open: false,
  },

  build: {
    outDir: path.join(ROOT, 'web', 'dist'),
    emptyOutDir: true,
    sourcemap: true,
    target: 'es2022',
  },

  preview: {
    port: 5173,
    strictPort: true,
  },
});