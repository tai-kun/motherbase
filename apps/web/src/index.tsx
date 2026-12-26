import { render } from "@solidjs/web";

import "./global.css";
import { App } from "./app.js";

const root = document.getElementById("root");

if (root === null) {
  throw new Error("ルート要素 #root が見つかりません。");
}

render(() => <App />, root);
