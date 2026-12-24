// SPDX-License-Identifier: Apache-2.0
/// <reference types="vitest/config" />
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

// The build lands in internal/portal/dist, which maturad embeds and serves at /portal/.
// In development (npm run dev) the API and /portal/config.json come from a maturad on :6001.
const maturad = process.env.MATURAD_URL ?? "http://localhost:6001";

export default defineConfig({
  base: "/portal/",
  plugins: [react(), tailwindcss()],
  build: {
    outDir: "../../internal/portal/dist",
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 600,
    // browsers that run this build know modulepreload
    modulePreload: { polyfill: false },
    rolldownOptions: {
      output: {
        // What every visit starts with ($initial: imported by the entry without a dynamic import) in two files rather
        // than in pieces, which compresses better: what comes from elsewhere, which stays cached across releases of the
        // portal, and the portal's own. A module only some pages need is in neither.
        codeSplitting: {
          groups: [
            { name: "vendor", tags: ["$initial"], test: /node_modules/, priority: 2 },
            { name: "app", tags: ["$initial"], priority: 1 },
          ],
        },
      },
    },
  },
  server: {
    port: 6005,
    strictPort: true,
    // the tests also run maturad's own invitation page (src/pages/accept-page.test.ts)
    fs: { allow: [".", decodeURIComponent(new URL("../../internal/api", import.meta.url).pathname)] },
    proxy: {
      "/v1": maturad,
      "/admin/v1": maturad,
      "/portal/config.json": maturad,
      "/signup": maturad,
      "/invitations": maturad,
    },
  },
  test: {
    environment: "node",
    include: ["src/**/*.test.{ts,tsx}"],
  },
});
