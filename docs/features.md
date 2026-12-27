# MotherBase 機能一覧（Capability Map）

MotherBase の現行実装（M1）と、未実装・計画中の機能を明確に分けて示します。M2 / M3 の詳細なロードマップは `docs/roadmap.md` を参照してください。

> 現行リリースは M1 のサブセットです。未実装機能を設定で有効化することはできず、新規の設定 push・CLI・`mb diff`・Web UI 検証では M1 制約に違反する設定を拒否します。

## 1. M1 で実装済みの機能

### ランタイム & デプロイ

- **ワンイメージ・マルチロール**: `motherbase control` / `motherbase isolate-runner` / `motherbase pod-wrapper` を単一イメージに同梱し、`k3s` / `k3d` に配置します。
- **JS Isolate**: バンドル済み `workerd` で JavaScript ワークロードを実行します。
- **Wasm Isolate**: `wazero` で WASI preview1 の `.wasm` を実行します。M1 では Wasm から Binding を呼び出せないため、`wasm-isolate` に Binding を設定する新規構成は検証エラーで拒否します（D-1 承認済み。Wasm Isolate のホスト Binding は M2/M3 予定・未実装）。
- **Go / JS Pod**: `pod-wrapper` が `CGO_ENABLED=0` の Go 静的バイナリまたは単一 JS を実行します。成果物は digest 検証後に展開され、Graceful Shutdown / preStop / メモリ監視などの暴走防止ガードを持ちます。
- **成果物の配布分離**: ワークロード Pod は control の共有データ PVC をマウントせず、認証付きの成果物取得 API から有効な世代を digest 検証付きで取得します。
- **成果物管理**: CLI と Web UI から成果物をアップロードでき、世代管理とロールバック（直前または世代指定）を利用できます。GitHub リポジトリ連携は未実装です。
- **PVC 4 パターン**: 標準 / 高速 × 永続 / 一時のボリュームを Pod ワークロードで利用できます。`mb init` は高速ティア用の `motherbase-fast` StorageClass も作成します。永続 PVC には削除保護アノテーションが付与されます。`replicas > 1` と永続ボリュームの併用は拒否します。
- **Graceful Shutdown / Drain**: gateway、isolate、pod-wrapper の終了処理と preStop を実装しています。
- **未実装（M2 / M3 予定）**: 汎用 OCI 脱出ハッチ（`oci-pod`、M1 では検証エラーで拒否）、GPU / ハードウェアデバイスパススルー（M1 では `gpu: true` を拒否）、Wasm Isolate のホスト Binding、カナリア / Blue-Green、Pre/Post-deploy フック、GitHub 連携。

### トリガー・実行モデル

- **HTTP トリガー**: `triggers: [{ type: http, route, methods }]` によるルーティング、メソッド制限、より具体的なルートの優先、公開範囲（`public` / `protected` / `internal`）制御を実装しています。
- **内部サービス呼び出し**: Service Binding と `allow_requests_from` の両方を要求する許可制の内部呼び出しを実装しています。
- **未実装（M2 / M3 予定）**: Cron / One-off / イベントキュー / トピック / CRDT トリガー、Webhook 受信、DLQ・リプレイ、Durable Execution。M1 ではこれらを設定すると検証エラーになります。

### データ・ストレージ

- **Shared SQLite**:
  - 複数ワークロードと Web UI から利用できる SQLite データベース（WAL、ワークロード単位の Read/Write 認可）。
  - FTS5 と `sqlite-vec`（公式 v0.1.9 の正規再ビルド、来歴は `third_party/sqlite-vec/PROVENANCE.json`）は M1 では常時有効です。`extensions` は既定の `[fts5, sqlite-vec]` 以外を受け付けません。
  - Web UI でデータベース一覧、テーブル閲覧、読み取り Query、Exec、削除を実行できます。
  - `deletion_protection` による設定遷移の保護と、管理 API の削除保護（`force` は admin の明示指定）を実装しています。
  - マイグレーション自動適用 / ロールバック、ブランチング、PITR は未実装です（`pitr: true` は検証エラー、UI は未対応表示）。
- **インメモリ KVS & リース**: TTL、名前空間、TTL 付きリースと fencing token を提供します。名前空間あたり既定 64 MiB・10,000 エントリの上限があり、インメモリのためプロセス再起動で内容は消失します（リースの fencing token は永続化されます）。
- **S3 互換ストレージ**: バケット宣言、オブジェクトのアップロード / 取得 / 削除、一覧、署名付き URL を提供します。既定クォータは合計 2 GiB・バケットあたり 2 GiB です。画像変換は未実装です。
- **永続化**: 成果物と暗号化シークレットは control のデータ PVC に永続化され、control 再起動後も保持されます。バックアップ / リストア機能は未実装です。
- **CRDT / Topic**: 未実装です。M1 では `crdts` / `topics` の宣言およびそれらへの Binding を拒否します。
- **未実装（M2 / M3 予定）**: 永続 CRDT（`reearth/ygo`）、WebSocket / SSE ゲートウェイ、トピック Pub/Sub、SQLite PITR・ブランチング・マイグレーション、画像変換、LLM / AI ゲートウェイ。

### ネットワーク・エッジ・セキュリティ

- **Zero-Trust Mesh**: ワークロード向け NetworkPolicy、短命 Capability Token（HMAC 署名）、Casbin ベースの Binding / サービス呼び出し ACL を実装しています。内部 TLS（control 8443）と CA 配布、ワークロード bootstrap token の 24h 寿命も実装済みで、実 k3d E2E で cross-namespace CNI 拒否（isolate-runner 直通・control 443 拒否、未署名 admin 401、正当な gateway 公開ルート 200、workload 間拒否）を実測確認済みです。
- **公開範囲**: `public` は無認証、`protected` は認証済み human principal、`internal` はクラスタ内部向けです。
- **Egress 制御**: Pod は `deny` / `allow` / ドメイン・CIDR の allowlist を設定できます。M1 の isolate は `deny` のみ許可し、`*.` ワイルドカード allowlist は拒否します。
- **Gateway セキュリティ**: CORS、セキュリティヘッダ、レートリミットを設定に従って適用します。既定値は CORS origins `*`、許可メソッド `GET/POST/PUT/PATCH/DELETE/OPTIONS`、許可ヘッダー `Content-Type/Authorization/Connect-Protocol-Version/Connect-Timeout-Ms/Connect-Content-Encoding`、max age 600、HSTS 有効、レートリミット有効（20 req/s、burst 40）です。
- **TLS**: `gateway.tls` の `off` / `custom` / `acme` を検証し、ゲートウェイで処理します。ゲートウェイの待受方式と ACME 実行設定（`email` / `domains` / `storage_dir`）は起動時に固定されるため、`gateway.tls.mode` やこれらの ACME フィールドを変更する設定は再起動・再配備が必要として push / `mb diff` で拒否します（同じ `custom` モード内での証明書・鍵ファイルのパス変更と内容の更新はライブ反映・再読込されます）。ACME の 443 公開・HTTP-01 チャレンジ経路・永続ストレージ配線は `mb init` が生成します。実 k3d E2E で内部 TLS（Service 443 → control pod 8443）の TLS ハンドシェーク・443 公開・HTTP-01 経路・seed 配線を確認済みです。実 ACME 発行（Let's Encrypt・公開 DNS）は外部要因のため N/A（未検証）です。
- **シークレット管理**: AES-256-GCM で暗号化して保存し、最新 2 世代（`NAME` と `NAME_PREVIOUS`）を注入します。isolate はリクエストごとに最新値を取得し、Pod は再起動時に反映します。
- **未実装（M2 / M3 予定）**: 静的サイト / SPA ホスティング、HTTP エッジキャッシュ、TCP / UDP プロキシ、期限付き共有リンク、チーム RBAC。

### 認証・トークン

- **デュアル認証モード**:
  - `builtin`: パスワード、Passkey（WebAuthn）、OIDC。
  - `perimeter`: Cloudflare Access JWT、Tailscale 識別ヘッダー（信頼するプロキシと CIDR を設定）。Cloudflare Access の `email_verified` は任意クレームで、欠落は許容、明示 `false` は拒否されます。アクセスには一致する `role_mappings` または `default_role` が必要で、暗黙の `admin` 付与はありません。
- **認証設定フィールド**:
  - `auth.perimeter.trusted_proxies`: 転送ヘッダーを信頼する IP / CIDR。
  - `auth.perimeter.role_mappings`: `subject` / `email` / `login` から `admin` / `operator` / `viewer` へのマッピング。
  - `auth.perimeter.default_role`: マッピングに一致しない perimeter ユーザーの既定ロール。
  - `auth.perimeter.tailscale.header_trusted_proxies`: Tailscale ヘッダーを付与できる特定プロキシ IP。
  - `auth.builtin.oidc.redirect_url`: 絶対 http(s) URL で、パスが `/auth/oidc/callback` に完全一致する必要があります（クエリ・フラグメント・userinfo 不可）。
  - `auth.builtin.oidc.allowed_emails`: 任意のアクセス許可ゲート。一致する検証済みメール（`email_verified: true`）の OIDC ユーザーは `viewer` として許可されます。
  - `auth.builtin.oidc.role_mappings`: OIDC ユーザーへのロール割り当て。`admin` / `operator` を付与するには明示的な指定が必要です。
  - `auth.builtin.oidc.require_email_verified`: 既定 `true`（true は `email_verified: true` を要求、false は未検証メールを許容）。
  - `auth.builtin.passkey.rp_id`: IP アドレス不可のドメイン名（`localhost` はローカル開発用に許可）。パスキー登録はディスカバラブル資格情報（`residentKey: required`）を要求し、ユーザー名を空にしたパスキーサインインで利用できます。
- **初期管理者と API トークン**:
  - `mb init` が出力する Bootstrap token は初期管理者作成専用です。Web UI の初期セットアップ画面（Bootstrap token + ユーザー名 + 8 文字以上のパスワード）または `mb token create <name> --role ... --bootstrap-token-file ... --admin-username ... --admin-password-env ...` で初期管理者を作成できます。
  - API トークンは Web UI の「API トークン」画面、または `mb token create` で発行・一覧・失効できます。トークンは `mb_` プレフィックスで、ロールは `admin` / `operator` / `viewer` です。CLI・API・Web UI の既定ロールは `viewer` で、`operator` / `admin` は明示指定が必要です。
- **セッション Cookie / CSRF**: `--secure-cookies` / `MOTHERBASE_SECURE_COOKIES` でセキュア Cookie を強制できます（`https://` の Public URL または TLS 設定時は自動有効）。セキュア時は `__Host-mb_session` と `__Host-mb_oidc_flow` を使用し、旧 `mb_session` / `mb_oidc_flow` は非セキュアモードでのみ受け付けます。Cookie 認証の非安全メソッドは同一 origin（scheme + host）の `Origin` ヘッダーを要求し、`Logout` も CSRF 保護されます。
- **未実装（M3 予定）**: エンドユーザー向け認証 BaaS、メール送信抽象化、チーム / ユーザー管理 UI。

### 開発体験・観測性・運用

- **設定同期**: `motherbase.yaml` を `mb push` / `mb pull` / `mb diff` と Web UI で同期します。JSON Schema は `mb schema` と API から取得でき、M1 未対応フィールドは説明と `deprecated` で示します。
- **Web UI**: 概要（ホスト監視・ワークロード要約）、設定、ワークロード（状態・アップロード・ロールバック）、SQLite、シークレット、ログ、KV、S3、API トークン、パスキー登録を提供します。UI は SolidJS v2、`@ui-sdk/solid`、Spectrum 2 トークン CSS、TanStack Solid 群（一部 core + 薄いアダプタ）、uPlot、CodeMirror 6 で構成します（`@dschz/solid-flow` + `elkjs` は M2 予定・未導入）。
- **ログ**: 構造化ログの履歴検索と、Connect サーバーストリーム（`WatchLogs`）によるライブ配信を提供します（WebSocket は未採用）。
- **ホスト監視**: コンテナの `/proc` とデータディレクトリのファイルシステム情報を収集して表示します。PodSecurity `restricted` を維持するためホスト `/proc` の hostPath マウントは行わず（インストールマニフェストからの配線なし）、PID 系の値にはコンテナスコープとの差があります（`loadavg` / `uptime` / `meminfo` はホスト値）。collector の `MOTHERBASE_HOST_PROC_ROOT` による proc root 指定は将来の高度な配備向けに維持しますが、インストールマニフェストからは配線しません（依頼主承認済み: PodSecurity restricted 優先・案 A）。
- **検証・リリースゲート**: `mise run spec:check` が要件と技術スタックの整合性を検証します。`mise run release:check` は `test` → `audit` → `e2e:render` → `e2e:k3d` → `node scripts/check-requirements.mjs --release` を順に実行します。`e2e:render` には Playwright ブラウザー、`e2e:k3d` には Docker / k3d / kubectl と `fs.inotify.max_user_instances >= 1024` を満たす準備済みホストが必要です。`--release` はブロッカー 0 件・合格です（M1-03 は PodSecurity restricted を優先した既知制約が承認済みの partial・release_blocking=false、実 ACME 発行は外部要因のため N/A・未検証）。
- **未実装（M2 / M3 予定）**: `mb dev`、`mb types`、`mb db pull` / `mb s3 sync`、DLQ ローカル再現、環境分離（Namespace）、軽量分散トレーシング、構成トポロジー図、テストコンソール / OpenAPI ビューア、バックアップ / リストア、標準形式エクスポート、`mb upgrade`、アプリテンプレート、監査ログ、自動ハウスキーピング / 異常通知 / 一時停止モード。

## 2. M1 の設定契約と互換動作

新規の設定 push・CLI・`mb diff`・Web UI 検証（`configspec.Parse` / `Validate`）は次の M1 非対応機能を明示的に拒否します。

- `databases.*.pitr: true`
- 既定以外の `databases.*.extensions`（許可は `[fts5, sqlite-vec]` のみ）
- `crdts` / `topics` の宣言およびそれらへの Binding
- `http` 以外のトリガー（`cron` / `once` / `queue` / `topic` / `crdt`）
- Egress の `*.` ワイルドカード
- `wasm-isolate` への Binding（D-1 承認済みの M1 スコープ外）
- すべてのランタイムでの `gpu: true`（D-3 承認済みの M1 スコープ外）
- `oci-pod` ランタイム（D-2 承認済みの M1 スコープ外）
- isolate の `egress != deny`、`replicas != 1`、`wasm-isolate` の `resources.cpu`
- 永続ボリュームを持つワークロードの `replicas > 1`
- 54 文字を超えるワークロード名、生成 PVC 名の重複
- DNS-1123 ラベル違反のワークロード名（末尾ハイフンなど）、予約ボリューム名（`artifact-tmp` / `motherbase-data`）、予約シークレット名（`PATH` / `HOME` / `TMPDIR` / `PORT` / `MOTHERBASE_*`）、同一ワークロードでの `X` と `X_PREVIOUS` の併用
- `gateway.tls.mode` の変更（`off` / `custom` / `acme` 間のすべて）および ACME 設定（`gateway.tls.email` / `domains` / `storage_dir`）の変更（同一 `custom` モード内の証明書・鍵ファイルのパス変更・内容更新は許可）

保存済みの旧設定は起動時に互換検証（`ParseStored`）で読み込むため、M2 機能を含む既存リビジョンがあってもサーバー起動は失敗しません。未対応機能を持つワークロードは `unsupported` ステータスと理由を表示し、`deployed` とは扱いません。未対応のデータベース設定は UI で未対応として表示します。次回クリーンな設定を push すると通常の M1 設定に移行できます。

## 3. M2 予定（未実装）

- トリガー統一・イベント駆動: Cron / One-off / イベントキュー（リトライ・DLQ・リプレイ）/ トピック Pub/Sub / Webhook、Pre/Post-deploy フック
- 永続 CRDT（`reearth/ygo`）、WebSocket / SSE ゲートウェイ、接続前認可フック、CRDT インスペクタ
- 静的サイト / SPA ホスティング、期限付き共有リンク
- SQLite PITR（WAL 継続アーカイブ）・ブランチング
- 暗号化バックアップ / リストア、標準形式エクスポート、ハウスキーピング（`VACUUM` / GC）、異常通知、監査ログ、一時停止モード
- 環境分離（Namespace）、`mb dev`、`mb types`、`mb db pull` / `mb s3 sync`、構成トポロジー図、`mb upgrade`

## 4. M3 予定（未実装）

- Durable Execution、カナリア / Blue-Green 切替、HTTP エッジキャッシュ / タグパージ、TCP / UDP 任意ポートプロキシ、汎用 OCI 脱出ハッチ（`oci-pod`）、GPU / ハードウェアデバイスパススルー、Wasm Isolate のホスト Binding（D-1/D-2/D-3 承認済みの M1 スコープ外項目）
- エンドユーザー向け認証 BaaS、メール送信抽象化、オンザフライ画像変換、LLM / AI ゲートウェイ
- チーム RBAC、軽量分散トレーシング（OpenTelemetry）、テストコンソール / OpenAPI ビューア、アプリテンプレート、リソース予算保護、SQLite マイグレーション & ブランチング

## 5. スコープ外（Non-Goals）

- マルチノードクラスタ対応（単一ノード `k3s` / `k3d` 専用）
- 汎用 Dockerfile のビルドおよび独自コンテナレジストリ運用
- PostgreSQL / MySQL 等の重量級 RDBMS の管理
- カスタム Binding プラグイン機構
