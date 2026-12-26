# MotherBase 技術選定（Tech Stack）

**「既存の優秀な OSS 資産を最大限活用し、Go コアを極力 Pure Go に保ちつつ、必要なランタイムだけをワンイメージに統合する」** 方針に基づく技術選定です。

## 1. バックエンド（Go）

| 領域 | 採用技術 / ライブラリ | 選定理由・役割 |
| :--- | :--- | :--- |
| **言語** | **Go** | 単一バイナリ生成、並行処理、k8s エコシステムとの親和性 |
| **JS Isolate ランタイム** | **`workerd`**（ワンイメージ同梱） | Web 標準 API（`fetch` / `WebCrypto` / `Streams`）フル対応、ミリ秒起動、Binding・トリガー分離思想の完全一致 |
| **Wasm (WASI) ランタイム** | **`tetratelabs/wazero`** | Pure Go（CGO ゼロ）。メモリ上限・強制タイムアウト・Host API 注入を Go から厳格制御 |
| **Shared SQLite** | **`ncruces/go-sqlite3`** | CGO ゼロで本家 SQLite を実行でき、FTS5・`sqlite-vec` 組み込みに対応。WAL 継続アーカイブ（PITR）は Litestream 方式を統合 |
| **永続 CRDT エンジン** | **`github.com/reearth/ygo`** | Pure Go の本番品質 Yjs 実装。V1/V2 ワイヤー互換、WebSocket/HTTP 同期、認可フック（`Authorize` / `AuthFunc`）、SQLite 永続化・コンパクションまで標準完備 |
| **k3s / k8s 制御** | **`k8s.io/client-go`** | Deployment / Job / CronJob / PVC / NetworkPolicy の調停と `SharedIndexInformer` によるリアルタイム監視 |
| **HTTP / Gateway** | 標準 `net/http` + **`chi`** | `httputil.ReverseProxy` や認証・キャッシュ・レートリミット等のミドルウェア構成に最適 |
| **自動 TLS（ACME）** | **`caddyserver/certmagic`** | Let's Encrypt 等の自動証明書発行・更新を Go ライブラリとして直接組み込み |
| **WebSocket** | **`coder/websocket`** | `context.Context` 完全対応で軽量。リアルタイムログ・CRDT・Pub/Sub に活用 |
| **API / CLI 通信** | **`ConnectRPC`** (`connect-go`) | Protobuf 定義 1 つで HTTP/1.1・HTTP/2・JSON・Protobuf を統一し、TypeScript（Web UI）と Go（CLI/内部）の型を完全共有 |
| **イベント / PubSub / DLQ** | **`ThreeDotsLabs/watermill`** | イベントキュー・トピック型ファンアウト・リトライ・DLQ・ミドルウェアを Go で統一実装 |
| **認証（Passkey / OIDC）** | **`go-webauthn/webauthn`** + `coreos/go-oidc` | FIDO2 / Passkey 準拠の自前認証およびエンドユーザー向け認証 BaaS の核 |
| **認可（RBAC / ACL）** | **`casbin/casbin`** | チーム RBAC と「アプリケーション間通信の許可制 ACL」を宣言的ポリシーで一元評価 |
| **Isolate 向け Cron** | **`robfig/cron/v3`** | Isolate 向け定期実行トリガーのスケジューリング（Pod 向けは k3s `CronJob` に委譲） |
| **CLI / Config / Schema** | **`kong`** + `gopkg.in/yaml.v3` + `invopop/jsonschema` | `mb` CLI、`motherbase.yaml` の YAML パース、エディタ補完用の JSON Schema 自動生成 |
| **観測性（ログ / トレース）** | 標準 `log/slog` + **OpenTelemetry Go SDK** | 構造化ログと軽量分散トレースを収集し、内部 SQLite 経由で Web UI に可視化 |
| **インメモリ KVS** | Go 組み込み実装（Sharded Map + TTL Heap） | 単一ノード専用のため外部プロセス不要。分散リース・冪等性キーをゼロ遅延で統合 |

## 2. フロントエンド（TypeScript / Web UI）

ビルド成果物は Go の `//go:embed` でコントロールプレーンバイナリに埋め込み、完全にワンイメージ化します。

| 領域 | 採用技術 / ライブラリ | 選定理由・役割 |
| :--- | :--- | :--- |
| **UI フレームワーク** | **SolidJS v2** | Fine-grained Reactivity による高効率描画。ログ・メトリクス・トポロジー等の高頻度更新 UI に最適 |
| **スタイリング** | **CSS Modules** | ランタイムオーバーヘッドゼロでスコープ隔離 |
| **UI 基盤（ビヘイビア）** | **`ui-sdk`** (`https://ui-sdk.dev/`) | Solid 2 公式サポートのフレームワーク非依存 UI ビヘイビアライブラリ |
| **デザインシステム** | **Adobe Spectrum 2** | 情報密度の高い開発者向け管理画面に適した一貫性のあるデザイン言語・トークン体系 |
| **ルーティング・状態・データ** | **TanStack Solid 群**（Router / Query / Table / Virtual / Form / Hotkeys / Pacer / DB / Store / Devtools） | 型安全ルーティング、仮想スクロール、複雑設定フォーム、キーボードショートカット、debounce/batching、クライアント側ライブクエリまで TanStack 資産を最大限活用 |
| **API クライアント** | **`@connectrpc/connect-web`** | バックエンドの ConnectRPC と完全型同期 |
| **コード / SQL / Config エディタ** | **CodeMirror 6** | 軽量バンドルで SQL・YAML・JSON のシンタックスハイライト・補完を提供 |
| **トポロジー図（グラフ UI）** | **`@dschz/solid-flow`** + **`elkjs`** | `@xyflow/system` ベースの SolidJS ポート＋自動レイアウトで許可制通信・Binding 依存図を描画 |
| **メトリクス可視化** | **`uPlot`**（**`@dschz/solid-uplot`**） | 超軽量・高フレームレートでホスト監視・レイテンシの時系列グラフを描画 |

> **互換性メモ**: SolidJS v2 のエコシステム追従状況に応じて、`@dschz/solid-flow` / `@dschz/solid-uplot` や一部 TanStack パッケージにバージョン差異が出る場合は、薄いアダプタ層で吸収する前提とします。
