import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

// Vitest config — separate file from vite.config.ts to keep the
// runtime dev/build behaviour untouched. We add the React plugin
// (so JSX compiles in tests) and switch the test environment to
// jsdom (so React Flow's NodeProps with Handle/Position work).
export default defineConfig({
  plugins: [react()],
  test: {
    environment: 'jsdom',
    globals: true,
    include: ['src/**/*.test.{ts,tsx}'],
    setupFiles: ['./src/test-setup.ts'],
  },
});