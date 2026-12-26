# MotherBase アーキテクチャ設計

## 1. 設計思想

MotherBase は、Kubernetes（`k3s` / `k3d`）の **プロセス監視・隔離・リソース制限・宣言的制御** というエンジンだけを借りつつ、人間が扱う領域から YAML・ArgoCD・複雑なシークレット管理を隠蔽する、単一ノード専用の個人／小規模チーム向け PaaS・BaaS 基盤です。

- **単一ノード専用（Single-Node First）**: マルチノード分散合意や分散ストレージを持たず、ホスト直結ストレージと小さなフットプリントを重視します。
- **ワンイメージ完結（One Image）**: コントロールプレーン・Web UI・Gateway・データ基盤・軽量ランタイムを単一 OCI イメージに収め、`mb init` で導入します。
- **デフォルト拒否・許可制（Zero-Trust Inter-App Mesh）**: 内部アプリ間の呼び出しとデータ共有は明示的な Binding / ACL がある場合のみ許可します。
- **設定の正直さ**: 現行 M1 で実行できない設定は受理・表示せず、新規設定では検証エラーとして拒否します。

> この文書は **現行 M1 の実装** を説明します。M2 / M3 の計画機能は「予定」と明記します。詳細な機能区分は `docs/features.md`、ロードマップは `docs/roadmap.md` を参照してください。

## 2. ワンイメージ・マルチロール構成

単一の OCI イメージが起動時サブコマンドによって 3 つの役割を出し分けます。

```mermaid
flowchart TB
    Client["外部クライアント / ブラウザ / CLI"] --> GW

    subgraph CP["MotherBase Control Plane Pod (motherbase control)"]
        GW["Gateway (HTTP Routing / Auth / CORS / Security Headers / Rate Limit / TLS)"]
        Core["Control Plane & Web UI (Config / Secrets / Tokens / Logs / Host Monitor / Reconciler)"]
        Data["Data Engine (Shared SQLite / KV / S3)"]
        GW <--> Core
        GW <--> Data
        Core <--> Data
    end

    subgraph EXEC["ワークロード実行層 (k3s Namespace)"]
        ISO["Isolate Pool Pod (motherbase isolate-runner: JS / Wasm)"]
        POD["App Pod (motherbase pod-wrapper: Go / JS + ワークロード PVC + 成果物キャッシュ)"]
        PVC["PVC 4種 (標準/高速 × 永続/一時)"]
        POD --- PVC
    end

    GW -->|"HTTP トリガー / Capability Token"| ISO
    GW -->|"Internal Mesh / Capability Token"| POD
    ISO -->|"Binding Proxy"| GW
    POD -->|"Binding Proxy"| GW
    ISO -.->|"成果物 fetch (digest 検証)"| Core
    POD -.->|"成果物 fetch (digest 検証)"| Core
```

### 3 つの実行ロール

1. **`motherbase control`（中枢 Pod）**
   - **Edge & Internal Gateway**: HTTP ルーティング、認証（Builtin / Perimeter）、公開範囲制御、CORS・セキュリティヘッダ・レートリミット、`gateway.tls`（`off` / `custom` / `acme`）の終端、内部サービス呼び出しの認可を担います。WebSocket/SSE・HTTP キャッシュ・TCP/UDP プロキシ・カナリア/Blue-Green・分散トレースは M2 / M3 予定で未実装です。
   - **Control Plane & Web UI**: 埋め込み Web UI、設定同期 API（`push` / `pull` / `diff` / schema）、暗号化シークレット（2 世代保持）、API トークン管理、ログ（履歴 + Connect サーバーストリーム）、ホスト監視、k3s API による Reconciler を担います。チーム RBAC・監査ログ・トレーシング・バックアップは未実装です。
   - **Integrated Data Engine**: Shared SQLite（WAL、FTS5 / `sqlite-vec` 常時有効、削除保護）、インメモリ KVS＆リース、S3 互換オブジェクトストレージを提供します。PITR・ブランチング・画像変換は未実装です。
2. **`motherbase isolate-runner`（軽量隔離プール Pod）**
   - バンドル済み JS（`workerd`）と Wasm（`wazero`、WASI preview1）を実行します。M1 では Wasm から Binding を呼び出せないため、Wasm への Binding 設定は拒否します。Isolate は PVC を利用せず、`egress` は `deny` 必須、`replicas` は 1 固定、CPU 上限指定は非対応です。
3. **`motherbase pod-wrapper`（Pod 実行用ラッパー）**
   - `CGO_ENABLED=0` の Go 静的バイナリや JS を実行し、成果物取得・digest 検証・シークレットと Capability Token の注入・ローカル Binding プロキシ・Graceful Shutdown / Drain を担います。Pod は control の共有データ PVC をマウントせず、認証付きの成果物取得 API から有効な世代のみを取得します。

## 3. トリガー × 実行層

M1 では **HTTP トリガーのみ** を実装しています。同じ JS / Go の成果物を Isolate 実行または Pod 実行で動かせます。

| トリガー種別 | Isolate 実行（JS / Wasm） | Pod 実行（Go / JS） | 状態 |
| :--- | :--- | :--- | :--- |
| HTTP リクエスト | リクエスト時に実行、ルートとメソッドで振り分け | 常時起動の Deployment へ転送 | M1 実装済み |
| 定期実行（Cron） | 制約付き軽量実行を計画 | CronJob を計画 | M2 予定（未実装・設定拒否） |
| 一回実行（One-off） | 制約付き軽量実行を計画 | Job を計画 | M2 予定（未実装・設定拒否） |
| トピック（Fan-out） | 購読イベント受信を計画 | 購読ワーカーを計画 | M2 予定（未実装・設定拒否） |
| CRDT 更新 | デバウンス付き更新フックを計画 | 非同期ワーカーを計画 | M2 予定（未実装・設定拒否） |

## 4. データの 4 層ポートフォリオ

- **Shared SQLite（強整合・構造化）**: コントロールプレーンがアクセス窓口を提供し、ワークロードは SQLite Binding と Capability Token 経由で利用します。FTS5 と `sqlite-vec` は M1 では常時有効で、`extensions` は既定の `[fts5, sqlite-vec]` 以外を拒否します。削除保護を備えます。PITR・ブランチング・マイグレーションは未実装です。
- **インメモリ KVS＆リース（揮発）**: TTL、名前空間、リースと fencing token を提供します。名前空間あたり既定 64 MiB・10,000 エントリ上限で、プロセス再起動で内容は消失します（リースの fencing token は永続化されます）。
- **S3 / PVC（バイナリ・ファイル）**: S3 互換オブジェクトストレージ（署名付き URL 対応、既定クォータは合計 2 GiB・バケットあたり 2 GiB）と、標準 / 高速 × 永続 / 一時の 4 パターン PVC を提供します。永続 PVC は既定で削除保護されます。`replicas > 1` と永続ボリュームの併用は拒否します。画像変換は未実装です。
- **永続化**: 成果物と暗号化シークレットは control のデータ PVC に永続化され、control 再起動後も保持されます。バックアップ / リストアは未実装です。
- **永続 CRDT（M2 予定）**: `reearth/ygo` によるリアルタイム協調は未実装です。M1 では `crdts` / `topics` を設定すると検証エラーになります。

## 5. アプリケーション間通信の許可制（Zero-Trust Capability Mesh）

すべての内部アプリ（Isolate / Pod）は、明示的に許可された経路以外の内部通信・データ共有を行えません。

1. **ネットワーク層（k3s `NetworkPolicy`）**: ワークロード Pod 間の直接通信を遮断し、control と許可された Egress 先以外への通信を制限します。control / isolate-runner 向けの保護もインストールマニフェストに含まれます。
2. **アプリケーション層（Capability Token + 明示 ACL）**: 各ワークロードへ短命（15 分）の署名済み Capability Token を注入し、Gateway が Casbin ベースのポリシーを検証します。
   - **内部リクエスト**: 呼び出し先の `allow_requests_from` と、呼び出し元の Service Binding（`access: invoke`）の両方が一致した場合のみ通過します。
   - **データ共有**: SQLite / KVS / S3 ごとに、ワークロードの Binding に応じた `r` / `rw` 権限のみを付与します。`crdts` / `topics` への Binding は M1 では拒否します。
3. **成果物取得の分離**: ワークロードは control のデータ PVC を共有せず、`/internal/runtime/artifact/<workload>?digest=<digest>` から有効な成果物のみを取得します。リクエストは内部シークレットまたはワークロードトークンで認証され、digest 不一致は拒否されます。
4. **Egress 制御**: Pod は `deny` / `allow` / allowlist を利用できます。M1 の isolate は `deny` のみ許可し、ワイルドカード `*.` エントリは拒否します。

## 6. 認証モードと設定モデル

### 認証モード

- **前段認証モード（`auth.mode: perimeter`）**: Cloudflare Access（JWT 検証）や Tailscale 識別ヘッダーを信頼し、二重ログインを排除します。Cloudflare Access の `email_verified` は公式 JWT 仕様どおり任意で、欠落は許容、明示 `false` は拒否されます。
- Cloudflare Access / Tailscale のアクセスには一致する `role_mappings` または `default_role` が必要で、暗黙の `admin` 付与はありません。
- **自前認証モード（`auth.mode: builtin`、既定）**: パスワード、Passkey（WebAuthn）、OIDC を MotherBase 自身が提供します。

主な認証設定フィールド:

```yaml
auth:
  mode: perimeter
  perimeter:
    cloudflare_access:
      team_domain: https://team.cloudflareaccess.com
      audience: aud-123
    tailscale:
      trusted_cidrs:
        - 100.64.0.0/10
      # Tailscale ヘッダーを付与できる特定プロキシ IP（CIDR 不可）
      header_trusted_proxies:
        - 127.0.0.1
    # 転送ヘッダーを信頼するプロキシ IP / CIDR
    trusted_proxies:
      - 10.0.0.1
    # subject / email / login のいずれかから admin / operator / viewer へ割り当て
    role_mappings:
      - email: ops@example.com
        role: operator
    # マッピングに一致しない perimeter ユーザーの既定ロール
    default_role: viewer
  builtin:
    password_enabled: true
    oidc:
      enabled: true
      issuer_url: https://issuer.example.com
      client_id: motherbase
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: https://app.example.com/auth/oidc/callback
      allowed_emails:
        - user@example.com
      role_mappings:
        - email: admin@example.com
          role: admin
      # 既定値は true。email_verified を検証する
      require_email_verified: true
```

- `auth.perimeter.tailscale.header_trusted_proxies` は Tailscale 利用時に必須で、ワイルドカードや CIDR は受け付けません。
- `role_mappings` は `subject` / `email` / `login` のいずれかを指定し、`role` は `admin` / `operator` / `viewer` です。同じ識別子への重複・矛盾は拒否します。
- `auth.builtin.oidc.redirect_url` は絶対 http(s) URL で、パスが `/auth/oidc/callback` に完全一致し、クエリ・フラグメント・userinfo を含まない必要があります（Public URL とのホスト一致は検証しません）。
- `auth.builtin.oidc.allowed_emails` はアクセス許可ゲートで、一致する検証済みメール（`email_verified: true`）に `viewer` を許可します。`admin` / `operator` を付与するには `role_mappings` の明示が必要です。
- `auth.builtin.oidc.require_email_verified` は既定 `true` です。`true` は `email_verified: true` を要求し、`false` は未検証メールを許容します。
- 初期管理者は `mb init` が出力する **Bootstrap token**（初期管理者作成専用）とユーザー名・パスワード（8 文字以上）で作成します。Web UI の初期セットアップ画面、または `mb token create <name> --role ... --bootstrap-token-file ... --admin-username ... --admin-password-env ...` が利用できます。
- API トークンは `mb_` 形式で、Web UI の「API トークン」画面または `mb token create` で発行し、`mb token list` / `mb token revoke <id>` で管理します。CLI・API・Web UI の既定ロールは `viewer` で、`operator` / `admin` は明示指定が必要です。シークレットは作成時に一度だけ表示されます。
- セッション Cookie は `--secure-cookies` / `MOTHERBASE_SECURE_COOKIES` でセキュア Cookie を強制でき、`https://` の Public URL または TLS 設定時は自動的に有効になります。セキュア時は `__Host-mb_session` と `__Host-mb_oidc_flow` を使用し、旧 `mb_session` / `mb_oidc_flow` は非セキュアモードでのみ受け付けます。
- Cookie 認証の非安全メソッド（GET / HEAD / OPTIONS 以外）は、リクエストと同一 origin（scheme + host）の `Origin` ヘッダーを要求します。`Logout` も Cookie 認証時は CSRF 保護されます。

### 設定の正規状態と `motherbase.yaml`

MotherBase 内部にバージョン付きの正規状態（Canonical Spec）を保持し、Web UI 編集と CLI（`mb push` / `mb pull` / `mb diff` / `mb schema`）が同期します。シークレットはキー名のみを設定ファイルに記述し、値は暗号化ストレージに隔離します。

既定値の主なもの: `project.env: prod`、`auth.mode: builtin`、`auth.builtin.password_enabled: true`、`gateway.tls.mode: off`、CORS origins `*` / 許可メソッド `GET, POST, PUT, PATCH, DELETE, OPTIONS` / 許可ヘッダー `Content-Type, Authorization, Connect-Protocol-Version, Connect-Timeout-Ms, Connect-Content-Encoding` / max age 600、`X-Frame-Options: DENY`、Referrer-Policy `strict-origin-when-cross-origin`、HSTS 有効、レートリミット有効（20 req/s、burst 40）、`visibility: protected`、`replicas: 1`、`egress: deny`、DB type `sqlite` / extensions `[fts5, sqlite-vec]`、volume type `pvc` / tier `standard` / lifecycle `persistent` / size `1Gi`。

現行 M1 で有効な設定例:

```yaml
project:
  name: my-workspace
  env: prod

databases:
  main:
    type: sqlite
    deletion_protection: true

workloads:
  api-gateway:
    runtime: js-isolate               # js-isolate | wasm-isolate | go-pod | js-pod
    artifact: ./dist/api.js
    visibility: protected             # public | protected | internal
    egress: deny                      # isolate は deny 必須
    secrets:
      - JWT_SIGNING_KEY
    triggers:
      - type: http
        route: /api/*
    bindings:
      DB:
        resource: databases.main
        access: rw
      WORKER:
        service: media-worker
        access: invoke

  media-worker:
    runtime: go-pod
    artifact: ./bin/media-worker      # CGO_ENABLED=0
    visibility: internal
    allow_requests_from:
      - app: api-gateway
        methods:
          - POST
        paths:
          - /encode/*
    triggers:
      - type: http
        route: /encode/*
    volumes:
      scratch:
        type: pvc
        tier: fast                    # standard | fast
        lifecycle: ephemeral          # persistent | ephemeral
```

### M1 の設定制約と互換読み込み

M1 で未実装の機能は新規の設定 push / CLI / `mb diff` / Web UI 検証で拒否します。

- `databases.*.pitr: true`、既定以外の `extensions`
- `crdts` / `topics` の宣言とそれらへの Binding
- `http` 以外のトリガー（`cron` / `once` / `queue` / `topic` / `crdt`）
- `*.` ワイルドカード Egress、`wasm-isolate` の Binding
- `gpu: true`（全ランタイム）、`oci-pod` ランタイム
- isolate の `resources.cpu`、`egress != deny`、`replicas != 1`
- 永続ボリューム併用時の `replicas > 1`、54 文字を超えるワークロード名、生成 PVC 名の重複
- DNS-1123 ラベル違反のワークロード名（末尾ハイフンなど）、予約ボリューム名（`artifact-tmp` / `motherbase-data`）、予約シークレット名（`PATH` / `HOME` / `TMPDIR` / `PORT` / `MOTHERBASE_*`）、同一ワークロードでの `X` と `X_PREVIOUS` の併用

保存済みの旧リビジョンは起動時に互換検証（`ParseStored`）で読み込み、M2 機能を含んでいても起動を失敗させません。未対応機能を持つワークロードは `unsupported` ステータスと理由が表示され、`deployed` にはなりません。未対応のデータベース設定は UI で未対応として表示されます。次回クリーンな設定を push すると通常の M1 設定に移行します。

`gateway.tls.mode` と ACME 実行設定（`gateway.tls.email` / `domains` / `storage_dir`）は制御プレーン起動時に固定されるため、モードの変更（`off` ↔ `custom` ↔ `acme` のすべて）および ACME フィールドの変更は再起動・再配備が必要として `ValidateTransition` が拒否します。同じ `custom` モード内での証明書・鍵ファイルのパス変更と内容の更新はゲートウェイがライブ反映・再読込します。削除保護されたデータベースの削除・保護解除は `--force`（リビジョン競合の上書き専用）ではなく `--force-delete-protected` / `force_delete_protected` を明示した場合のみ許可します。

## 7. 導入・配信・運用上の補足

- `mb init` は k3d では `--host-port` 省略時に空きループバックポートを自動選択し、URL と Bootstrap token を出力します。k3s では既存クラスタへのマニフェスト適用を行い、`--install-k3s` による自動ダウンロードは無効化されています（固定バージョンの手動導入が必要）。
- k3s では `MOTHERBASE_PUBLIC_URL` が既定で `http://localhost` になり、`mb init` に公開 URL や TLS/ACME の設定フラグはありません。リモート公開時は control の `MOTHERBASE_PUBLIC_URL` / `MOTHERBASE_SECURE_COOKIES` を実環境に合わせて上書きし、443 の TLS 終端や ACME チャレンジ経路は別途用意してください（インストールマニフェストの control Service は 80 → 8080 のみで、自動 ACME 配備は M1 では接続されていません）。
- 生成マニフェストには `motherbase-fast` StorageClass、control / isolate-runner / ワークロードの NetworkPolicy、PVC 削除保護が含まれます。
- 現行 M1 は Linux 専用です。Web UI は `docs/tech_stack.md` の指定スタックと完全には一致していません（逸脱はユーザー承認待ちです）。
- 検証ゲート: `mise run spec:check` は要件定義と技術スタックの整合性を検証します。`mise run release:check` は `test` → `audit` → `e2e:render` → `e2e:k3d` → `node scripts/check-requirements.mjs --release` を順に実行します。`e2e:render` には Playwright ブラウザー、`e2e:k3d` には Docker / k3d / kubectl と `fs.inotify.max_user_instances >= 1024` を満たす準備済みホストが必要です。現時点では承認・実装完了や k3d 実行前提が整わない限り `release:check` は想定どおり失敗し、残ブロッカーを列挙します。
