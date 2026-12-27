import type { JSX } from "@solidjs/web";
import { Link } from "@tanstack/solid-router";

import shared from "../components/page.module.css";

/** 未定義の URL に対する 404 画面です。 */
export function NotFoundPage(): JSX.Element {
  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>ページが見つかりません</h1>
          <p class={shared["pageDescription"]}>
            指定されたページは存在しません（404）。URL を確認してください。
          </p>
        </div>
      </header>
      <section class={shared["card"]}>
        <div class={shared["cardBody"]}>
          <p>
            <Link to="/overview" class={shared["button"]}>
              概要へ戻る
            </Link>
          </p>
        </div>
      </section>
    </div>
  );
}
