# MotherBase 技術選定（Tech Stack）

**「既存の優秀な OSS 資産を最大限活用し、Go コアを極力 Pure Go に保ちつつ、必要なランタイムだけをワンイメージに統合する」** 方針に基づく技術選定です。

## 1. バックエンド（Go）

| 領域 | 採用技術 / ライブラリ | 選定理由・役割 |
| :--- | :--- | :--- |
| **言語** | **Go** | 単一バイナリ生成、並行処理、k8s エコシステムとの親和性 |
| **JS Isolate ランタイム** | **`workerd`**（ワンイメージ同梱） | Web 標準 API（`fetch` / `WebCrypto` / `Streams`）フル対応、ミリ秒起動、Binding・トリガー分離思想の完全一致 |
| **Wasm (WASI) ランタイム** | **`tetratelabs/wazero`** | Pure Go（CGO ゼロ）。メモリ上限・強制タイムアウトを Go から厳格制御。WASI preview1 にはソケット/ホスト import がなく、M1 では Binding 非対応（D-1 承認済み、ホスト Binding は M2/M3 予定） |
| **Shared SQLite** | **`ncruces/go-sqlite3`** | CGO ゼロで本家 SQLite を実行でき、FTS5・`sqlite-vec` 組み込みに対応。`sqlite-vec` は公式 v0.1.9 の正規再ビルド（来歴は `third_party/sqlite-vec/PROVENANCE.json`、MIT OR Apache-2.0）。WAL 継続アーカイブ（PITR、Litestream 方式）は M2 予定・未実装 |
| **永続 CRDT エンジン** | **`github.com/reearth/ygo`**（M2 予定・未導入） | M2 で Pure Go の Yjs 実装を採用予定。V1/V2 ワイヤー互換、WebSocket/HTTP 同期、認可フック、SQLite 永続化・コンパクションを計画 |
| **k3s / k8s 制御** | **`k8s.io/client-go`** | Deployment / Job / CronJob / PVC / NetworkPolicy の調停。M1 は list/get ポーリング（D-6 承認済み）、`SharedIndexInformer` によるリアルタイム監視は M2 以降予定 |
| **HTTP / Gateway** | 標準 `net/http`（`http.NewServeMux`） | `httputil.ReverseProxy` や認証・キャッシュ・レートリミット等のミドルウェアを `net/http` と独自 gateway ミドルウェアで構成。`chi` は D-6 承認により不採用 |
| **自動 TLS（ACME）** | **`caddyserver/certmagic`** | Let's Encrypt 等の自動証明書発行・更新を Go ライブラリとして組み込み。M1 は mb init の 443/HTTP-01 配線を実装し、実 k3d E2E で内部 TLS（Service 443 → pod 8443）ハンドシェーク・443 公開・HTTP-01 経路・seed 配線を確認済み。実 ACME 発行（Let's Encrypt・公開 DNS）は外部要因のため N/A（未検証） |
| **WebSocket** | **`coder/websocket`**（M2 予定・未導入） | M2 でリアルタイムログ・CRDT・Pub/Sub に活用予定。M1 のライブログは Connect サーバーストリームを使用 |
| **API / CLI 通信** | **`ConnectRPC`** (`connect-go`) | Protobuf 定義 1 つで HTTP/1.1・HTTP/2・JSON・Protobuf を統一し、TypeScript（Web UI）と Go（CLI/内部）の型を完全共有 |
| **イベント / PubSub / DLQ** | **`ThreeDotsLabs/watermill`**（M2 予定・未導入） | M2 でイベントキュー・トピック型ファンアウト・リトライ・DLQ・ミドルウェアを実装予定。M1 は非対応トリガーを検証拒否 |
| **認証（Passkey / OIDC）** | **`go-webauthn/webauthn`** + `coreos/go-oidc` | FIDO2 / Passkey 準拠の自前認証を M1 で実装。エンドユーザー向け認証 BaaS は M3 予定・未実装 |
| **認可（RBAC / ACL）** | **`casbin/casbin`** | M1 ではアプリケーション間通信の許可制 ACL/invoke 認可を宣言的ポリシーで評価。チーム RBAC は M3 予定・未実装 |
| **Isolate 向け Cron** | **`robfig/cron/v3`**（M2 予定・未導入） | M2 で Isolate 向け定期実行トリガーのスケジューリングに採用予定（Pod 向けは k3s `CronJob` に委譲）。M1 は cron/once トリガーを検証拒否 |
| **CLI / Config / Schema** | **`kong`** + `gopkg.in/yaml.v3` + `invopop/jsonschema` | `mb` CLI、`motherbase.yaml` の YAML パース、エディタ補完用の JSON Schema 自動生成 |
| **観測性（ログ / トレース）** | 標準 `log/slog` + **OpenTelemetry Go SDK**（M3 予定・未導入） | 構造化ログ（`log/slog`・内部 SQLite 経由で Web UI に可視化）は M1 実装済み。軽量分散トレース（OpenTelemetry）は M3 予定・未実装 |
| **インメモリ KVS** | Go 組み込み実装（Sharded Map + TTL Heap） | 単一ノード専用のため外部プロセス不要。分散リース・冪等性キーをゼロ遅延で統合 |

## 2. フロントエンド（TypeScript / Web UI）

ビルド成果物は Go の `//go:embed` でコントロールプレーンバイナリに埋め込み、完全にワンイメージ化します。

| 領域 | 採用技術 / ライブラリ | 選定理由・役割 |
| :--- | :--- | :--- |
| **UI フレームワーク** | **SolidJS v2** | Fine-grained Reactivity による高効率描画。ログ・メトリクス・トポロジー等の高頻度更新 UI に最適 |
| **スタイリング** | **CSS Modules** | ランタイムオーバーヘッドゼロでスコープ隔離 |
| **UI 基盤（ビヘイビア）** | **`ui-sdk`** (`@ui-sdk/core` + `@ui-sdk/solid` 0.1.0-beta.26, `https://ui-sdk.dev/`) | Solid 2 公式サポートのフレームワーク非依存 UI ビヘイビアライブラリ。D-5 承認により beta を採用し、共有プリミティブと全画面へ適用済み |
| **デザインシステム** | **Adobe Spectrum 2**（`@spectrum-css/tokens` 16.0.2） | 情報密度の高い開発者向け管理画面に適した一貫性のあるデザイン言語・トークン体系。公式 Solid コンポーネントが存在しないため、D-5 承認に基づきトークン CSS と `@ui-sdk/solid` beta コンポーネントで構築 |
| **ルーティング・状態・データ** | **TanStack Solid 群**（Router / Query / Virtual / Hotkeys / Store / Devtools 直接採用、Table / Form / Pacer / DB は core + 薄いアダプタ） | 型安全ルーティング、仮想スクロール、複雑設定フォーム、キーボードショートカット、debounce/batching、クライアント側ライブクエリまで TanStack 資産を最大限活用。alpha/rc を含む全面採用（D-5 承認済み） |
| **API クライアント** | **`@connectrpc/connect-web`** | バックエンドの ConnectRPC と完全型同期 |
| **コード / SQL / Config エディタ** | **CodeMirror 6** | 軽量バンドルで SQL・YAML・JSON のシンタックスハイライト・補完を提供 |
| **トポロジー図（グラフ UI）** | **`@dschz/solid-flow`** + **`elkjs`**（M2 予定・未導入） | M2 で `@xyflow/system` ベースの SolidJS ポート＋自動レイアウトによる許可制通信・Binding 依存図を描画予定。M1 未導入 |
| **メトリクス可視化** | **`uPlot`**（**`@dschz/solid-uplot`** 1.4.1 + `uplot` 1.6.32） | 超軽量・高フレームレートでホスト監視・レイテンシの時系列グラフを描画 |

> **互換性メモ（D-5 承認済み）**: SolidJS v2 では Adobe Spectrum 2 の公式 Solid コンポーネントが存在しないため、Spectrum 2 は `@spectrum-css/tokens` のトークン CSS と `@ui-sdk/solid` 0.1.0-beta.26 のコンポーネントで構築します。TanStack は alpha/rc を含む Solid パッケージを全面採用しますが、`@tanstack/solid-table` / `solid-form` / `solid-pacer` / `solid-db` は Solid 2 非互換（issue #2342）のため、`@tanstack/table-core` / `form-core` / `pacer` / `db` の core パッケージと薄いアダプタ層（`_table*.ts` / `_form.ts` / `_pacer.ts` / `_db.ts`）で吸収します。`@dschz/solid-flow` + `elkjs` は M2 予定です。`@dschz/solid-uplot` 1.4.1 の ResizeObserver 問題は `_uplot-safe-sync-rect.ts` のアダプタで吸収しています。
