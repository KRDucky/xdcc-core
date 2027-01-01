import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// `npm run dev` uses the API of an app on port 5510, such as `go run ./tools/demo`.
export default defineConfig({
  plugins: [react()],
  build: { outDir: "../internal/webui/dist", emptyOutDir: true, assetsInlineLimit: 0 },
  server: { proxy: { "/api": "http://127.0.0.1:5510" } },
});
