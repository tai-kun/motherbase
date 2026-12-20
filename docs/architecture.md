# MotherBase アーキテクチャ設計

## 1. 設計思想

MotherBase は、Kubernetes（`k3s` / `k3d`）の **プロセス監視・隔離・リソース制限・スケジュール実行・宣言的制御** というエンジンだけを借りつつ、人間が扱う領域から YAML・ArgoCD・複雑なシークレット管理を完全に隠蔽する、単一ノード専用の個人／小規模チーム向け PaaS・BaaS 基盤です。

- **単一ノード専用（Single-Node First）**: マルチノード分散合意や分散ストレージの複雑さを切り捨て、ホスト直結ストレージと極小フットプリントを武器にする。
- **ワンイメージ完結（One Image）**: コントロールプレーン・Web UI・Gateway・データ基盤・軽量ランタイムを単一の OCI イメージに収め、1 タグで導入・更新できる。
- **デフォルト拒否・許可制（Zero-Trust Inter-App Mesh）**: 内部アプリ間のリクエスト・イベント取得・データ共有はすべて明示的な許可制とする。

## 2. ワンイメージ・マルチロール構成

単一の OCI イメージ（`motherbase:vX.Y.Z`）が起動時サブコマンドによって 3 つの役割を出し分けます。

```mermaid
flowchart TB
    Client["外部クライアント / ブラウザ / CLI"] --> GW

    subgraph CP["MotherBase Control Plane Pod (motherbase control)"]
        GW["Edge & Internal Gateway (HTTPS / WS / TCP-UDP / Auth / Cache / RateLimit / Trace)"]
        Core["Control Plane & Web UI (Config / RBAC / Audit / Secrets / k3s Reconciler)"]
        Data["Integrated Data & Event Engine (Shared SQLite / CRDT / KVS / S3 / Queue / Topic / Workflow)"]
        GW <--> Core
        GW <--> Data
        Core <--> Data
    end

    subgraph EXEC["ワークロード実行層 (k3s Namespace で環境分離)"]
        ISO["Isolate Pool Pod (motherbase isolate-runner: JS / Wasm)"]
        POD["App Pod (motherbase pod-wrapper + Go静的バイナリ / JS / 脱出ハッチOCI)"]
        PVC["PVC 4種 (標準/高速 × 永続/一時) + GPU Passthrough"]
        POD --- PVC
    end

    GW -->|"Capability Token 検証 + トリガー実行"| ISO
    GW -->|"Capability Token 検証 + トリガー実行"| POD
    ISO -->|"Host API (Bindings のみ)"| GW
    POD -->|"Internal Mesh / Binding Proxy"| GW
```

### 3 つの実行ロール

1. **`motherbase control`（中枢 Pod）**
   - **Edge & Internal Gateway**: 自動 TLS（ACME）、前段認証／自前認証／エンドユーザー Auth BaaS、WebSocket/SSE 終端（CRDT 同期・Pub/Sub）、TCP/UDP プロキシ、HTTP キャッシュ、レートリミット、CORS・セキュリティヘッダ、カナリア／Blue-Green 切替、分散トレース収集。
   - **Control Plane & Web UI**: `//go:embed` で埋め込んだ Web UI、CLI 同期 API、暗号化シークレット管理（2 世代ローテーション対応）、チーム RBAC、監査ログ、k3s API 調停（Reconciler）。
   - **Integrated Data & Event Engine**: Shared SQLite（WAL / FTS5 / `sqlite-vec` / PITR / ブランチ）、永続 CRDT エンジン（`ygo`）、インメモリ KVS＆分散リース、S3 互換ストレージ＆画像変換、イベントキュー（リトライ・DLQ）＋ファンアウトトピック＋Durable Execution、暗号化バックアップ＆自動ハウスキーピング。
2. **`motherbase isolate-runner`（軽量隔離プール Pod）**
   - バンドル済み JS（`workerd`）および Wasm（`wazero`）をミリ秒起動で実行する常駐プール。PVC 不可・生ソケット不可・CPU/メモリ/壁時計タイムアウトを厳格強制し、すべての外部／内部アクセスを MotherBase の Binding 経由に限定する。
3. **`motherbase pod-wrapper`（Pod 実行用ラッパー）**
   - `CGO_ENABLED=0` の Go 静的バイナリや JS を Pod 実行する際、アーティファクト展開・シークレット＆Capability Token 注入・Graceful Shutdown/Drain・ローカル Binding プロキシを担う。汎用 OCI 脱出ハッチ利用時も同等の環境変数・NetworkPolicy を適用する。

## 3. トリガー × 実行層の直交モデル

「何がきっかけで動くか（トリガー）」と「どう隔離して実行するか（実行層）」を分離します。同じ JS コードに対して複数トリガーを束ねる構成と、Go/JS のフル機能 Pod 実行を自由に選択できます。

| トリガー種別 | Isolate 実行（JS / Wasm・超軽量・PVC なし） | Pod 実行（Go 静的バイナリ / JS / 脱出ハッチ OCI・PVC あり） |
| :--- | :--- | :--- |
| **HTTP リクエスト** | リクエスト時のみミリ秒起動（デフォルト） | 常時起動（または Sleep-on-Idle） |
| **定期実行（Cron）** | 制約付き軽量実行を選択可 | k3s `CronJob` として実行 |
| **一回実行（One-off）** | 制約付き軽量実行を選択可 | k3s `Job` として実行 |
| **イベントキュー** | メッセージ受信で軽量実行 | 常駐ワーカーまたはイベント駆動 Job |
| **トピック（Fan-out）** | 購読イベント受信で並列発火 | 購読ワーカーへ配信 |
| **CRDT 更新** | デバウンス付き更新フックとして軽量実行 | 非同期ワーカーで後続処理 |

## 4. データの 4 層ポートフォリオ

- **Shared SQLite（強整合・構造化）**: MotherBase がアクセス窓口（プロキシ）を提供し、複数ワークロードおよび Web UI 管理画面からロック競合なしで同時利用可能。FTS5・`sqlite-vec`・PITR（WAL 継続アーカイブ）・ブランチング・削除保護を備える。
- **永続 CRDT（結果整合・リアルタイム協調）**: `reearth/ygo`（Yjs ワイヤー互換）によりブラウザと WebSocket で双方向同期し、更新ログを永続化・コンパクション。接続前認可フックと更新トリガーを備える。
- **インメモリ KVS＆分散リース（超高速・揮発）**: キャッシュ、セッション、レートリミット、冪等性キー、重複実行防止ロックを提供。
- **S3 / PVC（バイナリ・ファイル）**: S3 互換オブジェクトストレージ（署名付き URL・画像変換対応）と、速度ティア（標準／高速）× ライフサイクル（永続／一時）の 4 パターン PVC を提供。

## 5. アプリケーション間通信の許可制（Zero-Trust Capability Mesh）

すべての内部アプリ（Isolate / Pod）はデフォルトで他アプリとの通信・イベント購読・データ共有が拒否されます。

1. **ネットワーク層（k3s `NetworkPolicy`）**: Pod 間の直接通信を全面遮断し、MotherBase Internal Gateway と明示許可された外部 Egress 以外への通信を禁止する。
2. **アプリケーション層（Capability Token ＋ 明示 ACL）**: 各ワークロードへ短命の署名済み Capability Token を自動注入し、Gateway が Casbin ベースのポリシーで以下を検証する。
   - **内部リクエスト**: 受信側が `allow_requests_from` で発信元・メソッド・パスを許可し、発信側が Service Binding を宣言した場合のみ通過。
   - **イベント取得**: 発行側／トピック定義が `allow_subscribe_from` で許可したアプリのみ購読・消費可能。
   - **データ共有**: SQLite / CRDT / KVS / S3 ごとにワークロード単位で `read` / `write` 権限を付与。

この許可定義が Web UI の **構成トポロジー図** の唯一のソース（SSOT）となります。

## 6. デュアル認証と双方向設定同期

### 認証モード
- **前段認証モード（Perimeter）**: Cloudflare Tunnel / Cloudflare Access（JWT 検証）や Tailscale 識別ヘッダを信頼し、二重ログインを排除。
- **自前認証モード（Built-in）**: Passkey（WebAuthn）/ パスワード / OIDC を MotherBase 自身が提供。ローカル `k3d` や素の VPS で単独稼働可能。

### 設定の正規状態と `motherbase.yaml`
MotherBase 内部にバージョン付きの正規状態（Canonical Spec）を保持し、Web UI 編集と CLI（`mb push` / `mb pull` / `mb diff`）が双方向に同期します。シークレットはキー名のみを設定ファイルに記述し、値は暗号化ストレージに隔離するため `mb pull` で平文漏洩しません。

```yaml
project:
  name: my-workspace
  env: prod

databases:
  main:
    type: sqlite
    extensions:
      - fts5
      - sqlite-vec
    pitr: true
    deletion_protection: true

crdts:
  notes:
    persist: true
    auth_hook: api-gateway
    on_update_topic: notes.updated

topics:
  notes.updated:
    allow_publish_from:
      - crdts.notes
      - api-gateway
    allow_subscribe_from:
      - search-indexer
      - notifier

workloads:
  api-gateway:
    runtime: js-isolate               # js-isolate | wasm-isolate | go-pod | js-pod | oci-pod
    artifact: ./dist/api.js
    visibility: protected             # public | protected | internal
    egress: deny                      # deny | allow | ["api.openai.com"]
    secrets:
      - JWT_SIGNING_KEY
    triggers:
      - type: http
        route: /api/*
    bindings:
      DB:
        resource: databases.main
        access: rw
      NOTES:
        resource: crdts.notes
        access: rw
      WORKER:
        service: media-worker
        access: invoke

  media-worker:
    runtime: go-pod
    artifact: ./bin/media-worker      # CGO_ENABLED=0
    gpu: true
    visibility: internal
    allow_requests_from:
      - app: api-gateway
        methods:
          - POST
        paths:
          - /encode/*
    triggers:
      - type: queue
        queue: encode-jobs
    volumes:
      scratch:
        type: pvc
        tier: fast                    # standard | fast
        lifecycle: ephemeral          # persistent | ephemeral
```
