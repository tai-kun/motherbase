# 04 フロントエンド / UI 独立監査レポート

- 監査日: 2026-12-20
- 対象: `/home/taikun/Documents/GitHub/tai-kun/motherbase`（read-only。リポジトリ内ファイルは一切変更していない）
- 観点: フロントエンド仕様準拠・UX・アクセシビリティ・正確性
- 参照: `docs/tech_stack.md`（フロントエンド節）、`docs/features.md`、`docs/roadmap.md` M1、`AGENTS.md`、`apps/web`、`packages/api`、`proto`、Go コントロールプレーン実装、既存スクリーンショット、Node/npm レジストリ情報
- スクラッチ: `/tmp/opencode/audit-ui-run/`、`/tmp/opencode/audit-ui-server/`
- 実行検証: 既存のビルド済み `dist/motherbase`（リポジトリのビルド成果物は再ビルドせず利用）を一時データディレクトリ・一時ポートで起動し、Playwright（Chromium headless）で実際の UI を操作して確認した。

> **スクリーンショットについての制約**: 本監査モデルは画像入力に対応していないため、PNG を直接目視できなかった。代わりに PNG メタデータ、生成元スクリプト `/tmp/opencode/verify3-ui/smoke.mjs`、DOM 検証ログ `/tmp/opencode/verify3-ui-smoke.log`、実ソース/CSS、および既存バイナリに対する実ブラウザ再検証で内容を確認した。既存の verify3 スクリーンショットはライトテーマ・1440px デスクトップの正常系のみで、モバイル・ダーク・認証/セットアップ・エラー・OIDC/Passkey の画面は含まれない（後述の実ブラウザ検証で一部を補完）。

---

## 0. エグゼクティブサマリー

**総評**: 画面群・日本語 UI・ローディング/空/エラー状態・基本的な確認ダイアログは一通り作られており、SolidJS v2 / CSS Modules / CodeMirror 6 / ConnectRPC は本物として使われている。一方、**必須とされる UI 基盤 `ui-sdk` をはじめ、TanStack Solid 群・Adobe Spectrum 2・uPlot・solid-flow/elkjs が依存にもソースにも一切存在しない**。さらに、実ブラウザで再現した **OIDC ログインが必ず失敗する**、**ログ画面の FATAL フィルタが必ずエラーになる**、**セットアップ完了後にログイン画面を経ずシェルへ直行する（テストの想定と実サーバーが矛盾）**、**ダークテーマの危険ボタンのコントラストが 2.27:1**、**モバイルで閉じたサイドバー内リンクにフォーカスできてしまう**、**S3/SQLite/設定編集の非同期競合で表示や編集が壊れる**、**Web UI からのアーティファクトアップロードと Passkey 登録 UI が存在しない**といった、ユーザーが実際に踏む不具合・仕様逸脱が多数ある。

### 最重要 10 件（詳細は本文）

1. **Critical F-01**: `ui-sdk`（`@ui-sdk/solid`）が依存・ソースとも皆無。依頼の MUST 要件と `docs/tech_stack.md:35` に違反。
2. **Critical F-02**: OIDC ログインボタンが `redirectTo: window.location.href`（絶対 URL）を送るが、サーバーは相対パスのみ許可するため必ず `400 invalid_argument: redirect_to must be a relative path`。実ブラウザで再現。
3. **High F-03〜F-06**: TanStack Solid 群・Spectrum 2・uPlot・solid-flow/elkjs の全面不採用。互換アダプタ層も存在しない（Solid 2 対応状況は npm で調査済み。後述の対応表参照）。
4. **High F-07/F-08**: Web UI からの成果物アップロード UI が無く、Passkey 登録 UI も無い。新規ワークロードは CLI なしではデプロイできず、Passkey は資格情報を外部手段で登録しない限りログインできない。
5. **High F-10**: S3 画面でアップロード/削除中に別バケットへ切り替えると、古い非同期処理が `setObjects(null)` を無条件実行し、表示中バケットが永久ローディング/空表示になる。
6. **High F-11/F-12**: 設定反映中も CodeMirror 編集が可能で、応答が編集を上書きする。SQLite はクエリ実行中に DB を切り替えると結果が別 DB の画面に出る。再読込/競合リトライはローカル編集を確認なしで破棄する。
7. **High F-13**: SQLite の破壊的 Exec 確認が先頭キーワードのみ判定。`WITH ... DELETE` や `INSERT OR REPLACE` 等で確認ダイアログを回避できる。
8. **High F-14**: ログ画面のレベル選択に FATAL があるが、サーバーは FATAL を拒否する。実ブラウザでエラーを再現。
9. **High F-09**: セッション失効時の 401 をアプリ全体で処理せず、`isUnauthenticatedError` は未使用。シェルに留まり各画面でエラーが出続ける。
10. **Medium 群 F-15〜F-41**: ログストリーム開始の競合、秘密名プレースホルダの大文字規則違反、KV リース TTL 0 の不整合、KV バイナリ値の破損、ダークコントラスト不足、モーダルのフォーカストラップ不完全、モバイルサイドバーのオフスクリーンフォーカス、CSP 非互換（インライン style / CodeMirror の style 注入）、ハッシュ 404 の未正規化・タイトル未更新、テストがバグを正しい仕様として固定している点など。

### 件数サマリ

| 深刻度 | 件数（主要 ID） |
|---|---|
| Critical | 2（F-01, F-02） |
| High | 11（F-03〜F-14, F-09 を含む） |
| Medium | 約 20（F-15〜F-35 等） |
| Low | 約 6（F-36〜F-41） |
| テスト品質 | T-01〜T-08 |

---

## 1. 技術仕様準拠（ライブラリ / 依存 / バンドル）

### 1.1 `docs/tech_stack.md` フロントエンド各行との突き合わせ

根拠: `docs/tech_stack.md:27-43`、`apps/web/package.json:1-33`、`apps/web/src`、`pnpm-lock.yaml`、`pnpm-workspace.yaml`、`node_modules/.pnpm`、`internal/webui/dist`。

| 行 | 記載技術 | 判定 | 根拠・実態 |
|---|---|---|---|
| UI フレームワーク | SolidJS v2 | **準拠（本物）** | `apps/web/package.json:20,22` に `@solidjs/web` / `solid-js` を `catalog:` 指定。実解決は `solid-js@2.0.5`、`@solidjs/web@2.0.5`（peer `solid-js: ^2.0.5`）、`@solidjs/vite-plugin@3.0.1`。ソースは `Show/For/Match/Switch/Loading/lazy/onSettled/createMemo/createSignal` 等 Solid 2 API を実際に使用（例: `apps/web/src/screens/shell.tsx:9-19,36-37`）。`node_modules/.pnpm` に `solid-js@2.0.5` が実在。 |
| スタイリング | CSS Modules | **準拠（本物）** | `apps/web/src/components/*.module.css`、`screens/*.module.css` を実際に import し、ビルド CSS に `._badge_1l8u6_1` のようなスコープ化クラス名が出力されている（`internal/webui/dist/assets/index-BgKV4NGr.css`）。CSS Modules ソースは 8 ファイル・合計約 41KB。ただしデザイントークンは Spectrum 2 ではなく手書き。 |
| UI 基盤（ビヘイビア） | `ui-sdk`（https://ui-sdk.dev/） | **重大な不準拠（欠落）** | `apps/web/package.json` の dependencies/devDependencies に `ui-sdk`/`@ui-sdk/*` が無い。`grep -rn "ui-sdk" apps packages pnpm-lock.yaml` でもヒットなし。ソースに import なし。`apps/web/src/components/ui.tsx` の Modal/Banner/Badge 等はすべて自作。詳細は F-01。 |
| デザインシステム | Adobe Spectrum 2 | **不準拠（見た目だけ模倣）** | `@adobe/react-spectrum` / `@spectrum-css/tokens` / `@adobe/spectrum-tokens` / `@spectrum-web-components/*` のいずれも依存に無い。`apps/web/src/global.css:1-90` で独自 CSS 変数（`#0d66d0`, `#1c7c54` 等）と `"Adobe Clean", "Source Han Sans JP"` フォント指定を手書きしているだけ。Spectrum 2 のトークン・テーマ・コンポーネント・フォーカス/密度仕様は未導入。詳細は F-04。 |
| ルーティング・状態・データ | TanStack Solid 群（Router / Query / Table / Virtual / Form / Hotkeys / Pacer / DB / Store / Devtools） | **重大な不準拠（全欠落）** | `@tanstack/*` は `apps/web/package.json`・`pnpm-lock.yaml`・ソースのいずれにも存在しない。ルーティングは `apps/web/src/_routing.ts` の手書きハッシュルーター、データ取得は各画面の `createSignal` + 手書き fetch、テーブルは素の `<table>`、仮想化なし、フォーム/ホットキー/Pacer/DB/Store/Devtools なし。`pnpm-workspace.yaml:23` に `@solidjs/router: 2.0.1` のカタログ項目だけあるが未使用。詳細は F-03。 |
| API クライアント | `@connectrpc/connect-web` | **準拠（本物）** | `apps/web/src/client.client.ts:1,6-16` で `createConnectTransport({ fetch, credentials: "same-origin", baseUrl })` を実使用。`proto/motherbase/v1/*.proto` から `packages/api/src/gen` の型・クライアントを生成し、Go 側も `motherbasev1connect` ハンドラ（`internal/control/http.go:24-46`）。`packages/api/tests/clients.test.ts` で実 descriptor を検証。ただし**バージョン不整合**（後述 F-42）。 |
| コード / SQL / Config エディタ | CodeMirror 6（SQL・YAML・JSON のハイライト・補完） | **準拠（本物）だが補完/JSON は部分実装** | `@codemirror/lang-sql@6.10.0`, `@codemirror/lang-yaml@6.1.4`, `@codemirror/state@6.7.6`, `@codemirror/view@6.44.3`, `codemirror@6.0.2` を実使用（`apps/web/src/components/code-editor.tsx:1-11,71-115`）。`EditorView`・`EditorState`・`yaml()`/`sql()`・`minimalSetup` が本物。ただし `@codemirror/lang-json` は未導入で JSON ハイライトなし、YAML はスキーマ連携補完・ライブ検証なし（サーバーへ「検証・差分」を送るまで検証されない）。CodeMirror は遅延チャンク 350KB raw / 114KB gzip（`internal/webui/dist/assets/code-editor-NXjshRc8.js`）。 |
| トポロジー図 | `@dschz/solid-flow` + `elkjs` | **欠落（M2 ロードマップ項目）** | 依存・ソースなし。`docs/roadmap.md:23` は構成トポロジー図を M2 に置くため M1 での未実装自体はロードマップ整合だが、`docs/tech_stack.md:40,43` の採用行と互換アダプタ前提に対して準備・アダプタ・依存が皆無。npm 調査では `@dschz/solid-flow@1.0.1` は peer `solid-js: ^2.0.0`, `@solidjs/web: ^2.0.0` で Solid 2 に直接対応、`elkjs@0.12.2` が最新。互換性が理由の未導入ではない。 |
| メトリクス可視化 | `uPlot`（`@dschz/solid-uplot`） | **不準拠（独自 SVG に置換）** | `uplot` / `@dschz/solid-uplot` ともに依存・import なし。`apps/web/src/screens/overview-page.tsx:247-258` と `apps/web/src/_metrics.ts:1-53` の自作 SVG スパークラインのみ。CPU 履歴は `createSignal<number[]>` に 60 点・3 秒間隔（約 3 分）をメモリ保持するだけで、リロードで消失し、目盛り・時間軸・ツールチップ・ホスト/レイテンシの複数系列・ズームなし。npm では `@dschz/solid-uplot@1.4.1` が peer `uplot: ~1.6.32`, `solid-js: ^2.0.0`, `@solidjs/web: ^2.0.0`、`uplot@1.6.32` が最新で Solid 2 対応。互換性理由なく不使用。詳細は F-05。 |
| 互換性メモ | 薄いアダプタ層で吸収 | **不準拠** | `docs/tech_stack.md:43` の「薄いアダプタ層で吸収」に該当するファイル・層が存在しない。`apps/web/src` の内部モジュール `_*.ts` はユーティリティのみで、TanStack/DSCHZ 等のアダプタではない。 |

**「本物か見せかけか」の結論**:
- 本物: SolidJS v2、CSS Modules、ConnectRPC + proto 生成、CodeMirror 6（ただし YAML/JSON 補完は限定的）。
- 見せかけ/模倣: **Adobe Spectrum 2**（色・フォント名だけ似せた独自トークン。パッケージなし）、**uPlot**（自作 SVG）、**ui-sdk / TanStack / solid-flow**（完全に存在しない）。

### 1.2 F-01 [Critical] UI 基盤 `ui-sdk` が完全に欠落（依頼 MUST 違反）

- 依頼の必須要件および `docs/tech_stack.md:35`「UI 基盤（ビヘイビア）: `ui-sdk`（https://ui-sdk.dev/）」に反し、Web UI はすべて自作コンポーネント（`apps/web/src/components/ui.tsx`、`ui.module.css`、`page.module.css`）で構成されている。
- `apps/web/package.json:12-29` に `ui-sdk` 関連依存なし。`pnpm-lock.yaml` にもなし。`internal/webui/dist/assets/index-*.js` に `ui-sdk` 文字列なし。
- 実際の npm パッケージ調査（2026-12-20）:
  - unscoped な `ui-sdk` は 2016 年に unpublish 済みの別物（404）。
  - https://ui-sdk.dev/ は Vercel Labs の OSS `github.com/vercel-labs/ui` で、Solid 向けは **`@ui-sdk/solid`**（`npm view @ui-sdk/solid`: latest `0.1.0-beta.26`, description "UI SDK for Solid"）。
  - `@ui-sdk/solid@0.1.0-beta.26` の peer: `solid-js: ^2.0.0`, `@solidjs/web: ^2.0.0`, `@ui-sdk/core: ^0.1.0-beta.26`（Solid 2 対応は本物）。公開日時 `2026-12-18T01:51:41.897Z`（監査時点で 3 日未満）。
  - リポジトリの `pnpm-workspace.yaml:3` は `minimumReleaseAge: 4320`（3 日）を設定しているため、そのままでは新しすぎて導入ブロックされる。導入するなら `minimumReleaseAgeExclude` に `@ui-sdk/solid@0.1.0-beta.26` と `@ui-sdk/core` の追加が必要（`@connectrpc/connect@2.4.2` の前例が `pnpm-workspace.yaml:5-6` にある）。
- 影響: ui-sdk が提供する behaviors（ダイアログ/フォーカス管理、roving focus、typeahead、virtualizer、popup dismissal 等）が一切使われず、後述のモーダル/モバイルメニュー/キーボード操作の不備（F-32, F-33）に直結している。加えて beta 版・公開直後であるリスクはあるが、依頼が MUST としている以上、採用または明示的な例外承認が必要。

### 1.3 F-03 [High] TanStack Solid 群の全面不採用と Solid 2 互換性調査

- `apps/web/package.json` に `@tanstack/*` ゼロ。`apps/web/src` に import ゼロ。`pnpm-lock.yaml` にエントリゼロ。
- 結果として以下の機能が手作り・欠落している:
  - Router → `_routing.ts:82-87` の `parseHash` が未知ルートを概要へフォールバックするだけ（F-31）。履歴 back/forward は `hashchange` で動くが、タイトル・フォーカス・スクロール管理なし。
  - Query → 各画面が個別に `createSignal` + `try/catch`。キャンセル・重複排除・キャッシュ・無効化・再試行なし。Overview ポーリングの重複や S3/SQLite/Config の競合（F-10, F-11, F-12, F-21）は Query 不在の帰結。
  - Table/Virtual → 素の `<table>` と `.map`/`<For>`。SQL 結果最大 500 行、ログ 500 件、ワークロード 9 列をそのまま DOM 化（F-16）。
  - Form → 手書き validation。エラーは上部 Banner のみでフィールドと `aria-describedby` で紐付かない。
  - Hotkeys/Pacer → なし。debounce/batching なし。ログ 1 件ごとに `setEntries` + 全件 sort（`_log-buffer.ts:10-40`, `logs-page.tsx:62-65`）。Pacer 不在の高頻度更新劣化（F-16）。
  - DB/Store/Devtools → なし。クライアント側ライブクエリなし。「TanStack 資産を最大限活用」の記載と乖離。

**Solid 2 互換性の npm view 調査（2026-12-20 時点）**（`docs/tech_stack.md:43` のアダプタ要否判断材料）:

| パッケージ | 最新安定 | peer `solid-js` | Solid 2 対応 |
|---|---|---|---|
| `@tanstack/solid-query` | 5.108.9 | `^1.6.0`（2 を除外） | `6.0.0-rc.6` が `^2.0.0` + `@solidjs/web ^2.0.0`。安定版は未対応のため rc またはアダプタ必要 |
| `@tanstack/solid-router` | 1.170.44 | `^1.9.10`（2 を除外） | `2.0.0-rc.12` が `solid-js >=2.0.1 <3.0.0` + `@solidjs/web >=2.0.1 <3.0.0`。rc またはアダプタ必要 |
| `@tanstack/solid-table` | 9.3.1 | `>=1.3` | 2.0 をレンジ上許容（追加検証は必要） |
| `@tanstack/solid-virtual` | 3.14.4 / beta 3.0.0-beta.68 | `^1.3.0` | 2 を除外。Solid 2 対応版なし |
| `@tanstack/solid-form` | 1.33.6 | `^1.9.9` | 2 を除外。alpha `2.0.0-alpha.4` は `>=1.9.5`（レンジ上 2 許容） |
| `@tanstack/solid-hotkeys` | 1.0.1 | `^2.0.0` | 対応 |
| `@tanstack/solid-pacer` | 0.24.0 | `>=1.9.5` | レンジ上 2 許容 |
| `@tanstack/solid-db` | 1.0.0-rc.1.10 | `^1.9.0` | 2 を除外（rc のみ） |
| `@tanstack/solid-store` | 0.11.3 | `^1.6.0` | 2 を除外。alpha `1.0.0-alpha.0` が `^2.0.0` |
| `@tanstack/solid-devtools` | 0.9.2 | `^1.9.13 \|\| ^2.0.0` | 対応 |

→ `docs/tech_stack.md:43` の互換性メモは現実のものだが、**アダプタも rc/alpha の明示的ピンも無い**。全パッケージを安定版で入れることは不可能で、方針（rc 採用か薄いアダプタ自作か、あるいは使用を諦めて文書を改訂するか）を決めて記録すべき。

### 1.4 F-04 [High] Adobe Spectrum 2 が実導入されていない（見せかけのトークン）

- パッケージ: `@adobe/react-spectrum` は実在（3.47.8、React 専用）、`@adobe/spectrum-tokens` 15.9.1、`@spectrum-css/tokens` 16.0.2 などが実在するが、いずれも `apps/web/package.json`・lockfile に無い。
- `apps/web/src/global.css:1-90` は独自変数 `--color-bg: #f5f5f5` 等を直書きし、`@media (prefers-color-scheme: dark)` で独自ダーク値を定義。`"Adobe Clean", "Source Han Sans JP"` フォント名と一部の青系色が Spectrum 風なだけで、Spectrum 2 のトークン体系・コンポーネント・テーマ属性・高コントラスト/密度スケールとは互換がない。
- ビジュアル品質への実害: ダークテーマで `.buttonDanger` が白文字 `#ffffff` 固定 × 背景 `--color-danger: #ff8a8a`（`page.module.css:241-249`, `global.css:76`）となりコントラスト **2.27:1**（hover 1.81:1、WCAG AA 4.5:1 不合格）。Spectrum 2 のセマンティックトークン（例: `--spectrum-semantic-negative-color-text` 等）を使っていれば起きない不整合。詳細 F-34。
- アイコンも Unicode 文字（`◉ ≡ ▣ ▤ ✦ ≋ ◈ ▭`、`apps/web/src/_routing.ts:25-73`）で、Spectrum のアイコン体系ではない。OS により字形・太さが崩れる。

### 1.5 F-05 [High] uPlot / `@dschz/solid-uplot` 不在、メトリクス可視化が最低限の自作スパークライン

- 根拠: `apps/web/package.json` に `uplot`/`@dschz/solid-uplot` なし。`apps/web/src/screens/overview-page.tsx:247-258` は `<svg>` の `<polygon>`/`<polyline>` に `_metrics.ts:8-45` で生成した points を渡すのみ。`apps/web/src/_metrics.ts:49-53` の履歴は最大 60 点、`overview-page.tsx:97` の CPU 値のみ。メモリ・ディスク・ロードの履歴グラフは無く、レイテンシ系列も無い。
- 画面は 3 秒ごとに CPU を追記するが、グラフには目盛り・時間ラベル・値レンジ・ツールチップ・凡例・アクセシブルな代替表が無い（`aria-label="CPU 使用率の推移"` の img だけで値は読めない）。
- npm: `uplot@1.6.32`（最新）、`@dschz/solid-uplot@1.4.1` の peer は `uplot: ~1.6.32`, `solid-js: ^2.0.0`, `@solidjs/web: ^2.0.0` で Solid 2 に直接対応。互換性問題は導入障壁にならない。

### 1.6 F-06 [Medium] solid-flow + elkjs の準備なし

- M2 ロードマップ（`docs/roadmap.md:23`）のトポロジー図は M1 対象外なので未実装自体は許容範囲。ただし `docs/tech_stack.md:40,43` に記載された採用技術・アダプタ前提に対して、依存・ラッパー・機能フラグのどれも存在しない。`@dschz/solid-flow@1.0.1` は peer `solid-js ^2.0.0` / `@solidjs/web ^2.0.0`、`elkjs@0.12.2` が最新で、Solid 2 対応済み。M2 着手時に改めて調査不要なよう、依存方針だけ先に決定・記録しておくべき。

### 1.7 F-42 [Medium] ConnectRPC のバージョン重複・カタログ drift

- `apps/web/package.json:13-18` は `@connectrpc/connect@2.4.1` と `@connectrpc/connect-web@2.4.1` を明示固定。
- 一方 `pnpm-workspace.yaml:21-22` のカタログは両方 `2.4.2`、`minimumReleaseAgeExclude` も `@connectrpc/connect@2.4.2`（`pnpm-workspace.yaml:5-6`）。`packages/api/package.json:18` は `"@connectrpc/connect": "catalog:"` で `2.4.2` を解決。
- 結果、`pnpm-lock.yaml` の importers に web 側 `2.4.1`（`pnpm-lock.yaml:110-115`）と api 側 `2.4.2`（`pnpm-lock.yaml` packages/api 節）が併存し、`.pnpm` に 2.4.1/2.4.2 の両方が存在。web バンドルに重複ライブラリが入るリスク、型/プロトコル実装の不整合リスク、2.4.2 の release-age exclude が実際には web に効いていない不整合がある。片方に揃えるべき。

### 1.8 バンドル影響・ビルド設定

`internal/webui/dist/assets`（現ビルド）の実測:

| ファイル | raw | gzip |
|---|---:|---:|
| `index-DKvW0KxH.js`（メイン） | 299,958 B | 87,581 B |
| `index-BgKV4NGr.css`（全画面 CSS） | 32,774 B | 6,827 B |
| `code-editor-NXjshRc8.js`（CodeMirror 遅延） | 350,641 B | 114,420 B |
| `config-page-lp8nyM1q.js`（遅延） | 10,247 B | 3,736 B |
| `sqlite-page-WfbvTzNc.js`（遅延） | 15,810 B | 4,895 B |
| `code-editor/config-page/sqlite-page CSS` | 4,127 B | 1,574 B |
| 合計 | 713,557 B | 約 218,500 B |

- 良い点: ConfigPage / SqlitePage / CodeMirror を動的 import して遅延化しており（`shell.tsx:36-37`）、初期表示は約 95KB gzip と軽量。`internal/webui/dist/index.html` は 395B。
- 問題点: CodeMirror が raw 350KB（gzip 114KB）と支配的で、`@codemirror/lang-yaml` 単体で言語パッケージが重い。YAML 用に軽量ハイライタを使う選択肢もある。
- **F-43 [Low/Medium] 古いアセット残留**: `apps/web/.config/vite.config.ts:20-21` が `outDir: "../../internal/webui/dist"`, `emptyOutDir: false`。`.gitkeep` 保護のためとはいえ、ハッシュ付きアセットが再ビルドごとに蓄積し、`//go:embed all:dist` でバイナリを肥大化させ、古いチャンクが配信され続ける。ビルド前に `assets/` をクリーンするスクリプトまたは `emptyOutDir: true` + `dist/.gitkeep` を別途保持する運用が必要。
- 速度面: メイン 88KB gzip は妥当だが、ui-sdk/TanStack/uPlot を導入するとさらに増えるため、route 単位の code splitting と budget 監視が必要。

### 1.9 AGENTS.md 命名・コメント規律

- ファイル名: `kebab-case`（`auth-screen.tsx`, `code-editor.module.css` 等）、内部 TS の `_` 接頭辞（`_base64.ts`, `_webauthn.ts`, `_log-buffer.ts` 等）、ランタイムサフィックス（`client.client.ts`, `_passkey.client.ts`）はおおむね準拠。**問題なし**。
- コメント: 大半は公開 API の JSDoc（許可）またはテストの `// Arrange / Act / Assert`（許可）。例外は `apps/web/src/app.tsx:68` の `// エラーは bootError に保存済みです。` で、AGENTS.md の許可カテゴリ（外部クセ/ツール指令/公開 API/Issue リンク/テスト構造）に該当しない手順要約コメント。**F-44 [Low]**。それ以外のコメント違反は検出せず。

---

## 2. UI 挙動・状態正確性の不具合

### 2.1 認証・セットアップ・Passkey・OIDC・Perimeter

#### F-02 [Critical] OIDC ログインが必ず失敗する（実ブラウザ再現済み）

- UI: `apps/web/src/screens/auth-screen.tsx:181` が `props.clients.auth.oIDCLoginURL({ redirectTo: window.location.href })` を送る。`window.location.href` は `http://host/...` の**絶対 URL**。
- サーバー: `internal/auth/oidc.go:54-71` の `sanitizeRedirectTarget` は「`/` 始まりの相対パスのみ」許可し、`internal/auth/oidc.go:136-138` で `redirect_to must be a relative path` の `InvalidArgument` を返す。
- 実ブラウザ検証: OIDC を有効化した設定を投入してログアウトし「OIDC でサインイン」を押した結果、RPC は `400 {"code":"invalid_argument","message":"redirect_to must be a relative path"}`、画面に「入力内容が正しくありません。 (redirect_to must be a relative path)」が表示され、IdP へ遷移しない。
- テストも誤りを固定: `apps/web/tests/auth-screen.test.tsx:167-188` は `window.location.href` が `"http://localhost/"` のまま `redirectTo: "http://localhost/"` を呼ぶことを期待しており、サーバー制約と矛盾する。モックが実サーバーではなく `createFakeClients` なので検出できない。
- 修正: `redirectTo` は `window.location.pathname + window.location.search + window.location.hash`（相対パス）にする。ハッシュルートの復帰も保持できる。サーバーの `sanitizeRedirectTarget` は既に `//` とバックスラッシュを拒否しておりオープンリダイレクト対策はある。契約テスト（Go の `sanitizeRedirectTarget` と TS テストの共通ベクタ）を追加。

#### F-08 [High] Passkey 登録 UI が存在せず、ログイン機能が実質使えない

- `proto/motherbase/v1/auth.proto:152-153` に `PasskeyRegisterBegin/Finish`、`internal/auth/passkey.go:187-287` に管理者向け実装があるが、`apps/web/src` からこれらの RPC を呼ぶコードが無い（`grep -rn passkeyRegister apps/web/src` は 0 件。`packages/api/src/gen` の生成物のみ）。
- `apps/web/src/_webauthn.ts:153-258` に `parseCreationOptions` / `serializeRegistrationCredential` が実装されているが、**プロダクトコードから未使用**（tests からだけ参照）。ログイン用の `loginWithPasskey`（`_passkey.client.ts:10-34`）は存在。
- 結果: 管理者が Web UI から Passkey を登録する手段がなく、CLI にも passkey 登録コマンドがない（`internal/cli/cli.go` を grep して該当なし）。`passkeyEnabled` を有効にしても、RPC を直接叩くか DB に資格情報を入れない限り「パスキーでサインイン」は失敗する。M1 の「自前 Passkey 認証」として不完全。
- WebAuthn 変換自体の評価: base64url の padding 復元・challenge/allowCredentials の ArrayBuffer 化・`rawId`/`signature`/`authenticatorData`/`clientDataJSON`/`userHandle` の base64url 直列化は妥当（`_webauthn.ts:102-150, 261-285`、tests/webauthn.test.ts で検証）。ただし `parseRequestOptions` はサーバー JSON の `extensions` を無視し（`RawRequestOptions:32-38`）、`parseCreationOptions` は `authenticatorSelection`/`attestation`/`extensions` を無視するため、登録 UI を作る際は再検討が必要。`navigator.credentials.get` のユーザーキャンセル（`NotAllowedError`）も `describeError` で「予期しないエラーが発生しました: ...」という英語混じり表示になる（`_passkey.client.ts:24` は catch せずそのまま）。日本語の「パスキー操作がキャンセルされました」等へ変換すべき。

#### F-22 [Medium] セットアップ完了後の実サーバー挙動と UI/テストの契約不一致

- サーバー: `internal/auth/service.go:395-401` の `SetupAdmin` は `createSession` でセッション Cookie を返す（`Set-Cookie`）。したがってセットアップ直後の `GetAuthStatus` は `authenticated: true` になる。
- UI: `apps/web/src/app.tsx:83-86` の `handleSetupComplete` は「管理者を作成しました。作成したアカウントでログインしてください。」を `notice` に設定して `refreshAuth()` を呼ぶ。`refreshAuth` は `authenticated` なら `setNotice(null)`（`app.tsx:55-57`）。
- 実ブラウザ検証: セットアップ送信後、ログイン画面を経ずに直接 `#/overview` の Shell へ遷移し、通知は表示されなかった（`afterSetup: { url: ".../#/overview", hasShell: true, hasAuthHeading: false, hasNotice: false }`）。通知文「作成したアカウントでログインしてください」は実態と食い違う。
- さらに `refreshAuth` が失敗した場合: `setBootError(error)` するが `status` は旧未認証ステータスのまま非 null なので、`App` は `BootErrorScreen`（`when={status()}` が false のときのみ）を表示せず、古い `setupRequired: true` のセットアップフォームを再表示する。`bootError` は画面のどこにも出ず、成功通知だけが見える。`apps/web/tests/app.test.tsx:123-151` はこの「セットアップ画面に留まる」挙動をテストとして固定しており、実サーバーと矛盾。
- 修正: サーバーがセッションを張る仕様に合わせて、セットアップ成功時は即座に認証済み Shell へ遷移する（あるいはサーバー側でセッションを張らない）。`refreshAuth` 失敗時は `status` を破棄してエラー画面/再試行を表示する。テストは実サーバーと同じコントラクト（セッション発行あり）に更新。

#### F-09 [High] セッション失効（Unauthenticated）をアプリ全体で処理していない

- `_errors.ts:56-58` の `isUnauthenticatedError` はプロダクトコードで未使用（tests/errors.test.ts のみ）。
- `App` は起動時に一度 `getAuthStatus` を呼ぶだけ（`app.tsx:50-76`）。シェル滞在中にセッションが失効しても、各ページの RPC が `Code.Unauthenticated` を返し「認証が必要です。ログインしてください。 (authentication required)」等のエラーを表示するだけで、ログイン画面へ遷移しない。ユーザーはページごとのエラーを見続けるしかなく、手動リロード/ログアウト操作まで復帰できない。
- 修正: Connect インターセプタまたは共通エラーハンドラで `Unauthenticated` を捕捉し、`onRefreshAuth` を呼んで未認証画面へ戻す。同時多発 RPC は単一の refresh に集約。

#### F-27 [Medium] Perimeter モードの UI が実態と不整合（パスワードログイン・ログアウト）

- `AuthScreen` は `status.mode === "perimeter"` でも `status.passwordEnabled` が true ならパスワードフォームを表示し（`auth-screen.tsx:211-250`）、バナーには「認証は前段のプロキシーで行われます」と出る（`auth-screen.tsx:199-206`）。バックエンドの `PasswordLogin` はモードを確認せず `PasswordEnabled` のみ確認する（`internal/auth/service.go:406-413`）ため、設定で `password_enabled: false` を忘れると perimeter モードでもパスワードログインが有効なままになる。
- Perimeter 認証済みユーザーが「ログアウト」を押しても、`Logout` はセッション Cookie を消すだけで（`auth/service.go:453-465`）、次の `GetAuthStatus` は前段ヘッダ/CIDR で再認証され `authenticated: true` が返る。UI はログアウト成否をそのまま Shell 残留として扱い、ユーザーにはログアウトが効かないように見える（`shell.tsx:127-138`）。Perimeter モードではログアウトボタンを非表示/無効化し理由を説明するか、前段プロバイダー側のログアウト URL へ誘導すべき。

#### その他認証 UX

- **F-39 [Low/Medium]**: セットアップフォームにパスワード最小 8 文字・ユーザー名規則（`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`, `auth/service.go:38,378-380`）の事前表示が無く、`minLength` も無い。サーバーエラーは英語のまま「入力内容が正しくありません。 (password must be at least 8 characters)」「(invalid username)」と表示される。
- `auth-screen.tsx:254-280`: パスワード無効時に「または」の区切り線が表示され、フォームが無いのに「または」だけ残る（`passwordEnabled: false` かつ passkey/OIDC ありの場合）。
- LoginPanel の成功後 `onRefresh` が失敗すると `catch` でエラー表示するが、サーバーは既にセッションを発行しているため「失敗したのにログイン済み」状態になる（`auth-screen.tsx:150-161`）。再読み込み/再試行を促すか status を直接反映すべき。
- `LoginPanel` のパスキーはユーザー名入力欄を任意で使い分ける（空なら discoverable login）が、UI 上の説明が無く、ユーザー名を誤入力すると「対象が見つかりません」系になる。`placeholder="admin"` が常に入るため、空のまま discoverable を使いたいユーザーに伝わらない。
- ログイン/セットアップ成功時にパスワードをクリアしている点は良い（`auth-screen.tsx:50,155`）。

### 2.2 設定ページ（Config editor / diff / push / schema）

#### F-11 [High] 反映中の編集が応答で上書きされる / 再読込・競合リトライで編集が無警告で消える

- `apps/web/src/screens/config-page.tsx:160-212` `handlePush`: `busy` 中はボタンのみ disabled（`:390,398`）で、`CodeEditor` とメッセージ input は disabled/readOnly にならない（`:338-343, 376-384`）。ユーザーが反映待ちの間に YAML を編集すると、成功応答で `setYaml(nextConfig.yaml)`（`:175`）が走り編集内容を無言で破棄する。
- `loadConfig`（`:106-122`）は `setYaml(config?.yaml ?? "")` で常にサーバー内容へ置換。再読込ボタン（`:262-269`）と競合時の「最新の設定を再読込」ボタン（`:292-298`）はダーティ確認をしないため、未保存編集が 1 クリックで消える。
- ルーティングはハッシュ切替で `ConfigPage` をアンマウントするため（`shell.tsx:293-301`）、他画面へ移動しても未保存警告なしで編集が消える。
- 改善: 反映中はエディタ readOnly/disabled にするか、クリック時の `yaml` スナップショットを送信して応答後もユーザー編集を保持（サーバー正規化との差分表示）。ダーティ状態を保持し、再読込・ルート離脱時に確認（TanStack Router のブロッカーや `beforeunload` + アプリ内確認）。
- 付随バグ: 応答 `PushConfigResponse.config` が undefined のとき `handlePush` は `loaded` を更新せず、通知も `nextConfig?.revision ?? baseRevision` で旧リビジョンを表示する（`:172-195`）。実サーバーは通常 config を返すが、防御的には再取得すべき。`config-page.test.tsx:247-263` は `config` 無しの changed=true 応答で旧 `ベースリビジョン #6` のままになる挙動を固定している。
- 付随バグ: 検証（Diff）結果は valid=false でも結果カードを表示するが、`handlePush` は未検証/不正 YAML でもそのまま送信する（サーバー拒否に依存）。ボタンガード・「検証済みの内容と一致するか」の表示があると安全。

#### F-23 [Medium] スキーマダウンロードの Blob URL 即時 revoke とユーザーアクティベーション

- `apps/web/src/screens/config-page.tsx:214-240` は `URL.createObjectURL` → `anchor.click()` → 直後に `URL.revokeObjectURL(url)`（`:227`）。Safari/Firefox 系ではクリックのダウンロード開始前に revoke され失敗することがある。`setTimeout(() => URL.revokeObjectURL(url), 0)` 以上（Safari では数百 ms）遅らせるべき。テスト `config-page.test.tsx:219-227` は即時 revoke を期待して固定している。
- また `await getSchema({})` 後に `anchor.click()` するため、通信が長いとトランジェント・ユーザーアクティベーション（Chrome でも数秒）が切れ、ダウンロードがブロックされる可能性がある。取得ボタンクリック直後に同期実行するか、`showSaveFilePicker`/直接ナビゲーション等を検討。
- ダウンロードファイル名は `motherbase-schema-r{revision}.json`（`_config-diff.ts:41-43`）。`loaded()` が null のとき `r0` になる（実サーバーは rev0 があり得るので大きな問題ではないが、未読み込み時は `r0` は誤解を招く）。
- 設定画面から `mb pull` 相当の YAML ダウンロード/コピー導線が無い（エディタから手動コピーのみ）。スキーマをダウンロードしても、CodeMirror にスキーマ補完を接続していないため「JSON Schema 配信によるエディタ補完」（`docs/features.md:62`）の片翼しか満たさない。

### 2.3 ワークロード / 成果物 / ロールバック

#### F-07 [High] Web UI からの成果物アップロードが存在せず、UI から新規ワークロードをデプロイできない

- `proto/motherbase/v1/workload.proto:71-80` に `UploadArtifact`、`packages/api/src/_clients.ts:19` に `artifacts` クライアント、`tests/_fake-clients.ts:210-213` にスタブがあるが、`apps/web/src` に `uploadArtifact` の呼び出しが無い。
- `WorkloadsPage` は一覧・成果物一覧・ロールバックのみ（`apps/web/src/screens/workloads-page.tsx`）。`ConfigPage` の `pushConfig` は常に `artifactDigests: {}` を送る（`config-page.tsx:170`）。
- 帰結: 設定 YAML に新しい js-isolate/wasm-isolate ワークロードを追加しても、`mb push`（CLI）で成果物をアップロードして `artifact_digests` を渡さない限り、サーバーは `missing_artifact` のまま（`internal/control/config_server.go:548-560`）。`docs/features.md:12,13` は「Web UI からのビルド済みアーティファクト直接アップロード」「過去世代を保持し、ワンクリックで直前バージョンへ切り戻し」を掲げ、M1（`docs/roadmap.md:14`）もアーティファクト世代管理＆ロールバックを対象とする。UI からはアップロード不可で、実質 CLI 専用。
- 既存の稼働中ワークロードのロールバックは可能だが、その前段のアップロード/デプロイが UI に無いのは M1 の機能欠落。
- 修正: WorkloadsPage にアップロードフォーム（`UploadArtifact`、ファイル/メディアタイプ、成功後に一覧更新、世代表示）、およびアップロード後に `PushConfig` へ該当 `artifactDigests` を渡して有効化する導線を追加。Connect の unary 256MB 制限（`internal/control/http.go:33` `WithReadMaxBytes(256<<20)`）とクライアントのメモリ使用に注意し、サイズ事前チェック/警告を入れる。

#### F-25 [Medium] ロールバック UI のセマンティクスと無効化条件

- 「ワンクリックで直前バージョンへ切り戻し」に対し、実際は「ロールバック…」→ モーダルで select（既定は「直前の世代（自動選択）」）→「ロールバックを実行」の 3 操作（`workloads-page.tsx:314-321,470-525`）。確認は安全上妥当だが、ワンクリック導線（行/詳細から即直前へ戻すボタン + Undo トースト等）や、成果物行からの直接「この世代へ戻す」が無い。
- 無効化条件は `workload().activeGeneration <= 0n` のみ（`:317`）。`activeGeneration === 1n` で過去世代が無い場合もボタンは有効で、モーダルには「直前の世代（自動選択）」だけが表示され、実行するとサーバーが `no previous artifact generation` の NotFound を返す（`internal/artifacts/artifacts.go:228-244`）。`rollbackOptions()` が `value === 0n` のみのときは事前に無効化するか「戻せる世代がありません」と表示すべき。テスト `tests/workloads.test.ts:120-132` は「古い成果物がなければ直前の世代だけを返す」としており、この UX 不備を許容している。
- ロールバック後の通知文言は「web を直前の世代へロールバックしました。」（`generation===0n` 時）で、実際に選ばれた世代番号を出さない（サーバー応答の `activeGeneration` はあるがメッセージに使うのは `generation===0n` 分岐でない場合のみ）。どの世代になったか不明。改善推奨。
- 一覧に検索/並び替え/自動更新が無く、`pending` 状態は手動更新まで古いまま。運用画面としては status の定期更新や最終更新時刻の明示が欲しい（Overview はメトリクスのみ 3 秒ポーリング、ワークロードは初回取得のみ `overview-page.tsx:129-148`）。

#### F-24 [Medium] ワークロード空状態の CLI コマンド例が誤っている

- `apps/web/src/screens/workloads-page.tsx:218-220` は `mb push --config motherbase.yaml` を案内。実際の CLI は `-f/--file`（`internal/cli/cli.go:64-71`: `File string short:"f" name:"file" default:"motherbase.yaml"`）で、`--config` フラグは存在しない。ユーザーがコピペするとエラーになる。
- あわせて空状態の説明は「設定ファイルに定義し `mb push` で…」のみで、設定例・ワークロード runtime 種別・Binding/トリガー/公開範囲の説明やドキュメントへのリンクが無い（Overview 空状態も同様）。「Binding・アプリランタイムのドキュメント発見性」が低い。

#### 表示・アクセシビリティ

- 一覧の行クリック（`workloads-page.tsx:260-264`）は `<tr onClick>` のみでキーボード操作不可、`aria-selected` を `role="row"` 相当の `<tr>` に付けているが選択可能グリッドのセマンティクスがない。名前セルの `<button>` で代替可能だが、行全体のクリック affordance とキーボードが不一致。F-32 系のアクセシビリティ指摘に含める。
- 「有効ダイジェスト」は `title` 属性にフル値を入れて 12 桁短縮表示（`:284-285`）。タッチ/スクリーンリーダーでは title が読みにくく、コピー手段もない。詳細カードにはフル表示あり（`:346-350`）なので、クリックでコピー等があると良い。

### 2.4 SQLite 画面

#### F-12 [High] クエリ/Exec 実行中の DB 切替・切断で結果が混ざる

- `handleSelectDatabase`（`sqlite-page.tsx:125-137`）は `busy` 中でも実行可能で、`setSelectedName` の後、`setQueryResult(null)` / `setExecResult(null)` / `setResultKind(null)` にリセットする。しかし `runQuery`（`:139-173`）と `executeWrite`（`:175-197`）は応答到着時に `selectedName()` が開始時 DB と一致するか確認せず `setQueryResult` / `setExecResult` / `setResultKind` を更新する。
- 帰結: DB A でクエリ実行 → 実行中に DB B を選択 → 応答が返ると DB B の画面に DB A の結果が表示される。Exec も同様に、DB A への破壊的書き込み完了後に DB B の画面へ「Exec が完了しました」と表示される。`busy` は DB 切替で解除されないため、応答が返るまで B 上で Query/Exec 不可のままになる。
- `loadTables` は `selectedName() === database` ガードがある（`:84-94`）が、クエリ/Exec には無い。S3 と同型のバグ。TanStack Query の key（db 名）+ cancellation、またはリクエスト世代/対象名ガードを追加すべき。
- 削除中に DB を切り替える/クエリ中の DB を削除するケースも同様に結果が宙に浮く（`handleSelectDatabase` は削除ボタンを disabled にしない）。

#### F-13 [High] 破壊的 Exec 確認が先頭キーワード判定のみで回避可能

- `apps/web/src/_sqlite.ts:1,40-48`: `DESTRUCTIVE_KEYWORDS = {ALTER, DELETE, DROP, REPLACE, TRUNCATE, UPDATE}` のみ。先頭コメント（`--` / `/* */`）を剥がした最初の英字トークンだけで判定する。
- 以下は確認ダイアログを出さずに `executeWrite` へ進む（`sqlite-page.tsx:199-221`）:
  - `WITH cte AS (...) DELETE FROM users`（SQLite は WITH の後に DELETE/UPDATE/INSERT を書ける）
  - `INSERT OR REPLACE INTO ...`（先頭が INSERT）
  - `PRAGMA ...`（`writable_schema` 等）、`ATTACH DATABASE ...`、`DETACH`、`VACUUM`、`REINDEX`、`CREATE TABLE`、`DROP` を `EXPLAIN` で包む等
- バックエンドは単一ステートメント検証のみで Exec は任意の単一文を実行する（`internal/data/sqlitedb/sqlitedb.go:450-487`, `sql.go:14-45`）。`; DROP ...` のような複数文は拒否されるが、上記単一文件は通る。
- UI 文言は「破壊的な Exec は確認ダイアログを表示します」（`sqlite-page.tsx:552-554`）と保証しているため、実装と乖離。また INSERT/UPDATE の区別なく Exec ボタン自体は常に危険色（`:544-551`）で、すべての Exec に確認を出すか、安全な判定（SQL パーサ/サーバー側での分類）を導入すべき。テスト `tests/sqlite.test.ts:33-99` は単純な先頭キーワードのみ固定している。

#### テーブルクリック / 結果 / 削除保護

- **F-45 [Medium] テーブルクリックは SELECT 文をエディタに挿入するだけで実行しない**（`sqlite-page.tsx:254-257`、カード副題「クリックすると SELECT 文をエディターに読み込みます」）。動作は誠実に説明されているが、「テーブル閲覧」を期待してクリックしたユーザーはもう 1 回「Query 実行」を押す必要がある。`docs/features.md:29` の「Web UI 上でのテーブル閲覧・SQL 実行・データ編集」に対して、テーブルを開いて即データ表示・編集できる UX は未実装（Exec 直打ちのみ）。ワンクリックでクエリ実行＋結果表示、結果セルからの編集/追加/削除フォーム等を推奨。
- 結果セルは `row[index()] ?? "NULL"` で表示（`sqlite-page.tsx:608-619`）。`formatCell(null)` が `"NULL"` 文字列を返すため、実際の文字列 `"NULL"` と SQL NULL が区別できない（`_sqlite.ts:67-86`）。表示上は軽微だが、CSS で NULL を斜体/色分けする等、型情報を保持すべき。
- 削除保護: `database().deletionProtection` で削除ボタン disabled + バナー説明、`force: false` 固定、サーバー側でも `FailedPrecondition`（`internal/data/sqlitedb/sqlitedb.go:494-514`）。**ここは仕様通りで良好**。モーダルの削除確認・エラー・成功テストもある（`tests/sqlite-page.test.tsx:~250-330`）。
- テーブル取得エラー時に ErrorState と「テーブルがありません」EmptyState が同時表示される（`sqlite-page.tsx:472-494`。`tablesError` があっても `!tablesLoading()` で内側 Show が EmptyState を出す）。S3 のオブジェクト取得エラーでも同様（`s3-page.tsx:433-455`）。エラー時に「データが空」と誤認させるため、エラー時は EmptyState を出さない（`when={!tablesError() && ...}`）。**F-35 [Medium]**。

### 2.5 シークレット画面

#### F-17 [Medium] シークレット名プレースホルダがサーバー規則違反（実質 最初の入力例が失敗する）

- UI プレースホルダ: `apps/web/src/screens/secrets-page.tsx:180` `placeholder="例: database_password"`（小文字・アンダースコア）。
- サーバー規則: `internal/secrets/secrets.go:46,228-234` `^[A-Z_][A-Z0-9_]*$`（大文字英数字・アンダースコア、先頭 `[A-Z_]`）。小文字は `InvalidArgument`「入力内容が正しくありません。 (secrets: invalid secret: invalid name "database_password")」となる。
- テストはモックのため成功を固定: `tests/secrets-page.test.tsx` は `db_password` で保存成功を期待、`_fake-clients.ts:194-207` は名前検証しない。
- UI に大文字規則の説明・クライアント検証・大文字変換/警告が無い。プレースホルダを `DATABASE_PASSWORD` に直し、`pattern`/説明を追加すべき。
- その他のシークレット画面: 値は `type="password"` + `autocomplete="new-password"`、保存成功後クリア（`secrets-page.tsx:70,196`）、DOM に値を再表示しない点、削除確認モーダルは良好。ローテーションは同名保存の説明があるが、既存名を選択する UI（datalist/ドロップダウン）が無く、名前を覚えて手入力する必要がある（改善余地）。

### 2.6 ログ画面

#### F-14 [High] FATAL フィルタがサーバーで必ず拒否される（実ブラウザ再現済み）

- UI はレベル選択に `debug/info/warn/error/fatal` を提供（`logs-page.tsx:236-242`）、ラベル変換も FATAL を持つ（`_labels.ts:89-94`）。
- サーバー `normalizeLevel` は `"" / DEBUG / INFO / WARN / ERROR` のみ許可し、それ以外は `InvalidArgument("invalid log level")`（`internal/logging/service.go:51-59`、ListLogs/WatchLogs で使用 `:83,126`）。
- 実ブラウザ検証: FATAL を選び「履歴を取得」→「入力内容が正しくありません。 (invalid log level)」。
- 修正: サーバーが FATAL/TRACE をサポートするか、UI から FATAL を削除する（ラベル辞書は残しても選択肢からは外す）。サーバー側で任意のレベルを扱えるなら `normalizeLevel` の許可リストを拡張する。`logs-page.tsx:218-242` のテストは標準レベルしか送っておらず未検出。

#### F-15 [Medium] ログのライブ開始の競合・二重ストリームの可能性

- `LogsPage` の `handleToggleLive`（`logs-page.tsx:130-145`）はフィルタ変更時に `await loadHistory()` してから `startLive()` する。この間、ライブ開始ボタンは disabled/処理中にならず（`:267-273`）、ダブルクリックや連続クリックで `loadHistory` と `startLive` が並行実行される。`loadHistory` 自体も世代管理・AbortController を持たず、遅い旧応答が新しい履歴を上書きし得る。
- `LogStreamManager.start()`（`_log-buffer.ts:193-205`）は既存の `run()` を止めずに `active = true` を再設定して新しい `run()` を起動する。旧 `run()` が `retry` 待機中なら `retryResolve()` で起きるが、旧 `run()` のループ条件は `while (this.active && !this.disposed)` であり、新 `start` が `active` を true に戻しているため、旧ループが再バックオフ/再接続へ進む余地がある。実際の `connect-web` 中断は通常 `AbortError`/`ConnectError canceled` を投げて `isAbortLike` で `return` する（`:286-291）が、`async *` が `done: true` で正常終了するケース（テストの `hangUntilAbort` 等）では旧 run が二重に残る。`runId` 世代を持たせ、`stopInternal` で古いループの復帰を無効化すべき。
- テスト `logs-page.test.tsx:182-307` は単一クリックの直列シナリオのみ。ダブルクリック/並行 `loadHistory` は未テスト。
- 再接続: `reconnectDelay` は指数バックオフ（`_log-buffer.ts:86-94`）だがジッターなし。また受信 1 件ごとに `this.attempt = 0` をリセットする（`:276`）ため、「1 件配信→切断」を繰り返すと毎回 1 秒間隔で永久再試行になる。安定時間ベースのリセット（例: 接続継続 10 秒後にリセット）やジッターを推奨。
- 再接続バナーは `retrySeconds` を状態変更時のみ計算しカウントダウンしない（`logs-page.tsx:181,284-291`）。「N 秒後に…」と表示したまま N 秒経過する。

#### F-16 [Medium] ログの高頻度更新で性能劣化 / 仮想化・自動追尾なし

- `LogsPage` は `onEntries` で 1 エントリ受信ごとに `setEntries(prev => mergeLogEntries(prev, received, 500))` を呼ぶ（`logs-page.tsx:62-65`）。`mergeLogEntries` は毎回 Map 構築 + 全件 BigInt ソート + 配列複製を行う（`_log-buffer.ts:10-40`）。500 件を超えると毎回配列全走査。Pacer やバッチ処理が無く、高頻度ログでメインスレッドを圧迫する。Solid 2 / TanStack Pacer / 仮想スクロールを前提とした tech_stack の狙いに反する。
- 表示は `<ol>` に 500 件をそのまま For 描画（`logs-page.tsx:349-390`）、最大高さ 560px のスクロール領域（`logs-page.module.css:22-30`）だが、仮想化なし。新着ログ追加時に自動スクロール（末尾追尾）や「最新へ」ボタンが無く、ユーザーが下へスクロールしないと新着が見えない。live の「追尾」としての体験を損なう。
- `loadHistory` は仕様どおり `limit: 200` で最新 200 件を取得（`:79-86`）、`WatchLogs` のバックログは afterId 以降をストリーム。サーバー側 `WatchLogs` は最大 1000 件バッチで送る（`internal/logging/service.go:15,145-171`）が、UI は受信 1 件ずつ処理する。
- ちなみに dedup・ID 昇順・500 件上限・アンマウント時 dispose は実装されテストもある（`tests/log-buffer.test.ts`, `tests/logs-page.test.tsx:305-307`）。**この基盤部分は良好**。改善は batching/仮想化/自動追尾に集中すべき。

#### その他ログ

- 初期表示の履歴取得は「検索クエリ」をサーバーへ送り（`listLogs` query）、さらに画面では `matchesLogQuery` で再フィルタする（`:157-164`）。WatchLogs には query が無いためクライアント側フィルタが必要だが、履歴側は二重フィルタになり、サーバー検索とクライアント検索の大文字小文字/属性対象の意味が完全一致している保証がない（サーバー `store.QueryLogs` の実装依存）。`matchesLogQuery` は message/source/workload/level/attrsJson 全体の部分一致で、サーバー検索の仕様（おそらく FTS/部分一致）と異なると、ライブと履歴で結果が変わる。テストはモック。
- ワークロード選択肢の `listWorkloads` 失敗を無言で握り潰し、選択肢を空にする（`logs-page.tsx:98-105`）。ユーザーに理由が伝わらない。
- `levels` 欄の select は `<option value="debug">DEBUG</option>` 等で表示は大文字だが値は小文字。サーバーは大文字化するので DEBUG/INFO/WARN/ERROR は動く。FATAL のみ拒否。
- ライブ接続エラー時のバナーには `describeError(caught())` が英語生メッセージで入る（`:288-290`）。テストは `stream broke` 表示を確認（`logs-page.test.tsx:353-354`）しており、日本語 UI に英語詳細を出す仕様を固定している。

### 2.7 KV / リース画面

#### F-18 [Medium] リース TTL 0 / 空が UI では有効扱い、サーバーでは拒否

- `apps/web/src/_kv.ts:4-15`: `parseTtlInput("")` と `"0"` は `0n` を返す。
- KV の Set は TTL 0 を「無期限」として許容しサーバーも `ttlDuration(seconds, true)`（`internal/data/kv/service.go:140`）なので良い。しかし LeaseAcquire/LeaseRenew はサーバーが `allowZero=false` で `ttl_seconds must be positive` を返す（`service.go:89-94, 182, 211`）。
- UI はリース TTL 検証メッセージも「0 以上の整数（秒）」（`kv-page.tsx:193-198, 239-244`）と誤っており、既定値 `"30"` を消して 0/空にするとサーバーエラー「入力内容が正しくありません。 (ttl_seconds must be positive)」になる。リースは `>=1` 必須としてクライアント検証・文言を修正すべき。テスト `tests/kv-page.test.tsx:180-186` も TTL "bad" のみで 0 を検証していない。

#### F-19 [Medium] リース取得失敗で保持中のリース情報が消える / 更新失敗で古い「保持中」表示が残る

- `handleAcquire` が `response.acquired === false` のとき `setLeaseInfo(null)` を実行する（`kv-page.tsx:205-211`）。既にリース X を保持中に別リース Y の取得を試みて失敗すると、X の `leaseId` を失い、画面の「更新」「解放」ボタンも disabled になり、X を UI から renew/release できなくなる（サーバー側では TTL 満了まで保持されたまま）。保持中のリースがある場合は別リース取得を許可しないか、既存 `leaseInfo` を保持すべき。
- `handleRenew` が `renewed: false` のとき `leaseInfo` を残したまま「リースの更新に失敗しました。期限切れまたは失効した可能性があります。」と警告する（`:253-260`）。画面には「保持中」バッジと古い有効期限が残り、実際には失効している状態と矛盾する。失敗時は leaseInfo をクリアするか「要確認」状態にする。`handleRelease` の `released: false` も同様に「保持中」のまま（`:291-298`）。
- テスト `tests/kv-page.test.tsx:~160-280` は各失敗後に再度同じ入力を再実行して成功させる流れで、保持中リースの維持は検証していない。

#### F-20 [Medium] KV のバイナリ値が UTF-8 非対応で破損する

- `kv-page.tsx:98` / `124` は `bytesToText` / `textToBytes` を無条件使用。`_base64.ts:39-45` の `TextDecoder()` は既定で非 fatal のため、非 UTF-8 バイト列（例: `0xff 0x00`）を取得すると U+FFFD 置換文字列で表示される。
- その表示値のまま「保存」を押すと、U+FFFD の UTF-8 バイト列に置き換えてサーバーへ保存し、元データを破壊する。プロトコルは `bytes value`（`proto/kv.proto:10,17`）で任意バイト列を想定、機能一覧も汎用 KVS。UI は「値は UTF-8 テキストとして送受信します」と断ってはいる（`kv-page.tsx:316-318`）が、取得が成功したように見えるため危険。非 UTF-8 を検出したら Base64 表示/編集モードに切替え、保存時はバイナリとして送るか、UTF-8 モードで再保存不可にする。`TextDecoder("utf-8", { fatal: true })` で検出可能。
- KV には名前空間・キーの一覧 API が無く（`proto/kv.proto` に List なし）、UI もフリーテキスト入力のみ。存在する名前空間は設定 YAML を読まないと分からず、placeholder は `cache`/`jobs`（`kv-page.tsx:359,490`）。UX 上、名前空間候補を設定から取得する API 追加が望ましい（M1 の範囲では API 拡張が必要）。
- KV の取得結果は `getResult` に保持され、入力欄を変えても古い取得結果が表示され続ける（`getResult` は取得時のみ更新、入力変更でクリアしない）。同じく削除モーダルは `kvNamespace()`/`key()` のライブ値を表示（`:631-633`）しており、モーダル表示中に背景フィールドを編集できないようフォーカストラップされているが、`deleteTarget` のようにスナップショットすべき（他のモーダルは target signal にスナップショットしており一貫性がない）。

### 2.8 S3 画面

#### F-10 [High] 非同期競合でバケット切替後に一覧が空/ローディング固着、署名 URL が別バケットに表示

- `loadObjects`（`s3-page.tsx:72-93`）は先頭で無条件に `setObjects(null); setObjectsError(null); setObjectsLoading(true);` を実行し、応答適用と `finally` の loading 解除だけを `if (selectedBucket() === bucket)` でガードしている。
- `handleUpload` 成功後（`:228`）と `handleDelete` 成功後（`:268`）は、それぞれ開始時に捕捉した旧バケット名で `await loadObjects(target.bucket, prefixInput().trim())` を呼ぶ。ユーザーがアップロード/削除の通信中に別バケットへ切り替えると:
  1. 新バケットの表示が完了している所へ旧バケットの `loadObjects` が割り込み、`setObjects(null)` と `setObjectsLoading(true)` を実行。
  2. 旧バケット応答はガードで無視され、`finally` もガードで loading を false にしない。
  3. 新バケットの画面は **objects=null, loading=true のまま永久に「オブジェクトを取得しています…」** となり、別操作で再取得するまで復帰しない。
- 同様に、`selectBucket` で `objects=null` にした後、旧バケットの遅延応答や、`loadBuckets` の再読込（`:95-119`）と `selectBucket` の競合でも loading state が不整合になり得る。
- `handleSignedUrl`（`:146-173`）は `selectedBucket()` / object key のガードが無い。別バケットへ切り替えた後に旧バケットの署名 URL 応答が返ると、新バケットの画面に旧バケットの署名 URL パネルが表示される（表示名は `current().bucket` なので古い bucket 名が見えるが、操作文脈と不一致）。
- `handleUpload` もバケット切替を防がない。新バケット表示中に旧バケットへアップロード完了し、新バケットのアップロード入力欄をクリアする（`setUploadKey("")` 等、`:218-223`）。ユーザーは新バケットへアップロードしたつもりが旧バケットへ入る/入力が消える。
- テスト `tests/s3-page.test.tsx` は単一バケット選択の逐次処理のみで、バケット切替中の競合をカバーしない。
- 修正: `loadObjects` の開始時状態変更もガード/対象トークン管理下に置くか、リクエストごとにローカルに読み込み、`selectedBucket` 一致時のみ反映。AbortController/世代番号を導入。`handleUpload`/`handleDelete` 完了後の一覧更新は現在選択中のバケットなら現在の prefix で、対象が変わっていたら何もしない（通知のみ）。署名 URL は `bucket`/`key` を `signedUrl` に含め、`selectedBucket`/選択行と一致しない場合は非表示にする。アップロード・署名中はバケット切替を許可するなら明示的にキャンセル/無効化。

#### S3 その他

- **F-37 [Low/Medium] アップロード**: コンテンツタイプは成功後も保持される（`uploadKey`/`uploadText`/`file` はクリアするが `uploadContentType` はクリアしない、`s3-page.tsx:218-223`）。別ファイルに前回の Content-Type が誤って適用される恐れ。ファイル選択時はテキスト欄が黙って無視される（`:198-211`）ため、両方入力すると紛らわしい。ファイルサイズは client 側で一切チェックせず `await file.arrayBuffer()` で全読み込み（`:202`）。サーバー上限 512MiB（`internal/data/s3/sigv4.go:28`）だが、巨大ファイル選択時にタブがフリーズ/OOM し得る。事前サイズ警告/上限チェック、あるいは「小さいファイルのみ」を明確な上限付きに。
- `close` した署名 URL は `setSignedUrl(null)`、削除成功時は該当 key の署名 URL を閉じる（`:265-267`）— 良好。URL は長いので表示は `word-break: break-all`、ただし**コピーボタンが無い**（`:517-543`）。署名 URL は 5 分（300 秒）と短く、手動コピーが必要。コピー導線と残り時間表示があると良い。
- プレフィックス入力は「一覧を更新」を押すまで反映されない（`s3-page.tsx:407-430`）。変更時に debounce 自動更新か Enter 対応があると良い。バケット切替で `uploadKey` 等がリセットされない（別バケットに前回のキーが残る）。`selectBucket`（`:125-137`）でフォームをリセットすべき。
- バケット一覧・オブジェクト一覧の取得エラー時は ErrorState と EmptyState が併存（F-35、`:433-455`）。

### 2.9 Overview / ポーリング

#### F-21 [Medium] 3 秒ポーリングの重複・順序逆転・アンマウント後続行

- `overview-page.tsx:129-148`: `setInterval` で 3 秒ごとに `poll()` を呼ぶ。`poll` は `disposed` を開始時に見るだけで、`await fetchMetrics()` 完了後は `disposed` を再確認しない。
- `fetchMetrics()` は前回呼び出しの完了を待たない（`:86-101）。サーバーが遅い/不安定な場合、3 秒以内に複数リクエストが重なり、応答順が逆転すると古いメトリクスで上書きし、`setHistory(appendHistory(...))` に重複/順不同サンプルが入る。手動「すべて更新」（`:150-154`）と interval のポーリングも同様に競合する。
- アンマウント後も進行中 fetch が完了すれば `setMetrics`/`setHistory`/`setMetricsError` が呼ばれる（Solid の dispose 済み signal は通常無害だが無駄な通信・状態更新）。`AbortController` を渡していないためリクエストもキャンセルされない。
- `handleRefresh` は `Promise.all` の 3 関数が内部で catch するため reject しないが、`setRefreshing(false)` はコンポーネント生存中のみ意味を持つ。
- テスト `overview-page.test.tsx:210-245` は単純な順次タイマー進行のみで、遅延応答や重複をテストしない。TanStack Query 導入または in-flight フラグ/AbortController/世代番号で解決。

### 2.10 その他状態・表示の不整合

- **F-31 [Medium] ハッシュルーティング / 404 / タイトル / フォーカス**:
  - `_routing.ts:82-87` の `parseHash` は未知ルートを `overview` にフォールバックするが、URL のハッシュは残す。実ブラウザ検証: `#/does-not-exist` → 見出し「概要」、`window.location.hash` は `#/does-not-exist` のまま、`document.title` は `MotherBase` のまま。
  - 未知ルートの 404 画面・URL 正規化（`history.replaceState` で `#/overview`）が無い。`onSettled` の初期正規化は `!window.location.hash.startsWith("#/")` のときのみ（`shell.tsx:71-79`）。
  - `document.title` をルートごとに更新していない。ナビゲーション時に `main` へフォーカス移動/ライブ領域通知/スクロールリセットを行わない（スキップリンクはあるが `shell.tsx:142-151`、リンククリック後はフォーカスがリンクに残り、スクロール位置も維持される）。ハッシュ back/forward 自体は `hashchange` リスナー（`shell.tsx:66-73`）で動作するが、履歴スタックに未知ルートが残る。
  - `internal/webui` は SPA フォールバックを持つが、`internal/control/http.go:148-154` の `handleUI` は `/`・`/index.html`・`/favicon.ico`・`/assets/` 以外を JSON 404 にするため、直接 URL `/workloads/example` 等の SPA パスは開けない（ただしアプリはハッシュルーティングのみなので実害は限定）。`/favicon.ico` が存在しないと `webui` ハンドラが `index.html` を 200 で返す（F-29）。
- **F-40 [Low] ErrorBoundary 不在**: `Shell` の遅延 import（`shell.tsx:36-37`）は `lazy(() => import(...))` の reject や描画例外を捕捉する ErrorBoundary がなく、チャンク読込失敗（デプロイ直後のキャッシュ不整合等）で画面全体が壊れる可能性がある。`<Loading>` は fallback のみ。ErrorBoundary + 再試行/再読込導線を追加。
- **F-41 [Low] 未使用エラー判定・死んだ WebAuthn 登録コード**: `isUnauthenticatedError`（`_errors.ts:56-58`）はテストのみ、`parseCreationOptions`/`serializeRegistrationCredential`（`_webauthn.ts:153-258`）はテストのみ。カバレッジ上は通るがプロダクトでは未使用（F-08, F-09 と関連）。
- **F-46 [Low] 秘密名・バケット/DB 名の placeholder の一貫性**: シークレットは小文字で誤り（F-17）。KV/S3/Config の placeholder は妥当だが、KV/S3 の入力に `autocomplete="off"`/`spellcheck={false}` が無く、ブラウザ補完/スペルチェックが誤動作する可能性（`kv-page.tsx:354-401`, `s3-page.tsx:570-605`）。
- **F-47 [Low] `formatTimestamp` はローカルタイム表示でタイムゾーン表記なし**（`_format.ts:99-117`）。ログ・監査で時刻を相対比較する際に TZ が分からない。`Intl.DateTimeFormat` で明示的にタイムゾーン表示するか UTC 切替を検討。`formatExpiry` の `expiresAt` は RFC3339Nano で小数秒付きだが、`new Date()` が解釈できない環境では生文字列表示にフォールバックする（軽微）。

---

## 3. セキュリティ（UI 観点）

### 3.1 良い点（確認済み）

- **XSS 耐性**: `apps/web/src` に `innerHTML`/`outerHTML`/`insertAdjacentHTML`/`document.write`/`eval`/`new Function` は検出されず（grep 0 件）、ログメッセージ・属性 JSON・SQL 結果セル・設定 YAML/差分・秘密名・バケット/オブジェクトキーはすべて JSX テキストノード経由でエスケープされる（例: `logs-page.tsx:382-384`, `sqlite-page.tsx:613-615`, `config-page.tsx:86-88`）。
- **トークン保存**: 認証は HttpOnly セッション Cookie（`internal/auth/service.go:191-207`、`SameSite=Lax`、`Secure` は https PublicURL で自動有効化 `internal/app/control.go`）。`localStorage`/`sessionStorage`/`document.cookie` を UI から使っていない。Connect トランスポートは `credentials: "same-origin"`（`client.client.ts:8-12`）。
- **CSRF**: すべての ConnectRPC は JSON/proto の POST で、`SameSite=Lax` Cookie はクロスサイト POST に付かない。CORS デフォルトは `*` だが `allow_credentials: false` で資格情報付き cross-origin はブラウザが拒否。OIDC callback は state 検証あり（`internal/auth/oidc.go:199-203`）。UI からの `Logout` も Connect POST。
- **オープンリダイレクト**: サーバーの `sanitizeRedirectTarget`（`oidc.go:54-71`）は相対パスのみ・`//` 拒否・制御文字拒否。UI の OIDC バグ（F-02）は安全性ではなく機能不全。S3 署名 URL はサーバー生成で `BaseURL` 検証済み（`internal/data/s3/s3.go:76-81`, `sigv4.go`）、UI は `rel="noopener noreferrer"` + `target="_blank"` で表示（ただし href はサーバー値を信頼する前提）。
- **機密表示**: シークレット値は API が返さず UI も表示しない（`confirm` せず一覧はメタデータのみ）。パスワード入力は `type="password"`、`autocomplete="new-password"`/`current-password`、成功後クリア。セットアップトークンも `type="password"`, `autocomplete="off"`。
- **フォーム autocomplete**: 認証・シークレットは適切に設定されている（`auth-screen.tsx:80,96,111,224,238`, `secrets-page.tsx:181,196`）。

### 3.2 リスク / 不備

- **F-28 [Medium] CSP 互換性が無い**: ゲートウェイは任意の `Content-Security-Policy` を配信できる（`internal/gateway/security.go:175-177`、設定例 `configspec.security_headers.content_security_policy`）が、既定値は空（`security.go:43-47`）で UI 側に CSP メタも無い。仮に運用者が `default-src 'self'` のような厳格 CSP を設定すると:
  - `overview-page.tsx:63` がインライン `style={{ width: ... }}` を設定（React/Solid は `style` 属性を直接付与）→ `style-src 'unsafe-inline'` 無しでプログレスバーの幅が効かず、違反レポート/ブロック。
  - CodeMirror の `EditorView.theme` は `style-mod` が動的に `<style>` 要素を head へ挿入（`node_modules/.pnpm/.../style-mod.js:125` で `doc.createElement("style")`）→ インラインスタイルとしてブロックされ、エディタのテーマ/選択/ガターが壊れる（CodeMirror は CSP nonce の注入 API を標準では持たない）。
  - 設定スキーマの Blob URL ダウンロード（`config-page.tsx:219-226`）はブラウザ/ポリシーによっては `blob:` の扱いに影響され得る（要実機検証）。
  - 推奨: 既定 CSP テンプレートを用意し、UI のインライン style をクラス/CSS 変数等に置換、CodeMirror を許容する `style-src 'self' 'unsafe-inline'` の明示または独自 CSS テーマの非注入化を設計に反映。CSP 違反を検出する Playwright テストを追加。
- **F-29 [Medium] Web UI 配信ヘッダー・キャッシュ・アセットフォールバック**:
  - `internal/webui/webui.go:29-52` は `http.ServeFileFS` に任せており、`Cache-Control` ヘッダーが無い。`index.html` に `Cache-Control: no-cache`/`no-store` が無いとアップグレード後に古い index がキャッシュされ、古いハッシュ付き JS を参照して 404 になる（しかも後述の通り JS 404 が index.html を返す）。ハッシュ付き `/assets/*` には `Cache-Control: public, max-age=31536000, immutable` を付けるべき。
  - 存在しない `/assets/xxx.js` は `lookupRegularFile` が失敗し `index.html` を 200（`text/html`）で返す（`webui.go:44-51`）。`X-Content-Type-Options: nosniff`（ゲートウェイで付与）と相まって MIME エラーになるが、原因が分かりにくく、古いキャッシュ/アセット残留の影響を拡大する。`/assets/` と `/favicon.ico` はファイルが無ければ 404 を返すべき。
  - `favicon.ico` が存在しないのに `handleUI` が `webui` へ渡し、`index.html` が返る（`internal/control/http.go:148-154`）。
  - ゲートウェイは全レスポンスに `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY` 等を既定付与（`security.go:43-47,164-180`）する点は良いが、`webui.Handler()` 単体利用時はヘッダー無しなので注意。
- **F-30 [Medium] エラー表示で内部/英語メッセージをそのまま露出**: `describeError`（`apps/web/src/_errors.ts:33-53`）は `ConnectError.rawMessage` を常に `「日本語コード説明 (rawMessage)」` で連結する。
  - 例: 実ブラウザ検証で `入力内容が正しくありません。 (invalid log level)`、`(redirect_to must be a relative path)`。シークレット名不正時は `(secrets: invalid secret: invalid name "database_password")` のように内部パッケージ名/値まで露出し得る。
  - `Internal`/`Unknown` でもサーバー実装が詳細を返した場合にそのまま表示される。Go 側は概ね汎用メッセージだが、SQLite の `sqlitedb: ...` や S3 の内部エラー詳細が含まれる経路がある。ユーザー向け日本語メッセージをコード別に統一し、rawMessage はログ（開発時のみ）に留めるか、サニタイズした detail にするのが望ましい。
  - 情報漏洩の重大度は低〜中（認証情報や秘密値そのものは出ない）だが、UX と日本語一貫性の面で明確な問題。テストが「rawMessage を出さない」ことを期待していない（`errors.test.ts` は raw 連結を固定）。
- **F-27 のセキュリティ面再掲**: Perimeter モードで `passwordEnabled` が既定 true のままなら UI がパスワードログインを提示し、バックエンドも `PasswordLogin` を拒否しない（`internal/auth/service.go:406-413`）ため、意図しないパスワード認証経路が残る。Perimeter モードでは UI がパスワード欄を隠す/バックエンドが `mode==="perimeter"` でパスワードログインを拒否する二重防御を推奨。
- **レートリミット/ブルートフォース**: ゲートウェイ既定は IP 単位 20 req/s burst 40（`internal/gateway/security.go:48-52`）。ログイン試行に専用の口座ロック/失敗回数制限は UI/サーバーに見当たらない（Argon2id でハッシュは安全だが総当たり抑止は IP レートのみ）。UI 範囲外だが補足。
- **S3 署名 URL の表示**: URL に署名クエリが含まれ、`pre` ではなくリンクテキストとして画面に常時表示される（`:534-541`）。機密トークンそのものではないが、画面共有/スクリーンショット時の取り扱い注意書きや自動非表示（有効期限到達でクリア）があると良い。

---

## 4. UX / アクセシビリティ / 視覚品質

### 4.1 スクリーンショット・実画面の確認結果

- `/tmp/opencode/verify3-screenshots/overview.png`（1440×1000）: 生成元 smoke script の DOM 検証によれば、ログイン後概要画面でホストメトリクス（CPU/メモリ/ディスク/ロードアベレージ）、「hello」「app」ワークロード、`設定 Rev. #3`、3 秒更新表示が描画されている。レイアウトは `shell.module.css` の左 232px サイドバー + 56px トップバー、`page.module.css` のカードグリッド（`overview.module.css:hostGrid` 3 列 → 1080px で 2 列 → 680px で 1 列）。ライトテーマ。
- `/tmp/opencode/verify3-screenshots/logs.png`（1440×1000）: フィルタカード + ログ一覧。smoke は履歴に `configuration pushed` / `workload rolled back` / `request path=/app/ping` を期待し、ライブ開始後に撮影。ただし smoke の「ライブ接続中」検証は `text.includes("ライブ停止")`（単なるボタンラベル）で、実際の接続状態/切断/再接続は確認していない（テスト品質 T-07 参照）。
- `/tmp/opencode/verify3-screenshots/sqlite.png`（1440×1202）: DB `main`、テーブル `docs`/`vec_items`（FTS5/sqlite-vec 拡張表示）、`docs` のクエリ結果「hello world」。フルページ撮影で 1202px と長く、テーブル/結果/エディタが縦に並ぶ。
- 参考として `/tmp/opencode/verify-screenshots/` に config/secrets/workloads/workloads-rollback の旧撮影もあるが、verify3 指定外。
- 実ブラウザ再検証（既存 `dist/motherbase` + Chromium、375px モバイル、ダーク、OIDC、ログ）で以下を確認:
  - OIDC ボタン → `400 invalid_argument: redirect_to must be a relative path`（F-02）
  - セットアップ → 直接 `#/overview`、通知なし（F-22）
  - FATAL フィルタ → `入力内容が正しくありません。 (invalid log level)`（F-14）
  - 375px で認証画面が 1 カラムに折り返し、横スクロールなし（`scrollWidth=375`）で良好
  - 375px シェルで閉じたサイドバーのリンク `transform: translateX(-105%)` だが `visibility: visible` / `inert` なし / `tabIndex=0`、`focus()` 可能で rect.x=-231.6（画面外フォーカス）（F-33）
  - メニュー開閉: `aria-expanded=true` でも `aria-label` が「ナビゲーションを開く」のまま。Escape を押してもサイドバーは閉じない（F-33）
  - ダークモードの危険ボタン: computed `color: rgb(255,255,255)`, `background: rgb(255,138,138)`, 13px、コントラスト 2.27:1（F-34）
  - `#/does-not-exist`: 見出し「概要」、hash はそのまま、title「MotherBase」（F-31）

### 4.2 キーボード / フォーカス / ダイアログ

#### F-32 [Medium] 自作 Modal のフォーカストラップ不完全・背景不活性なし

- `apps/web/src/components/ui.tsx:126-179, 181-216`。`role="dialog"`, `aria-modal="true"`, `aria-labelledby`, Escape 閉じる、背面クリック閉じる、閉じた後のフォーカス復元は実装され、テストもある（`tests/ui.test.tsx`）。ただし:
  - 初期フォーカスはダイアログ本体 `tabindex="-1"` へ `dialog.value?.focus()`（`:172`）。フォーカストラップは `event.shiftKey && document.activeElement === first` / `!shiftKey && active === last` の場合のみ `preventDefault`（`:149-155`）。初期状態でダイアログ本体にフォーカスがあるとき **Shift+Tab を押すと `first` ではないためデフォルト動作になり、Portal が body 末尾にあり直前のフォーカス可能要素（背後のページ）へ抜けられる**。テストは明示的に `first.focus()`/`last.focus()` してからキーを送るため検出できない（`tests/ui.test.tsx:216-246`）。
  - 背景画面に `inert`/`aria-hidden` が無く、スクリーンリーダーの仮想カーソルが背後の見出し・リンクを読める。モーダル開閉時の body スクロールロックも無い。
  - 初期フォーカスは「最初の操作要素または最も安全な要素（危険モーダルではキャンセル）」が望ましい。
  - `aria-describedby` が無く、確認本文（削除対象の DB 名/バケット/キー、SQL 文、ロールバック対象）がラベルとして関連付けられていない。とくに破壊的 Exec モーダルは SQL 本文を pre に出すが、ダイアログの accessible description には入らない。
  - `window` への keydown リスナーはグローバルで、他のオーバーレイ/将来の複数モーダルで競合し得る。
- Dialog 警告: モーダルの HTML `<dialog>` 要素を使えば inert/フォーカス/背景/戻り先がネイティブで得られるが、現状は `<div role="dialog">` の自作。ui-sdk の dialog behavior（F-01）に置換するのが根本対策。
- テストのフォーカス循環自体は happy-dom 上で通っているが、実ブラウザの動作（Shift+Tab 脱出、Tab 順、aria-modal）は検証されていない（T-02）。

#### F-33 [Medium] モバイルサイドバー: 閉じているのにフォーカス可能・Escape で閉じない・ラベル固定

- 根拠: `apps/web/src/screens/shell.tsx:154-163,227-288`、`shell.module.css:355-385`。
- 実ブラウザ確認:
  - 閉状態で `aside#app-sidebar` は `transform: translateX(-105%)` だが `visibility` は visible、`inert` 属性なし、リンクの `tabIndex=0`。キーボード Tab で画面外リンクにフォーカスが入る（`focus()` 成功、`rect.left=-231.6`）。スクリーンリーダーも読み上げる。`inert` / `visibility: hidden` / `aria-hidden` のいずれかが必要。
  - メニューボタンは `aria-label="ナビゲーションを開く"` 固定（`:158`）。開いた後も `aria-expanded=true` のままラベルが「開く」のままで矛盾。閉じる時は「ナビゲーションを閉じる」に切り替えるべき。
  - Escape キーでサイドバーを閉じるハンドラが無い（`handleHashChange` とナビクリック、背面クリックのみ）。実ブラウザで開いた後 Escape を押しても `sidebarOpen` のまま（`mobileMenu.sidebarOpen: true`）。
  - 開いたときのフォーカス移動・閉じたときのボタンへの戻しがない。背面 `navBackdrop` は `<button aria-label="ナビゲーションを閉じる">` だが、フォーカス可能な巨大ボタンが Tab 順に入る（背景としての扱いも不自然）。`aria-controls` はある。
- 認証画面・ページ本体のレスポンシブは良好（375px で折り返し、横スクロールなし）。テーブルは `.tableWrap` で横スクロール、グリッドは 900/680px で 1 列化、`prefers-reduced-motion` 対応あり（`global.css:169-178`）。モーダルは `width: min(560px, 100%)`, `max-height: calc(100vh - 40px)` で小画面対応。

### 4.3 コントラスト・テーマ・ビジュアル

#### F-34 [Medium] ダークテーマの危険ボタンが WCAG AA 不合格（実ブラウザ確認済み）

- `apps/web/src/components/page.module.css:241-249`: `.buttonDanger { border-color: var(--color-danger); background: var(--color-danger); color: #ffffff; }`。`global.css:76` のダーク `--color-danger: #ff8a8a`、hover `#ffaaaa`（`global.css:77`）。
- 実測コントラスト: 白 `#fff` on `#ff8a8a` = **2.27:1**（hover 1.81:1）。13px の通常テキストとして 4.5:1 に大きく不足。ダークの danger バッジは `#ff8a8a` on `#422020` で 6.34:1 と合格しており、ボタンだけが `--color-on-accent`/専用 on-danger トークンを使わず白固定なのが原因。`color: var(--color-on-accent)` 等のセマンティックトークン（ダークでは濃色）にすべき。ライトの白 on `#c22b2f` は 5.71:1 で合格。
- その他の主要トークンは計算上合格: ライト muted `#707070` on white 4.95:1 / on `#f5f5f5` 4.54:1、success/info/warning/danger バッジ 4.57〜4.91:1、ダーク muted 5.79:1、ダーク on-accent on accent 6.99:1。ただし disabled ボタンは opacity 0.55（`.button:disabled`）で実効コントラストがさらに低下し、状態によっては読みにくい。
- テーマは `prefers-color-scheme` のみで手動切替なし、`prefers-contrast`/forced-colors 対応なし（低優先度）。Spectrum 2 未導入（F-04）の表れでもある。

### 4.4 フォーム・ラベル・エラー・状態表示

- 良い点:
  - ほぼ全てのフォームコントロールに `<label for>` があり、SQLite 結果/ワークロード/シークレット/S3 オブジェクトの表に `<caption class="srOnly">` と `<th scope="col">`、`skipLink`、`focus-visible` のアウトライン、`aria-label` 付きアイコンボタン（通知を閉じる/閉じる/メニュー）、`aria-expanded`、`aria-pressed`（DB/バケット選択）、`aria-current="page"`、`role="progressbar"` + `aria-valuenow`、`role="status"`/`role="alert"` の区別、`prefers-reduced-motion` がある。
  - 空/ローディング/エラー状態は全画面で用意され、日本語も概ね丁寧で統一（「読み込み中…」「〜を取得しています…」「〜はまだありません」など）。削除・ロールバック・破壊的 Exec の確認モーダルもある。
- 問題点:
  - **F-48 [Medium] フィールド単位のエラー関連付けがない**: 検証エラーは上部の `Banner role="alert"` のみ（例: `auth-screen.tsx:65-67,208-210`、`kv-page.tsx:322-326`）。`aria-invalid`/`aria-describedby`、エラー時のフォーカス移動、フィールド直下のメッセージがない。特に長いフォーム（セットアップ、KV、S3 アップロード）ではどの欄が悪いか分かりにくい。
  - **F-35 再掲**: SQLite テーブル取得エラー/S3 オブジェクト取得エラー時に ErrorState と「〜がありません」EmptyState が同時表示され、障害を空データと誤認させる（`sqlite-page.tsx:472-494`, `s3-page.tsx:433-455`）。Overview の初回メトリクス失敗時は上部 Banner と ErrorState の二重表示になる（`overview-page.tsx:192-194,313`）。
  - **F-26 [Medium] ロールに応じた操作制御がない**: `Shell` はロールを表示するだけ（`shell.tsx:101-102,188-196`）で、Viewer/Operator でも Config の「反映」、シークレット保存/削除、SQLite Exec、S3 アップロード/削除、KV 保存/削除、ワークロードのロールバックがすべて有効に見える。押下後にサーバーから `PermissionDenied` が返り「この操作を行う権限がありません。」と表示されるまで分からない。OIDC の `allowed_emails` 未設定時はデフォルトで `RoleViewer` が作られる実装（`internal/auth/oidc.go:269-288`）なので、実際に閲覧者ロールのユーザーが存在し得る。ロールに応じて編集系ボタンを disabled にし理由を表示するか、少なくとも読み取り専用 UI にすべき。
  - **F-49 [Low] 通知の閉じるボタン×のタップターゲットが小さい**（`ui.module.css:84-98`: padding 0 4px, font-size 18px）で、モバイルで押しにくい。`buttonSmall` の min-height 28px も 44px 推奨より小さい（デスクトップ管理画面では許容範囲）。
  - **F-50 [Low] ユーザーメニュー `<details>` が Escape/外側クリックで閉じない**（`shell.tsx:182-222`）。テストは Escape を送っても閉じない挙動を暗に許容（`tests/shell.test.tsx` 末尾）。`summary` の `aria-label="ユーザーメニュー"` が表示中ユーザー名/ロールを上書きし、スクリーンリーダーでは名前が聞こえなくなる。
  - **F-51 [Low] 見出し/タイトル/ページ遷移の通知なし**（F-31 と関連）。`document.title` が常に "MotherBase"。スクリーンリーダーでルート変更を認識できない。

### 4.5 発見性・情報設計（バインディング / ランタイム / 設定）

- 設定画面には YAML エディタ、検証・差分、反映、スキーマダウンロードがあるが、**設定項目の説明、サンプル YAML、runtime 種別（js-isolate / wasm-isolate / go-pod / js-pod / oci-pod）、Binding/トリガー/公開範囲/シークレット参照の書き方、JSON Schema をエディタへ適用する補完**が一切ない。空状態は「mb push」の一言のみ（Overview/Workloads/SQLite/S3）。
- ワークロード画面は状態・成果物の閲覧/ロールバックのみで、runtime ごとの必要な成果物（js-isolate なら JS バンドル、go-pod なら静的バイナリ等）や Binding 設定の案内が無い。Web UI からアップロードもできない（F-07）ため、初見ユーザーは CLI の使い方（`mb push -f`、artifacts アップロード）を README で調べる必要がある。
- S3 はプレフィックス絞り込みのみで、フォルダ階層ナビゲーション・オブジェクト内容プレビュー/ダウンロード（署名 URL はある）が無い。KV はキー一覧・名前空間候補が無く完全手入力（API 制約）。SQLite はテーブルクリックでクエリ実行されず、データ編集 UI もない。
- これらは M1 の最小範囲としては許容できる部分もあるが、`docs/features.md` の記載（Web UI ファイルブラウザ、テーブルデータ編集、JSON Schema 補完、トポロジー等）と照らすと、UI から到達できる機能とドキュメントの期待に差がある。少なくとも設定例・CLI コマンドの正しい案内・ドキュメントへのリンクを UI 内に置くべき。

### 4.6 その他 UI 実装の良い点 / 軽微点

- 良い: 全画面で `LoadingState`/`EmptyState`/`ErrorState`/`Banner` を統一、削除保護 DB の無効化＋理由バナー、シークレット値の非表示、ロールバック/削除/Exec の確認、ダーク対応、レスポンシブの基本、`prefers-reduced-motion`、日本語コピーの統一感（「〜します」「〜しました」）。
- 軽微: シークレット削除モーダルは「すべての世代ごと削除」（`secrets-page.tsx:342`）と明示しており良い。ワークロード一覧の「メッセージ」列は長文で行高が伸びるが `breakAll` あり。S3 の長いキーも `breakAll`。ログの `attrsToggle` は `aria-expanded` ありで良い。`details` の設定詳細はネイティブでキーボード操作可能。`CodeMirror` は `aria-label`/`aria-multiline` あり、`readOnly` 実装もある（未使用の readOnly prop は将来向け）。

---

## 5. テスト品質（`apps/web`）

### 5.1 実績とカバレッジ

- テストファイル 26、`test()` / `test.for()` 宣言 154 行。`test.for` 展開後の Vitest 実行ケースは依頼記載どおり **234 件**（宣言ベース 154 + テーブル展開）。
- 環境: `apps/web/.config/vite.config.ts:9-18` で `environment: "happy-dom"`、`nodeTestConfig(import.meta.dirname)` を使用。ルート `.config/vite.pkg.configs.ts:135-152` の **85% しきい値**（lines/branches/functions/statements）を継承。`apps/web/coverage/coverage-summary.json`: lines 98.54%、statements 98.73%、functions 98.42%、branches 89.06%。`coverage.exclude` は `src/index.tsx` のみ（`vite.config.ts:11-15`）。
- スナップショットテストは無し（`toMatchSnapshot`/`toMatchInlineSnapshot` 0 件）。テストはすべて AAA コメント付きで、`_dom.ts`/`_render.ts` のヘルパーにより Solid の flush を制御。命名・コメント規律は良好。
- ただし Playwright は依存にあるが、`apps/web` はブラウザテストモードを使っておらず、`browserTestConfig` は他パッケージ含めどこからも呼ばれていない。実ブラウザ E2E はリポジトリ内に無い（`/tmp/opencode/verify3-ui/smoke.mjs` は外部の一回限りスクリプトで CI 外）。

### 5.2 T-01 [High] すべてモッククライアントで、サーバーとの契約検証が無い

- 各画面テストは `tests/_fake-clients.ts` の `createFakeClients()` を差し替え/上書きして動かす。実 Connect ハンドラ・実 HTTP・実 Cookie・実 WebAuthn は一切通らない。
- モックが実サーバーの制約を守らないため、以下のバグをテストが「成功」として固定している:
  - **T-02**: OIDC `redirectTo` 絶対 URL（`tests/auth-screen.test.tsx:167-188`）— サーバーは相対のみ（F-02）。
  - **T-03**: `SetSecret` に小文字 `db_password` を渡して成功扱い（`tests/secrets-page.test.tsx:96-119`、`_fake-clients.ts`）— サーバー規則は大文字のみ（F-17）。
  - **T-04**: セットアップ後 `getAuthStatus` が未認証を返す想定（`tests/app.test.tsx:91-151`）— 実サーバーはセッション発行で認証済み（F-22）。
  - **T-05**: Config push 応答の `config` 欠落時に旧 baseRevision のまま（`tests/config-page.test.tsx:247-263`）— 防御的でない。
  - **T-06**: スキーマ Blob URL の即時 revoke を期待（`tests/config-page.test.tsx:219-227`）— 実ブラウザで問題になり得る（F-23）。
  - Logs の FATAL は UI 側テストが送信値検証をしていない（F-14）。Lease TTL 0 もテストなし（F-18）。
  - `createFakeClients` のデフォルトは返却フィールドが乏しい（例: `leaseAcquire` 空、`createSignedURL` 空、`watchLogs` 即終了）。fake と実バックエンドの応答形状が一致する保証がない。

### 5.3 T-07 [High] 実ブラウザ・統合・アクセシビリティテストの欠落

- happy-dom は `document.activeElement` や keydown の簡易動作は再現できるが、実ブラウザのフォーカストラップ（F-32 の Shift+Tab 脱出）、`inert`/支援技術、CSS レイアウト・コントラスト（F-34）、モバイルのオフスクリーンフォーカス（F-33）、実 WebAuthn API、実 Connect ストリーム（abort/再接続）、OIDC リダイレクト、実ファイルアップロード、CSP 違反、`URL.createObjectURL` ダウンロードを検証できない。
- 外部 smoke（`/tmp/opencode/verify3-ui/smoke.mjs`）は正常系の画面表示を確認するが、以下の弱さがある:
  - 「ライブ接続中」を `text.includes("ライブ停止")` で判定（ボタンラベルのみで状態未検証）。
  - モーダルは開いて option が 1 件以上あることだけ確認。
  - エラー系・セットアップ・OIDC/Passkey・モバイル・ダーク・バックボタン・CSP は未確認。
  - リポジトリ内に保存されておらず、CI でも実行されない。
- Go 側の `tests/acceptance/*` は HTTP API の受け入れテストだが Web UI/ブラウザを操作しない。

### 5.4 T-08 [Medium] カバレッジ膨張とテスト専用・死んだコード

- `_webauthn.ts` の `parseCreationOptions` / `serializeRegistrationCredential`（`tests/webauthn.test.ts` でテスト）はプロダクトから未使用（F-08）。`isUnauthenticatedError` もテストのみ（F-09）。これらが lines 98% に寄与し、**カバレッジが高いのに重要機能が未実装/未配線**という錯覚を与える。
- `tests/passkey.test.ts` の最後の `describe("テスト用の認証状態")` は `create` しただけの auth status と `describeError(new Error("x"))` を検証しており、テスト対象の挙動と無関係なフィラー。
- 実装結合・脆いアサーション:
  - `tests/ui.test.tsx:24-26` の `className` に `badge-neutral` 等のローカル名部分一致（CSS Modules ハッシュに依存）。
  - `tests/config-page.test.tsx:263` の `querySelector("button:not([class])")` が null であることを確認する無意味なアサーション。
  - `tests/shell.test.tsx` 末尾の Escape テストは「details が閉じない」挙動を検証せずに回数だけ確認。
- テスト専用シーム: `App`/画面の `clients` prop 注入は DI として妥当。`_element-ref.ts` は ref callback 用の小クラスでテスト専用ではない。一方、`_webauthn` 登録関数は「UI が無いのにテストだけ存在」する状態（テストのためのコード）。
- カバレッジ設定: `src/index.tsx` のみ除外、85% しきい値は妥当だが、全部ユニット/モックなので 98% が品質を意味しない。ブランチ 89% の未カバー箇所も大半は分岐エラー処理ではなく正常系の細部。

### 5.5 具体的な改善テスト提案

1. **契約テスト（実サーバー/ハンドラ）**: `internal/control` を `httptest.Server` で起動し、`@connectrpc/connect-web` の実クライアントで UI テストまたは Node 統合テストを実行。少なくとも `GetAuthStatus/SetupAdmin` のセッション挙動、`OIDCLoginURL` の `redirectTo` 相対パス、`SetSecret` 大文字名、`ListLogs/WatchLogs` の FATAL 拒否/再接続、`PushConfig` の `artifactDigests`/競合、`KV Lease` TTL、`DeleteDatabase` 削除保護を検証。Go 側の sanitizer/validator からテストベクタを共有し、TS と二重定義しない。
2. **Playwright E2E（Chromium/Firefox/WebKit）**: 既存 `dist/motherbase` を一時データディレクトリで起動するヘルパーを test fixture 化。シナリオ:
   - セットアップ→即 Shell/通知なし（または仕様確定後の期待）、ログイン/ログアウト、セッション失効でログイン画面へ戻る。
   - OIDC ボタンのリクエスト/遷移（IdP mock または URL 検証）、Passkey 登録→ログイン（WebAuthn は Chrome の virtual authenticator / CDP WebAuthn で可能）。
   - ログ: 実ストリーム開始、Abort、再接続、重複排除、FATAL フィルタ、クエリフィルタ、500 件上限、自動スクロール、dispose。
   - S3: アップロード/削除中のバケット切替競合（遅延を注入）、署名 URL のバケット切替、ファイル大容量拒否。
   - SQLite: クエリ中の DB 切替、破壊的 Exec の WITH/INSERT OR REPLACE、テーブルクリック、削除保護。
   - Config: 反映中の編集保持、競合・再読込のダーティ確認、スキーマダウンロード（実ブラウザでダウンロードイベント検証）。
   - モバイル 375px: ナビ閉時の Tab がサイドバーに行かない、Escape/背面クリックで閉じる、`aria-label`/`aria-expanded`、フォーカス移動。
   - ダークテーマ: `.buttonDanger` の computed style コントラスト計算/axe-core 検査。CSP ヘッダーを設定した状態で画面操作・CodeMirror 編集・進捗バー表示・スキーマダウンロードが動くこと。
3. **axe-core / accessibility**: Playwright + `@axe-core/playwright` を全主要画面・モーダル・ダーク・モバイルで実行。`inert`/focus trap の Shift+Tab 初手、背景の aria-hidden、`aria-describedby`、フォームエラー関連付けをテスト。
4. **バグ回帰テスト**: F-02/F-10/F-12/F-13/F-14/F-17/F-18/F-22/F-29/F-31/F-32/F-33/F-34 の各再現テストを先に書き、修正後に green にする。既存の誤った期待（OIDC 絶対 URL、セットアップ未認証、小文字シークレット、即時 revoke）は更新する。
5. **単体テストの整理**: `_webauthn` 登録関数を UI 登録実装と一緒に配線するか削除する。`isUnauthenticatedError` を共通ハンドラで使う。フィラー的テスト・クラス名部分一致・無意味クエリを削除/意味ある検証へ。`createFakeClients` を使い続けるなら、proto スキーマから生成した「サーバー応答フィクスチャ」と validate する。
6. **カバレッジ/CI**: 85% しきい値は維持しつつ、E2E を別ジョブで必須化。`@vitest/browser-playwright` + `browserTestConfig` は既に依存があるので、少なくともコンポーネントの実ブラウザテスト（フォーカス/スタイル/CSP）へ活用。バンドルサイズ budget（例: メイン JS gzip ≤120KB、CodeMirror 遅延 ≤150KB）を CI で監視。ビルド後の `internal/webui/dist/assets` に古いハッシュが残っていないかを検証。

---

## 6. 推奨修正ロードマップ（優先順位）

### P0（M1 完了前に必須）

1. **F-02 OIDC 修正**: `redirectTo` を相対パス化、実サーバー契約テスト追加。
2. **F-01 ui-sdk 導入方針の確定**: `@ui-sdk/solid`（+ `@ui-sdk/core`）を Solid 2 対応で導入し、`minimumReleaseAgeExclude` を設定（beta 固定）。少なくとも Modal/Banner/Button/Field を ui-sdk behaviors ベースへ移行するか、採用を見送る場合は依頼者合意とドキュメント改訂を記録。
3. **F-03〜F-06 技術準拠**: TanStack は rc/alpha 採用か薄いアダプタ実装か方針を決定（Query/Router/Virtual は特に競合・性能に直結）。Spectrum 2 トークン（`@spectrum-css/tokens` 等）を導入し独自トークンを置換。uPlot を Overview に導入（uplot 1.6.32 + `@dschz/solid-uplot` 1.4.1）。solid-flow/elkjs は M2 前提で依存方針を記録。
4. **F-07/F-08 機能欠落**: Web UI の成果物アップロード + active 化（`artifactDigests`）導線、Passkey 登録 UI（管理者向け）を追加。未使用の `_webauthn` 登録コードを配線。
5. **F-09/F-10/F-11/F-12/F-13/F-14 正確性・安全**: 401 共通ハンドラ、S3/SQLite/Config のリクエスト世代・Abort・編集保護、破壊的 Exec 判定/確認、ログレベル整合。
6. **F-22 セットアップ契約修正**とテスト更新。

### P1（ユーザーが日常的に踏む）

7. **F-17〜F-21**: シークレット名検証/プレースホルダ、リース TTL/状態保持、KV バイナリ、Overview ポーリングの in-flight 制御/AbortController/最新応答のみ反映。
8. **F-15/F-16**: ログ開始の排他・runId・バッチング・仮想化・自動追尾、Pacer 導入、再接続バックオフの安定時間リセット + ジッター。
9. **F-31/F-32/F-33/F-34/F-26**: ルーターの 404/タイトル/フォーカス/スクロール、Modal の実フォーカス/背景 inert/説明関連付け、モバイルサイドバーの inert/Escape/ラベル、ダーク危険ボタン配色、ロール別 UI 制御。
10. **F-23〜F-25/F-27/F-28/F-29/F-30/F-35**: Blob revoke 遅延、CLI コマンド例、ロールバック UX、Perimeter UI、CSP 互換、WebUI キャッシュ/アセット 404、エラー文言の日本語化/内部詳細隠蔽、エラー時 EmptyState 非表示、設定例/ドキュメント導線。

### P2（品質・保守）

11. **F-36〜F-41, F-43〜F-51**: ユーザーメニュー閉じる、S3 フォーム細部、見出し/通知、エラーバウンダリ、死にコード削除、アセットクリーンアップ、タイムゾーン表示、autocomplete、AGENTS コメント違反など。
12. **テスト**: T-01〜T-08 の実装（契約テスト、Playwright E2E、axe、バグ回帰、mock 是正、カバレッジ/バンドル CI）。

---

## 7. 付録: 再現コマンド・検証詳細

- リポジトリは未変更（`git status` は元の未追跡/変更状態のまま）。本監査の一時ファイルは `/tmp/opencode/audit-ui-run/`, `/tmp/opencode/audit-ui-server/` のみ。
- 実ブラウザ検証はリポジトリの既存 `dist/motherbase` を `--data-dir /tmp/opencode/audit-ui-server --listen 127.0.0.1:19090` で起動し、`/tmp/opencode/audit-ui-run/verify.mjs`、`verify-oidc.mjs`、`verify-mobile-auth.mjs`（Playwright Chromium headless）を実行した。主な生データ:
  - OIDC: `status 400`, `{"code":"invalid_argument","message":"redirect_to must be a relative path"}`
  - Logs FATAL: 画面文言 `入力内容が正しくありません。 (invalid log level)`
  - Setup: `url=http://localhost:19090/#/overview`, `hasShell=true`, `hasNotice=false`
  - Mobile: `sidebarVisibility=visible`, `sidebarInert=false`, `sidebarLinkTabIndex=0`, focused rect `x=-231.6`; `aria-expanded=true` で `label="ナビゲーションを開く"`; Escape 後 `sidebarOpen=true`
  - Dark danger: computed `color=rgb(255, 255, 255)`, `background=rgb(255, 138, 138)`, contrast 2.27:1
  - Hash 404: `hash="#/does-not-exist"`, `heading="概要"`, `title="MotherBase"`
  - Auth mobile 375px: `screenCols="375px"`, `scrollWidth=375`（正常）
- スクリーンショット: `/tmp/opencode/verify3-screenshots/{overview,logs,sqlite}.png`（`file` 確認: overview/logs 1440×1000, sqlite 1440×1202）。生成スクリプトとログ: `/tmp/opencode/verify3-ui/smoke.mjs`, `/tmp/opencode/verify3-ui-smoke.log`。画像内容の直接目視は本モデルでは不可のため、DOM 検証結果とソース/CSS から記述した。
- npm 調査コマンド（Node 26 経由 `npm view`、2026-12-20）: `@ui-sdk/solid`, `@ui-sdk/core`, `solid-js`, `@dschz/solid-flow`, `@dschz/solid-uplot`, `uplot`, `elkjs`, TanStack Solid 各パッケージ（latest / alpha / beta / rc の peerDependencies）、`@adobe/react-spectrum`, `@adobe/spectrum-tokens`, `@spectrum-css/tokens`。
- 依存・バンドル: `apps/web/package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`, `internal/webui/dist/assets/*` の `wc -c` + `gzip -9`。テスト: `coverage/coverage-summary.json`, 各 `tests/*.test.*` の目視。実装: 上記各ファイル行番号参照。
