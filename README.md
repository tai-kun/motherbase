# MotherBase

**Single-Image Personal PaaS & BaaS on k3s / k3d**

MotherBase は、Kubernetes（`k3s` / `k3d`）の「プロセス監視・隔離・リソース制限・スケジュール実行・宣言的制御」という強力なエンジンだけを借りつつ、人間が触る領域から YAML・ArgoCD・複雑なシークレット基盤を完全に隠蔽する、単一ノード完結のアプリケーション実行基盤です。

PocketBase が **ワンバイナリ** でバックエンドを完結させるように、MotherBase は **ワンイメージ** で k3s / k3d 上に個人・小規模チーム向けのミニクラウドを構築します。

## 主な特徴

- **ワンイメージ・単一ノード完結**: 単一の OCI イメージを k3s / k3d に配置するだけで、コントロールプレーン・Web UI・Gateway・データ基盤・軽量ランタイムがすべて揃う。
- **コンテナビルド不要のワークロード実行**: バンドル済み JavaScript・Wasm（WASI）・`CGO_ENABLED=0` の Go 静的バイナリを CLI / Web UI / GitHub 連携からそのままデプロイ可能（例外用途向けの汎用 OCI 脱出ハッチ・GPU パススルーも完備）。
- **トリガーと実行層の分離**: HTTP リクエスト・定期実行（Cron）・一回実行（One-off）・イベントキュー・トピック型ファンアウト（Pub/Sub）・CRDT 更新をトリガーとして分離し、超軽量隔離実行（`workerd` / `wazero`）とフル機能 Pod 実行（PVC 4 パターン対応）を柔軟に選択可能。
- **統合データ＆イベント基盤**: 複数ワークロードから共有できる **Shared SQLite**（FTS5 / `sqlite-vec` / PITR / ブランチング / Web UI）、**永続 CRDT**（`reearth/ygo` による Yjs 互換リアルタイム同期）、**インメモリ KVS＆分散リース**、**S3 互換ストレージ** を Binding として安全に自動注入。
- **デフォルト拒否・許可制のアプリ間通信**: k3s `NetworkPolicy` と短命 Capability Token・明示 ACL により、内部アプリ間のリクエスト・イベント購読・データ共有をすべて許可制で制御。
- **デュアル認証 & CLI / Web UI 双方向同期**: 前段認証（Cloudflare Tunnel / Tailscale）と自前認証（Passkey / OIDC）の切替に対応。`motherbase.toml` による CLI `push` / `pull` / `diff` と Web UI 編集が衝突なく共存。

## スコープ外（Non-Goals）

単一ノードでのシンプルさと保守性を守るため、以下は明確にスコープ外とします。

- マルチノードクラスタ対応（単一ノード `k3s` / `k3d` 専用）
- 汎用 Dockerfile のビルドおよび独自コンテナレジストリ運用
- PostgreSQL / MySQL 等の重量級 RDBMS の管理
- カスタム Binding プラグイン機構

## ドキュメント

- [アーキテクチャ設計](https://www.google.com/search?q=docs%2Farchitecture.md) — ワンイメージ・マルチロール構成、Zero-Trust 許可制メッシュ、`motherbase.toml` 仕様
- [機能一覧（Capability Map）](https://www.google.com/search?q=docs%2Ffeatures.md) — 実行モデル・データ層・ネットワーク・認証・運用・開発体験の全要件
- [技術選定（Tech Stack）](https://www.google.com/search?q=docs%2Ftech-stack.md) — Go バックエンド・SolidJS v2 フロントエンドの採用ライブラリと選定理由
- [開発ロードマップ](https://www.google.com/search?q=docs%2Froadmap.md) — 設計一体・3 段階マイルストーン（M1〜M3）
