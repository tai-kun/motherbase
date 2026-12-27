import { afterEach } from "vite-plus/test";

import { cleanupViews } from "./_render.js";

afterEach(() => {
  cleanupViews();
});
