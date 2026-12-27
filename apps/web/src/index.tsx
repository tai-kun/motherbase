import "@ui-sdk/core/layer.css";
import "@spectrum-css/tokens/dist/css/global-vars.css";
import "@spectrum-css/tokens/dist/css/light-vars.css";
import "@spectrum-css/tokens/dist/css/dark-vars.css";
import "@spectrum-css/tokens/dist/css/medium-vars.css";
import { render } from "@solidjs/web";

import "./global.css";
import { mountDevtools } from "./_devtools.client.js";
import { initSpectrumTheme } from "./_theme.client.js";
import { App } from "./app.js";

const root = document.getElementById("root");

if (root === null) {
  throw new Error("ルート要素 #root が見つかりません。");
}

initSpectrumTheme();
render(() => <App />, root);

const loadDiagnostics = async (): Promise<void> => {
  if (import.meta.env.MODE !== "development") {
    return;
  }
  const module = await import("@tanstack/solid-devtools");
  void (import.meta.env.DEV && mountDevtools(module));
};

if (import.meta.env.DEV && import.meta.env.MODE === "development") {
  void loadDiagnostics();
}
