import { defineConfig } from "vite";

// The dashboard stays the primary entry; the Learn module is a separate page
// owned by the analysis side so it does not depend on main.tsx changes.
export default defineConfig({
  build: {
    rollupOptions: {
      input: {
        main: "index.html",
        learn: "learn.html",
      },
    },
  },
});
