# MotherBase

**Single-Image Personal PaaS & BaaS on k3s / k3d**

MotherBase は、Kubernetes（`k3s` / `k3d`）の「プロセス監視・隔離・リソース制限・宣言的制御」という強力なエンジンだけを借りつつ、人間が触る領域から YAML・ArgoCD・複雑なシークレット基盤を完全に隠蔽する、単一ノード完結のアプリケーション実行基盤です。

PocketBase が **ワンバイナリ** でバックエンドを完結させるように、MotherBase は **ワンイメージ** で k3s / k3d 上に個人・小規模チーム向けのミニクラウドを構築します。

## 主な特徴（M1 実装済み）

- **ワンイメージ・単一ノード完結**: 単一の OCI イメージを k3s / k3d に配置するだけで、コントロールプレーン・Web UI・Gateway・データ基盤・軽量ランタイムが揃います。`mb init` で導入できます。
- **コンテナビルド不要のワークロード実行**: JS Isolate（`workerd`）、Wasm Isolate（`wazero`、WASI preview1・Binding なし、Binding 対応は M2/M3 予定）、`CGO_ENABLED=0` の Go Pod、JS Pod を CLI / Web UI からデプロイできます。成果物は digest 検証付きで配布され、世代管理・ロールバックに対応します。
- **データ基盤**: 複数ワークロードから共有できる **Shared SQLite**（FTS5 / `sqlite-vec` 常時有効・管理 Web UI・削除保護）、インメモリ KVS＆リース、S3 互換ストレージを Binding として提供します。
- **デフォルト拒否・許可制のアプリ間通信**: k3s `NetworkPolicy` と短命 Capability Token・明示 ACL により、内部アプリ間の通信とデータ共有を許可制で制御します。
- **認証 & CLI / Web UI 同期**: 前段認証（Cloudflare Access / Tailscale）と自前認証（パスワード / Passkey / OIDC）、Web UI の API トークン管理、`motherbase.yaml` の CLI `push` / `pull` / `diff` を実装しています。

## 未実装・計画中（M2 / M3）

次の機能は未実装であり、M1 では新規設定として受理しません（詳細は `docs/features.md` / `docs/roadmap.md`）。

- Cron / One-off / イベントキュー / Topic / CRDT トリガー、永続 CRDT、WebSocket / SSE、Durable Execution
- SQLite PITR・ブランチング・マイグレーション、CRDT / Topic 宣言、画像変換、LLM / AI ゲートウェイ
- 汎用 OCI 脱出ハッチ（`oci-pod`）・GPU / ハードウェアデバイスパススルー・Wasm Isolate のホスト Binding（M1 では設定検証で拒否し、M2/M3 へ繰り越し）、カナリア / Blue-Green、Web UI / GitHub 連携デプロイ（GitHub 連携は未実装）
- バックアップ / リストア、`mb upgrade`、`mb dev` / `mb types`、チーム RBAC、環境分離（Namespace）、監査ログ

## 現在の制限（既知）

MotherBase は M1 の実装と実 k3d E2E 検証（Stage 7 前段）を完了しました。実 ACME 発行（Let's Encrypt・公開 DNS）は外部要因のため N/A（未検証）です。次の制約があります。

- M1 の新規設定検証は、`pitr: true`、既定以外の `extensions`、`crdts` / `topics`、HTTP 以外のトリガー、`*.` Egress、`wasm-isolate` の Binding、`gpu: true`、`oci-pod`、isolate の `deny` 以外の Egress / `replicas != 1` / `wasm-isolate` の CPU、永続ボリューム併用時の `replicas > 1`、DNS-1123 ラベル違反のワークロード名、予約ボリューム名・予約シークレット名・`X` と `X_PREVIOUS` の併用などを拒否します（`wasm-isolate` の Binding・`gpu: true`・`oci-pod` は D-1/D-2/D-3 承認済みの M1 スコープ外）。詳細は `docs/architecture.md` を参照してください。
- ホスト監視（M1-03）は既知制約があります: PodSecurity `restricted` を維持するため、control コンテナにホスト `/proc` を hostPath マウントしません。そのため監視はコンテナの `/proc` を読むことになり、PID 系の値にはコンテナスコープとの差があります（`loadavg` / `uptime` / `meminfo` はホスト値を示します）。collector の `MOTHERBASE_HOST_PROC_ROOT` による proc root 指定機能は将来の高度な配備向けに維持しますが、インストールマニフェストからは配線しません（依頼主承認済み: PodSecurity restricted 優先・案 A）。
- 初期管理者作成用の Bootstrap token と CLI 用 API トークン（`mb_...`）は別物です。Bootstrap token は初期管理者作成専用で、CLI の Bearer トークンには使えません。
- 保存済みの旧設定（M2 機能を含むもの）は互換読み込みされ、未対応ワークロードは `unsupported` ステータスで表示されます。サーバー起動は失敗しませんが、次回はクリーンな M1 設定を push してください。
- Go サーバーは Linux 専用です。macOS や Windows ではビルドできません。
- Web UI は `docs/tech_stack.md` の指定スタック（D-5 承認済みの制約を含む）に適合しています: SolidJS v2、CSS Modules、`@ui-sdk/core` + `@ui-sdk/solid`（0.1.0-beta.26）、`@spectrum-css/tokens` による Adobe Spectrum 2 トークン、TanStack Solid 群（alpha/rc 含む）、uPlot（`@dschz/solid-uplot`）、CodeMirror 6。Adobe Spectrum 2 には公式 Solid コンポーネントが存在しないため、トークン CSS と `@ui-sdk/solid` コンポーネントで構築しています（D-5 承認済み）。TanStack の `solid-table` / `solid-form` / `solid-pacer` / `solid-db` は Solid 2 非互換（issue #2342）のため、core パッケージ＋薄いアダプタで利用しています。`@dschz/solid-flow` + `elkjs` は M2 予定・未導入です。
- `mise run dev` は Web UI の Vite 開発サーバーのみを起動します。バックエンドを同時に起動する統合開発タスクはありません。
- TLS: `gateway.tls.mode` と ACME 設定（`gateway.tls.email` / `domains` / `storage_dir`）は制御プレーン起動時に固定され、変更は push 時に拒否されます（再起動・再配備が必要）。`custom` モード内での証明書・鍵ファイルのパス変更と内容の更新だけがライブ反映・再読込されます。ACME の 443 公開・HTTP-01 チャレンジ経路・永続ストレージは `mb init` が生成するマニフェストで配線されます（実 k3d で内部 TLS（Service 443 → pod 8443）のハンドシェーク・443 公開・HTTP-01 経路・seed 配線を確認済み。実 ACME 発行（Let's Encrypt・公開 DNS）は外部要因のため N/A・未検証。詳細は「ACME (TLS) 配備」を参照）。
- 管理プレーンとワークロードは Host で分離されます。管理 API・認証エンドポイント・管理 UI・トークン管理は管理 Host でのみ提供され、ワークロード HTTP・S3 HTTP（`/s3/`）・内部 invoke は管理 Host 以外の Host でのみ提供されます（管理 Host ではこれらが 404、非管理 Host では管理ルートが 404 になります）。管理 Host は `gateway.admin_host`（明示設定時、ACME `domains` などの配信ドメインと重複不可）を優先し、未設定なら環境変数 `MOTHERBASE_PUBLIC_URL` のホスト部分、それも未設定なら `localhost` です。セッション・OIDC flow Cookie に `Domain` 属性は付けず、CSRF の Origin 検証はリクエスト Host ではなく管理 Host と比較します。
- S3 署名 URL（`CreateSignedURL`）はワークロードプレーンの公開 origin（control の環境変数 `MOTHERBASE_WORKLOAD_URL`）で発行されます。インストーラーが生成するマニフェストは `mb init` が出力するワークロード URL を設定します（例: k3d は `mb.localhost:<port>`）。`MOTHERBASE_WORKLOAD_URL` が未設定の場合、ループバックのローカル開発では `MOTHERBASE_PUBLIC_URL` から導出します（`localhost` は `mb.localhost` に置き換え）。非ループバックの公開 URL では設定が必須で、管理 origin へのフォールバックは行いません。`MOTHERBASE_WORKLOAD_URL` は管理 Host とは異なるホストである必要があります。
- k3s: `mb init --runtime k3s` は既存クラスタへのマニフェスト適用のみで、自動インストール（`--install-k3s`）は無効化されています。`MOTHERBASE_PUBLIC_URL` は既定で `http://localhost` のままなので、リモート公開時は Deployment の環境変数 `MOTHERBASE_PUBLIC_URL` と `MOTHERBASE_WORKLOAD_URL` を実環境の URL に上書きしてください（k3d は自動ポート選択に対応）。443 の公開・ACME チャレンジ経路はマニフェストに含まれます。
- `mise run e2e:k3d` は一時 k3d クラスタ上で、インストール、healthz/readyz、Web UI、Pod 分離・NetworkPolicy、REQ-07 cross-namespace CNI 拒否（未署名 admin 401・正当な gateway 公開ルート 200・workload 間拒否）、内部 TLS（Service 443 → pod 8443）ハンドシェーク、ホスト監視メトリクス（コンテナ `/proc` 既知制約）、CLI 認証、JS isolate（`workerd`）と JS Pod のデプロイ・Gateway 応答、シークレット/SQLite/KV リース/S3/ログ、世代 2 push と世代 1 ロールバックまでを検証します。実 k3s・ACME 実発行・マルチノードは対象外です。
- `mise run e2e:render` は実 control / isolate-runner / workerd / 偽 OIDC サーバーを使い、`tests/browser/` の Playwright Test で全 Web UI 画面の描画・レイアウト・計算済みスタイル・操作・エラー表示を検証します。スクリーンショットのベースライン比較は Chromium プロジェクトのみで行い、Firefox / WebKit は DOM・レイアウト・計算済みスタイルを検証します。
- S3 互換ストレージの既定クォータは合計 2 GiB・バケットあたり 2 GiB です。KV は名前空間あたり既定 64 MiB・10,000 エントリ上限で、インメモリのため control 再起動で内容は消失します（リースの fencing token は永続化されます）。成果物と暗号化シークレットは control のデータ PVC に永続化され、再起動後も保持されます（バックアップ/リストアは未実装です）。

## 認証・セキュリティ設定の注意

- **OIDC**: 有効化時、`auth.builtin.oidc.redirect_url` は絶対 http(s) URL でパスが `/auth/oidc/callback` に完全一致する必要があります（クエリ・フラグメント・userinfo 不可）。`allowed_emails` は検証済みメール（`email_verified: true`）の一致で `viewer` を許可するアクセスゲートであり、`admin` / `operator` を付与するには `role_mappings` の明示が必要です。`require_email_verified` は既定 `true`（true は `email_verified: true` を要求、false は未検証メールを許容）です。
- **Cloudflare Access**: `email_verified` は公式 Cloudflare JWT 仕様どおり任意で、欠落は許容、明示的な `false` は拒否されます（`true` または欠落のみ許可）。認証後も一致する `role_mappings` または `default_role` がなければアクセスできず、暗黙の `admin` 付与はありません。
- **セッション Cookie / CSRF**: セキュア Cookie モードでは Cookie 名が `__Host-mb_session` と `__Host-mb_oidc_flow` になり、`Secure` 属性が付与されます。旧 `mb_session` / `mb_oidc_flow` は非セキュアモードでのみ受け付けます。Cookie 認証の非安全メソッド（GET/HEAD/OPTIONS 以外）は、リクエストと同一 origin（scheme + host）の `Origin` ヘッダーを要求し、`Logout` も CSRF 保護されます。
- **API トークンの既定ロール**: `mb token create`・API・Web UI の既定ロールは `viewer` です。`operator` / `admin` を付与する場合は明示的に指定してください。

## スコープ外（Non-Goals）

単一ノードでのシンプルさと保守性を守るため、以下は明確にスコープ外とします。

- マルチノードクラスタ対応（単一ノード `k3s` / `k3d` 専用）
- 汎用 Dockerfile のビルドおよび独自コンテナレジストリ運用
- PostgreSQL / MySQL 等の重量級 RDBMS の管理
- カスタム Binding プラグイン機構

## クイックスタート

### 前提条件

- **Linux** で実行します（Go サーバーは Linux 専用です）。
- [mise](https://mise.jdx.dev/) をインストール済みであること。ツールのバージョンは `.config/mise.toml` で固定されています。
- `git`、POSIX シェル、coreutils（`mkdir`、`mktemp`、`awk` など）を利用できること。
- **C コンパイラー（gcc など）**: `mise run test:go` は `CGO_ENABLED=1` で `go test -race` を実行するため、gcc と関連ビルドツールが必要です。
- **ネットワーク**: 初回の `mise run setup`（pnpm、Go モジュール、スキル復元）、`proto:check` / `proto:generate`（buf のリモートプラグイン）、`audit`、`build:image` / `e2e:k3d`（Docker イメージとベースイメージ）で必要です。セットアップ完了後の通常のビルドとテストは、キャッシュがあればローカルで実行できます。
- **Docker**: `mise run build:image` と `mise run e2e:k3d` で必要です。`k3d` と `kubectl` は mise で管理されます。
- **inotify 上限**: k3s / k3d クラスタを複数起動する環境では `fs.inotify.max_user_instances` が不足することがあります。現在値は `cat /proc/sys/fs/inotify/max_user_instances` で確認できます。128 などの小さい値でクラスタ作成に失敗する場合は、検証中だけ一時的に増やし、終了後に元へ戻してください（恒久変更しないでください）。

  ```sh
  orig=$(cat /proc/sys/fs/inotify/max_user_instances)
  sudo /usr/sbin/sysctl -w fs.inotify.max_user_instances=1024
  # 検証終了後
  sudo /usr/sbin/sysctl -w fs.inotify.max_user_instances="$orig"
  ```

  `/usr/sbin` が `PATH` にない環境では `/usr/sbin/sysctl` を絶対パスで指定してください。

### セットアップと検証

```sh
mise install
mise run setup
mise run build
mise run test
```

- `mise run` 実行時に `Config files in ... are not trusted` と表示される場合は、先に `mise trust` を実行してください。
- `mise run setup` は `.tmp/go` を作成し、`go mod download`、`pnpm install --frozen-lockfile`、`pnpm exec skills install --frozen-lockfile`、`@motherbase/api` のビルドを順に実行します。スキル復元に失敗した場合はそこで停止します。`.agents/skills` は `skills-lock.json` から復元され、`mise run test:check` で全エントリーの存在とハッシュが検証されます。
- `mise run build` は `@motherbase/api`、Web UI（`internal/webui/dist` の古い資産を掃除してからビルド）、Go バイナリー（`dist/motherbase` / `dist/mb`）をビルドします。
- `mise run test` は次の検証をまとめて実行するゲートです。
  - `mise run test:check`: `pnpm exec vp check`（フォーマット・lint）、`pnpm exec tsc -b`、スクリプトテスト、`proto:check`、`gitleaks`（git / dir）、ライセンス検査、Vitest 整合性検証、workspace 定義（sort / check）、スキル検証、`spec:check`、Go 静的検証（`gofmt` / `go mod verify` / `go mod tidy -diff` / `go vet` / `golangci-lint`）。
  - `mise run build:web`: Web UI のビルド確認。
  - `mise run test:go`: `go test -race -count=1`、生成・ベンダーコード（`gen/` と `third_party/`）を除く Go カバレッジ 75% 以上の検証、workerd 実テストの必須実行。
  - `mise run test:coverage`: 全 TypeScript ワークスペースのテストとカバレッジしきい値の検証。
- フォーマットや lint を自動修復する場合は `mise run check` を実行します。
- 個別実行は `mise run test:check`、`mise run test:ts`、`mise run test:go`、`mise run test:coverage` に加え、実ブラウザー検証の `mise run e2e:render`（初回は `mise run e2e:install`）と k3d E2E の `mise run e2e:k3d` を使います。`test:coverage` 単体は TypeScript のみが対象です（Go のカバレッジは `test:go` で検証します）。
- `mise run build:image` は Docker イメージ `motherbase:dev` をビルドします。`mise run audit` は依存関係の脆弱性を監査します。
- `mise run proto:generate` は一時ディレクトリーへ生成して検証・後処理してから `gen/go` と `packages/api/src/gen` を置き換えます。途中で失敗しても既存の生成物は破壊されません。`mise run proto:check` は生成結果との一致を検証します。
- `mise run spec:check` は要件定義と技術スタックの整合性を検証します。`mise run release:check` は `test` → `audit` → `e2e:render` → `e2e:k3d` → `node scripts/check-requirements.mjs --release` を順に実行します。`e2e:render` には Playwright ブラウザー、`e2e:k3d` には Docker / k3d / kubectl と `fs.inotify.max_user_instances >= 1024` を満たす準備済みホストが必要です（ホスト設定は変更しません）。現時点では `--release` は合格（ブロッカー 0 件）です（M1-03 は PodSecurity restricted を優先して既知制約として承認済みの partial・release_blocking=false、実 ACME 発行は外部要因のため N/A・未検証）。

`internal/runtime/isolate` の workerd 実行を伴うテストは、ルートの devDependency として固定された `workerd`（`node_modules/workerd/bin/workerd`）を使います。`mise run test:go` は `MOTHERBASE_WORKERD_BIN` と `MOTHERBASE_REQUIRE_WORKERD=1` を設定するため、バイナリーが欠落している場合はテストをスキップせず失敗します。mise タスク外で実行する場合は、同じ環境変数を設定するか、`workerd` を `PATH` に置いてください。

### 起動と CLI

```sh
mise run build
mise run build:image
mise run mb -- init --runtime k3d --image motherbase:dev
```

`mise run build` で `dist/mb` を生成してから `build:image` を実行してください。`mb init` は `--host-port` を省略すると空きホストポートを自動選択し、管理 URL（`localhost` ホスト）とワークロード URL（`mb.localhost` ホスト）の両方と Bootstrap token を出力します。管理 UI・CLI・API 操作には管理 URL（`localhost`）を使います。特定のポートを使う場合だけ `--host-port <port>` を指定します。他プロジェクトの k3d クラスタを指定・変更しないでください。

出力された URL をブラウザで開き、Bootstrap token と任意の管理者ユーザー名・8 文字以上のパスワードを入力して初期管理者を作成します（Bootstrap token は初期管理者作成専用で、セットアップ完了後は無効です）。初回の API トークンは、サインイン後の Web UI「API トークン」画面から作成できます。セットアップ前であれば CLI でも作成できます。

```sh
mise run mb -- token create my-cli --role admin \
  --bootstrap-token-file /path/to/bootstrap-token \
  --admin-username admin \
  --admin-password-env ADMIN_PASSWORD
```

Bootstrap token は `mb init` の出力に表示され、再実行すると同じ値が再利用されます。必要なら `kubectl -n motherbase get secret motherbase-secrets -o jsonpath='{.data.bootstrap-token}' | base64 -d` で確認できます（表示した値は秘匿してください）。

CLI 操作は `mise run mb -- <args>` で実行します。URL と API トークンは環境変数 `MOTHERBASE_API_URL`（または `MOTHERBASE_URL`）/ `MOTHERBASE_TOKEN`、または `--api-url` / `--token` で指定します。`--token` には Bootstrap token ではなく `mb_` プレフィックスの API トークンを指定してください。

```sh
export MOTHERBASE_API_URL=<mb init が出力した URL>
export MOTHERBASE_TOKEN=<API トークン (mb_...)>

mise run mb -- schema
mise run mb -- diff
mise run mb -- push
mise run mb -- pull
mise run mb -- status
mise run mb -- artifacts list <workload>
mise run mb -- rollback <workload> --generation <n>
printf '%s' "$SECRET_VALUE" | mise run mb -- secret set <name> --stdin
mise run mb -- secret list
mise run mb -- token create <name> --role operator
```

- `mb token create` の `--role` 既定値は `viewer` です（API・Web UI と同じ）。`operator` / `admin` は明示指定が必要です。
- `mb push --force` はリビジョン競合の上書き専用です。削除保護されたデータベースの削除・保護解除には別途 `--force-delete-protected` が必要です。
- `mb push` は M1 検証をローカルとサーバーの両方で実行します。未対応の M2 機能を含む設定や、`gateway.tls.mode`・ACME 設定（`email` / `domains` / `storage_dir`）を変更する設定は拒否されます。
- HTTPS 終端をリバースプロキシで行う場合などは、control の環境変数 `MOTHERBASE_PUBLIC_URL` と `MOTHERBASE_SECURE_COOKIES=true`（または `--secure-cookies`）を設定すると、セッション Cookie が `__Host-mb_session`、OIDC フロー Cookie が `__Host-mb_oidc_flow`（`Secure` 付き）になります。外部から S3 署名 URL を使う場合は `MOTHERBASE_WORKLOAD_URL` もワークロードプレーンの公開 origin に合わせて設定してください。
- TLS モードと ACME 実行設定は制御プレーン起動時に固定されます。`gateway.tls.mode`（`off` / `custom` / `acme`）や `gateway.tls.email` / `domains` / `storage_dir` を変更するには再起動・再配備が必要で、push では拒否されます。同じ `custom` モード内での証明書・鍵ファイルのパス変更・内容更新はライブ反映・再読込されます。
- `mise run mb` は実行前に `build:go` を実行します。設定の正規形式は `motherbase.yaml` です。`mb schema` はサーバーを必要とせず JSON Schema を出力し、エディター補完や検証に利用できます。未対応フィールドは `deprecated` / 説明付きで出力されます。シークレットの値は暗号化して保存され、`mb pull` は値を返しません。

### ACME (TLS) 配備

`mb init` は `--tls-mode` / `--acme-email` / `--acme-domain`（複数回指定可）/ `--acme-storage-dir` を受け取り、ACME 用の 443 公開・HTTP-01 チャレンジ経路・永続ストレージ配線を生成します。TLS 設定は control Deployment の環境変数（`MOTHERBASE_GATEWAY_TLS_MODE` / `_EMAIL` / `_DOMAINS` / `_STORAGE_DIR`）で渡され、control は初回起動時に既定設定へ `gateway.tls` を注入します。TLS モード・ACME 設定は起動時固定のため、以後の push で変更する設定は拒否されます（再起動・再配備が必要です）。

1. `mb init` に ACME 設定を渡してインストールします（`mode: acme` では email と domains が必須で、欠落や不正なモードは `mb init` が明示エラーで停止し `off` へフォールバックしません）。
   ```sh
   mise run mb -- init --runtime k3d --image motherbase:dev \
     --tls-mode acme --acme-email ops@example.com --acme-domain app.example.com
   ```
   `motherbase.yaml` でも同じ `gateway.tls` 値を維持してください（`mode` / `email` / `domains` / `storage_dir` の変更は push で拒否されます）。
2. `gateway.tls.storage_dir` は永続ボリューム `motherbase-data`（`/var/lib/motherbase` にマウント）内の専用パスに配置します。省略時は `/var/lib/motherbase/acme` です。ルートファイルシステムは読み取り専用のため、指定する場合は `/var/lib/motherbase/` 配下を指定してください。証明書・アカウント鍵は control の再起動後も保持されます。
3. 443 公開と HTTP-01 チャレンジ経路:
   - k3d: `mb init` は k3d の `--host-port`（既定は空きポート自動選択）に加え、ACME 時にホストの 443 番を load balancer の 443 番（control Service 443 → gateway `:8080`）へマッピングします。HTTP は Service 80 → gateway `:8080` で `/.well-known/acme-challenge/` に応答し、HTTPS は 443 → gateway `:8080` で TLS 終端します。内部通信用の TLS リスナーは 8443 番で公開します（内部 control URL は `https://motherbase-control:8443`）。ホスト 443 が使用中の場合は解放するか、別ホスト/環境を使用してください。既存の k3d クラスタにはポートマッピングが自動追加されないため、必要なら `mb init` で作り直してください。
   - k3s: `motherbase-control` Service は 80 → 8080（HTTP）と 443 → 8080（HTTPS/ACME TLS）を公開し、内部通信用の TLS リスナーは 8443 番で公開します（クラスタ内の control URL は `https://motherbase-control:8443`）。Ingress `motherbase` には `/.well-known/acme-challenge/` のパスを control Service 80 番へルーティングするルールを含めています。
   - gateway は HTTP リクエストと TLS ClientHello（HTTP-01 / TLS-ALPN-01 を含む）を判別して処理し、certmagic の HTTP-01 ハンドラーで `/.well-known/acme-challenge/` に応答します。HTTP の readiness / liveness probe も従来どおり `:8080` のまま動作します。
4. 再起動後、`https://<domain>/` へ接続して証明書が提示されることを確認します。ACME の実発行には公開 DNS と外部 ACME サーバーへの到達（control から外向き 443/TCP）が必要です。

### 開発サーバー

```sh
mise run dev
```

`mise run dev` は `@motherbase/api` をビルドしたうえで、Web UI の Vite 開発サーバーを起動します。`/auth` と `/motherbase.v1` はバックエンドへプロキシされます。バックエンドの URL は環境変数 `MOTHERBASE_API_URL` で指定できます。

### k3d E2E とクリーンアップ

```sh
mise run e2e:k3d
# 使用するポートを固定したい場合（例: 18080。空いているポートを指定してください）
MOTHERBASE_E2E_PORT=18080 mise run e2e:k3d
```

`mise run e2e:k3d` は `build` と `build:image` の完了後に、一意な名前（`motherbase-e2e-<PID>-<suffix>`）の一時 k3d クラスタを `127.0.0.1` 上に作成してインストールし、成功・失敗・シグナル受信のいずれでもそのクラスタだけを削除します。`MOTHERBASE_E2E_PORT` を未設定にすると空きループバックポートを自動選択し、設定した場合は事前に利用可否を確認します。

検証範囲は、`mb init` による導入、`/healthz`・`/readyz`、Web UI、control / isolate-runner / ワークロードの Pod 分離と NetworkPolicy、REQ-07 cross-namespace CNI 拒否（isolate-runner:8082・control Service 443 への直通拒否、未署名 admin 401、正当な gateway 公開ルート 200、workload 間拒否）、内部 TLS（Service 443 → control pod 8443）ハンドシェーク、ホスト監視メトリクス（コンテナ `/proc` の既知制約下での整合）、Bootstrap token からの管理者・API トークン作成、`mb push` による JS isolate（`workerd`）と JS Pod のデプロイと Gateway 経由応答、シークレット・SQLite（FTS5 / `sqlite-vec`）・KV リース・S3・ログ、世代 2 の push と世代 1 へのロールバックまでです。終了時は一時クラスタ・スクラッチディレクトリ・一時 kubeconfig を片付け、既存 k3d クラスタと既定 kubeconfig が変更されていないことを確認します。実行には Docker、k3d / kubectl、十分な inotify インスタンス数が必要です。E2E は `/proc/sys/fs/inotify/max_user_instances` が 1024 以上か読み取り専用で確認し、不足時はホスト設定を変更せず一時的な対処方法を表示します。実 k3s や ACME 実発行の検証は含みません（M1-14 の CPU 上限強制は e2e:k3d 範囲外で N/A、実 workerd テストで検証）。

### 実ブラウザー E2E レンダリング検証（e2e:render）

```sh
mise run e2e:install
mise run e2e:render
mise run e2e:render -- --project=chromium-desktop tests/browser/smoke.spec.ts
mise run e2e:render -- --update-snapshots
```

`mise run e2e:render` は `build` の完了後に `tests/browser/tsconfig.json` の型チェックを実行し、`tests/browser/` の Playwright Test スイートを起動します。初回は `mise run e2e:install` で Playwright の Chromium / Firefox / WebKit バイナリーを導入してください。

- **対象画面**: 認証・初期セットアップ・パスワード/OIDC ログイン・セッション失効、シェル（ナビゲーション・モバイルサイドバー・スキップリンク・ユーザーメニュー）、概要（ホストメトリクス・ポーリング）、API トークン、設定 YAML エディター（編集・差分・反映・競合・スキーマダウンロード）、ワークロード（成果物アップロード・有効化・ロールバック）、シークレット、SQLite、S3、KV、ログ、パスキー（Chromium の CDP 仮想認証器）、各画面の読み込み・エラー状態を検証します。
- **実環境**: 各テストは実 `dist/motherbase control`・実 `isolate-runner`・実 `workerd`・Gateway・CLI `mb`・Connect JSON API・偽 OIDC サーバー（discovery / JWKS / PKCE 検証付き authorize / RS256 token）を使います。偽 OIDC は管理者・閲覧者・拒否クレームのフローを実コールバックまで通過させます。
- **プロジェクト**: `chromium-desktop`（1440×900）、`chromium-mobile-dark`（390×844・ダーク・mobile/touch）、`firefox-desktop` / `webkit-desktop`（1280×800）。全プロジェクトで DOM・レイアウト・計算済みスタイル・操作を検証し、スクリーンショットのベースライン比較は Chromium プロジェクトのみ行います（Firefox / WebKit は画像比較なし）。ロケールは `ja-JP`、タイムゾーンは `Asia/Tokyo`、`prefers-reduced-motion: reduce` で固定します。
- **スクリーンショット**: ベースラインは `tests/browser/*.spec.ts-snapshots/` に保存されます。更新は `mise run e2e:render -- --update-snapshots` を実行し、差分画像を確認してからコミットしてください。動的なメトリクス値・時刻・トークンシークレット・署名 URL などはマスクします。
- **並列実行と分離**: 既定のワーカー数は `min(6, availableParallelism())` です。`PW_WORKERS=2 mise run e2e:render` で上書きできます。テストは共有状態を持たず、テストごとに動的なループバックポートと一時ディレクトリー（`/tmp/opencode`、なければ OS の一時ディレクトリー）で独立したバックエンドを起動します。並列実行でも各バックエンドは一意のポート・データディレクトリー・シークレットを使います。
- **診断と失敗時情報**: 全ページ・ポップアップのコンソールエラー/警告、`pageerror`、失敗リクエスト、HTTP 5xx を自動収集し、明示的に許可した中断以外はテストを失敗させます。失敗時は Playwright の trace / スクリーンショットと、シークレットを伏せたサーバーログを成果物に添付します。
- **クリーンアップ**: 成功・失敗・シグナル受信のいずれでもブラウザー・サーバープロセス（プロセスグループ）・偽 OIDC サーバー・一時ディレクトリーを削除します。Docker、k3d クラスタ、ポート 8080 は使用しません。
- **ゲート**: `mise run release:check` は `test`・`audit`・`e2e:render`・`e2e:k3d`・`check-requirements.mjs --release` の順で実行します。`e2e:k3d` は Docker / k3d / kubectl と `fs.inotify.max_user_instances >= 1024` が必要で、ホスト設定は変更しません。

### リポジトリー構成

| パス | 内容 |
| :--- | :--- |
| `cmd/motherbase` / `internal/app` | サーバーエントリーポイントと 3 ロール（control / isolate-runner / pod-wrapper）の起動 |
| `internal/configspec` | `motherbase.yaml` のパース・正規化・検証と JSON Schema 生成 |
| `internal/control` | コントロールプレーン API、状態管理、設定同期、ログ・ホスト監視連携 |
| `internal/auth` | 認証・認可（Passkey / OIDC / 前段認証、API トークン） |
| `internal/store` / `secrets` / `artifacts` / `logging` / `hostmonitor` | 永続化、シークレット暗号化、アーティファクト世代、ログ、ホスト監視 |
| `internal/data/{sqlitedb,kv,s3}` | Shared SQLite、インメモリ KVS、S3 互換ストレージ |
| `internal/gateway` / `mesh` | Gateway、Binding プロキシ、Zero-Trust メッシュ |
| `internal/runtime/{isolate,pod,k8s,protocol}` | JS / Wasm Isolate、Pod 実行、k8s 調停、ランタイム間プロトコル |
| `internal/cli` / `install` | `mb` CLI と k3d / k3s インストーラー |
| `proto` / `gen` / `packages/api` | Protobuf 定義、生成コード、TypeScript API クライアント |
| `apps/web` | SolidJS 製 Web UI |
| `deploy` / `tests/acceptance` | k8s マニフェスト、受け入れテスト |
| `third_party` | ベンダー済みコードとライセンス通知 |

## ドキュメント

- [アーキテクチャ設計](./docs/architecture.md) — ワンイメージ・マルチロール構成、Zero-Trust 許可制メッシュ、`motherbase.yaml` 仕様
- [機能一覧（Capability Map）](./docs/features.md) — M1 実装済み機能と M2 / M3 予定機能の区分
- [技術選定（Tech Stack）](./docs/tech_stack.md) — Go バックエンド・SolidJS v2 フロントエンドの採用ライブラリと選定理由
- [開発ロードマップ](./docs/roadmap.md) — 設計一体・3 段階マイルストーン（M1〜M3）
