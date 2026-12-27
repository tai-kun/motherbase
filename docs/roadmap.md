# MotherBase 開発ロードマップ

設計（Config 仕様・Binding 規約・Gateway 構造・内部スキーマ・Zero-Trust ACL）には全要件を最初から織り込み、手戻りを防ぎつつ **3 段階のマイルストーン** で着実に実装を積み上げます。

## M1：コア実行基盤 & データ土台（動く最小基地）

最初に「ワンイメージを k3s / k3d へ配置し、JS / Wasm / Go アプリを安全にデプロイしてデータと繋ぐ」エンドツーエンドの骨格を完成させます。

- **ワンイメージ & 導入**: `motherbase control` / `isolate-runner` / `pod-wrapper` のマルチロール構成、`mb init` による 1 コマンド導入（k3s / k3d）、ホスト監視。
- **Gateway & セキュリティ**: デュアル認証（前段認証 / 自前 Passkey・OIDC）、CLI API トークン、自動 ACME TLS、CORS・セキュリティヘッダ、レートリミット。
- **ワークロード実行**: JS Isolate（`workerd`）、Wasm Isolate（`wazero`、WASI preview1。M1 では Binding 非対応で設定検証により拒否）、Go 静的バイナリ Pod、JS Pod、Graceful Shutdown/Drain、暴走防止ガード。汎用 OCI 脱出ハッチ（`oci-pod`）、GPU / ハードウェアデバイスパススルー、Wasm Isolate のホスト Binding は M1 スコープ外（D-1/D-2/D-3 承認済み、M1 では設定検証で明示拒否）として M2/M3 へ繰り越し。
- **データ基盤**: Shared SQLite（`ncruces/go-sqlite3`・FTS5・`sqlite-vec`・管理 Web UI・削除保護）、インメモリ KVS＆分散リース、S3 互換ストレージ、PVC 4 パターン。
- **Zero-Trust メッシュ**: k3s `NetworkPolicy` + 短命 Capability Token + Casbin ACL によるアプリ間通信の許可制。
- **設定 & 運用**: CLI ↔ Web UI 双方向同期（`push` / `pull` / `diff` / JSON Schema）、シークレット暗号化＆2 世代ローテーション、アーティファクト世代管理＆ロールバック、リアルタイム＆履歴ログ。

## M2：イベント・リアルタイム・開発体験の完成

日常的に個人・小規模チームのプロダクトを運用できる「フルスタック＋リアルタイム」体験を仕上げます。

- **トリガー統一 & イベント駆動**: HTTP / Cron / One-off / イベントキュー（リトライ・DLQ・手動リプレイ） / トピック型ファンアウト（`watermill`） / Webhook 受信、Pre/Post-deploy フック。
- **永続 CRDT & リアルタイム**: `reearth/ygo` による永続 CRDT エンジン、WebSocket / SSE ゲートウェイ、接続前認可フック、CRDT インスペクタ、更新トリガー。
- **配信 & 保全**: 静的サイト / SPA ホスティング、期限付き一時共有リンク、暗号化丸ごとバックアップ＆リストア、SQLite PITR（WAL 継続アーカイブ）、脱ロックイン標準エクスポート、自動ハウスキーピング（`VACUUM` / GC）、異常通知、監査ログ、一時停止モード。
- **開発体験（DX）**: 環境分離（Namespace）、ローカル開発エミュレータ（`mb dev`）、型自動生成（`mb types`）、データ同期（`mb db pull` / `mb s3 sync`）、DLQ ローカル再現、構成トポロジー図（`@dschz/solid-flow`）、ワンイメージ自己更新（`mb upgrade`）。

## M3：高度クラウド & チーム機能

運用自動化・高度な配信・アプリ向け BaaS 機能を追加し、ミニクラウドとしての完成度を引き上げます。

- **高度な実行 & 配信**: 長時間ワークフロー（Durable Execution）、カナリア / Blue-Green 無停止切替、HTTP エッジキャッシュ＆タグ指定パージ、TCP / UDP 任意ポートプロキシ、汎用 OCI 脱出ハッチ（`oci-pod`）、GPU / ハードウェアデバイスパススルー、Wasm Isolate のホスト Binding（D-1/D-2/D-3 承認済みの M1 スコープ外項目）。
- **BaaS & ゲートウェイ拡張**: エンドユーザー向け認証 BaaS、メール送信抽象化（＋ローカル仮想受信箱）、オンザフライ画像変換、LLM / AI ゲートウェイ。
- **チーム & 観測性拡張**: チーム RBAC、軽量分散トレーシング、テストコンソール＆OpenAPI ビューア、アプリテンプレート、リソース予算保護、SQLite マイグレーション＆ブランチング。
