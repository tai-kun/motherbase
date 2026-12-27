# MotherBase M1 要件・技術スタック適合監査報告（01-spec-conformance）

- 実施日: 2026-12-20
- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 監査種別: 読み取り専用の完全要件・技術スタック適合監査（挙動テストの合否ではなく、コード・設定・ドキュメントの実装整合を確認）
- 参照入力: `docs/roadmap.md` M1、`docs/architecture.md`、`docs/features.md`、`docs/tech_stack.md`（未コミット差分反映後の現行版）、`README.md`、`AGENTS.md`

## 0. 監査方法・証拠・制約

- コード、設定、依存定義、生成的スキーマ、Dockerfile、Kubernetes マニフェスト、Web UI 実装、テスト実装を直接読解した。既存の監査レポートやテストの結論は根拠にしていない。
- 補助的に次の読み取り専用コマンドを実行した（書き込み先は `/tmp/opencode/audit-spec-*` のみ）。
  - `GOCACHE=/tmp/opencode/audit-spec-gocache GOTMPDIR=/tmp/opencode/audit-spec-gotmp TMPDIR=/tmp/opencode/audit-spec-tmp CGO_ENABLED=0 go test -count=1 ./internal/configspec ./internal/mesh ./internal/runtime/k8s ./internal/gateway`
    - 結果: 4 パッケージとも `ok`（コードのコンパイル・単体テストの健全性確認のみ。仕様適合の証明ではない）。
  - `go run ./cmd/mb schema -o /tmp/opencode/audit-spec-schema.json`
    - 生成スキーマで trigger enum に `http`, `cron`, `once`, `queue`, `topic`, `crdt`、database に `pitr`/`deletion_protection`、`crdts`、`topics` が公開されていることを確認。
  - `find .github ...` → `.github absent`（アクティブな GitHub Actions ワークフローなし）。
  - `grep -nE 'go-chi|/chi|websocket|opentelemetry|otel|watermill|robfig|reearth' go.mod apps/web/package.json packages/api/package.json pnpm-workspace.yaml` → 一致なし。
  - `grep -nE 'ui-sdk|spectrum|tanstack|solid-flow|solid-uplot|elkjs|uplot' package.json apps/web/package.json packages/api/package.json pnpm-workspace.yaml` → 一致なし。
- リポジトリのファイル変更、コミット、クラスタ作成、`e2e:k3d`/`proto:check`/install は実施していない。

### 状態ラベル

| ラベル | 定義 |
| :--- | :--- |
| `IMPLEMENTED` | 要件・技術選定が実コードに存在し、実行時に実際に使用されている |
| `PARTIAL` | 実装・使用はあるが、要件の一部が欠落、または条件付き/限定的 |
| `NOT IMPLEMENTED` | コード・依存・実行時利用のいずれも存在しない |
| `DEFERRED-BUT-ACCEPTED-IN-CONFIG` | 実行時実装は M2/M3 の延期機能だが、M1 の設定モデル/スキーマ/検証は受理し、実行時は黙って無視するもの |

---

## 1. エグゼクティブサマリ

M1 の「動く最小基地」の骨格（one-image 3 ロール、`workerd`/`wazero`/Go Pod、Shared SQLite、KVS、S3、Gateway 認証、設定同期、シークレット、成果物ロールバック、ログ）は概ね実装されている。ただし、**M1 要件・技術スタックへの文字通りの適合は未完了**である。

最重要の確認事項:

1. **Critical — Pod/OCI ワークロードが共有 `motherbase-data` PVC 全体を read-only マウントする**。これにより Binding/Capability/Casbin ACL を経由せず、他ワークロードの SQLite DB、S3 オブジェクト、成果物、制御 DB を読み取れる（Zero-Trust データ分離の破綻）。
2. **High — M2 機能の設定が M1 スキーマで有効扱いになる**。`cron`/`once`/`queue`/`topic`/`crdt` trigger、CRDT、Topic、`pitr: true` は検証を通過して保存・表示されるが、実行時実装がない（M2 延期自体は M1 違反ではないが、M1 で受理・「有効」表示するのは設定契約違反）。
3. **High — Wasm Isolate は binding を呼べない**。WASI preview1 にソケットがなく、binding URL を環境変数に入れるだけで、SQLite/KV/S3/サービス呼び出しができない。M1 の「Wasm アプリをデータと繋ぐ」が未成立。
4. **High — OCI 脱出ハッチは pod-wrapper と等価でない**。NetworkPolicy は付くが、wrapper・シークレット注入・binding proxy・preStop がなく、宣言した secrets/bindings が実質無効。
5. **High — `fast` PVC が既定インストールで使えない**。常に `storageClassName: motherbase-fast` を参照するが、`mb init` は該当 StorageClass を作らず、CLI からストレージクラスを変更する導線もない。
6. **High — Pod の暴走防止メモリ上限が設定と不一致**。pod-wrapper は常に既定 256MiB で監視し、ワークロードの `resources.memory` を wrapper に渡していない。
7. **High — UI 基盤の指定スタックが未導入**。`ui-sdk`、Adobe Spectrum 2、TanStack Solid 群、`@dschz/solid-uplot` がなく、カスタム CSS/コンポーネント/ハッシュルーティング/SVG スパークラインで代替されている。`chi`、`coder/websocket`、OpenTelemetry も未導入（それぞれ M1 違反 / M2 延期 / M3 延期の区別あり）。
8. **High — 自動 ACME TLS の配備導線が未接続**。certmagic ライブラリはあるが、`mb init` は HTTP 8080/80 のみ公開し 443/ACME の設定口がなく、TLS 設定は制御プレーン起動時に固定され、`mb push` では再読込されない。Host ベースのルーティングも無視される。

重大度別の確定所見数（本報告）: **Critical 1、High 9、Medium 9、Low 5**（M2/M3 の単純な未実装延期は適合違反として High に数えない。ただし設定受理の沈黙無視は M1 の設定契約不備として別途計上）。

---

## 2. M1 ロードマップ適合マトリクス（逐条）

`docs/roadmap.md:5-14` の M1 各文を分解し、実コード・実行時利用有無で判定する。

| ID | M1 要件（原文の要素） | 状態 | 実行時コード・根拠 | 判定詳細 / 関連所見 |
| :--- | :--- | :--- | :--- | :--- |
| M1-1a | `motherbase control` / `isolate-runner` / `pod-wrapper` の 3 ロールをワンイメージ化 | `IMPLEMENTED` | `cmd/motherbase/main.go`、`internal/app/app.go:57-104`、`app/control.go`、`app/isolate.go`、`app/pod.go`、`Dockerfile:1-37`（`motherbase`/`mb`/`workerd` と Node を同梱） | 3 サブコマンドは実装済み。`pod-wrapper` は Kubernetes の Deployment command で実際に使われる（`internal/runtime/k8s/render.go:319-325`）。ただし OCI は wrapper を使わない（H4）。 |
| M1-1b | `mb init` による 1 コマンド導入（k3s / k3d） | `IMPLEMENTED` | `internal/cli/cli.go:143-154,764-777`、`internal/install/install.go:121-240`、`internal/install/manifest.go:61-74` | k3d はクラスタ作成・イメージ import・manifest apply・rollout 待機、k3s は `--install-k3s` 時のみ curl 導入・manifest apply を実装。導入後の既定ストレージクラス/TLS は不備（H5, H8）。 |
| M1-1c | ホスト監視 | `PARTIAL` | `internal/hostmonitor/collector.go:82-138`、`internal/control/services.go:93-125`、`internal/control/control.go:413-417`、`apps/web/src/screens/overview-page.tsx:129-148` | `/proc` とデータディレクトリの statfs を読む Collector、Connect HostService、UI 3 秒ポーリングは実在。しかし CLI/RunControl から `HostProcRoot` を設定できず、`mb init` もホスト `/proc`/ルートディスクをマウントしないため、コンテナ内 `/proc` とデータ PVC を見る部分監視（M9）。 |
| M1-2a | デュアル認証（前段認証 / 自前 Passkey・OIDC） | `IMPLEMENTED` | `internal/auth/service.go:481-528`、`auth/passkey.go:187-445`、`auth/oidc.go:126-307`、`auth/perimeter.go:15-110`、`apps/web/src/screens/auth-screen.tsx:164-191` | 前段 Cloudflare Access JWT / Tailscale、BuiltIn パスワード・Passkey（go-webauthn）、OIDC（go-oidc）が実際に認証フローで使用。 |
| M1-2b | CLI API トークン | `IMPLEMENTED` | `internal/auth/service.go:530-625`、`internal/store/tokens.go`、`internal/cli/cli.go:123-141,690-761` | `mb_` 形式トークン発行・ハッシュ保存・失効・Bearer 認証・CLI 操作が実装され実行時に使用。 |
| M1-2c | 自動 ACME TLS | `PARTIAL` | `internal/gateway/tls.go:70-89,200-239`、`internal/control/control.go:238-250,448,584-608`、`internal/install/manifest.go:316-343,399-400`、`internal/install/install.go:160-164` | certmagic の ACME runtime は実装され、`gateway.Serve` で TLS listener を作る。しかし `mb init` はコンテナ 8080 / Service 80 / k3d hostPort→80 のみで 443/ACME チャレンジ経路・CLI 設定口がない。TLS 設定は起動時に固定され `PushConfig` で更新されない（H8）。 |
| M1-2d | CORS・セキュリティヘッダ・レートリミット | `IMPLEMENTED` | `internal/gateway/security.go:107-365`、`internal/gateway/gateway.go:143-221`、`internal/control/config_server.go:473-482` | `main` の前に CORS・security headers・token bucket rate limit を実行し、`PushConfig` で live 更新する。CORS preflight も実装。 |
| M1-3a | JS Isolate（`workerd`） | `IMPLEMENTED` | `internal/runtime/isolate/workerd.go:112-367,448-500`、`internal/runtime/isolate/server.go:290-374`、`internal/control/routing.go:128-138`、`Dockerfile:18-30` | `workerd` バイナリを実際に起動し HTTP リクエストを転送。binding は local proxy 経由。ただし設定の egress allow/allowlist は runtime で使われない（M4）。 |
| M1-3b | Wasm Isolate（`wazero`） | `PARTIAL` | `internal/runtime/isolate/wasm.go:98-280`、`internal/runtime/isolate/server.go:368-373`、`go.mod:15` | wazero で WASI preview1 モジュールを実行し、タイムアウト・メモリ上限・レスポンス上限はある。しかし binding は環境変数 URL の注入だけでソケット未公開のため利用不能、データ接続もできない（H3）。 |
| M1-3c | Go 静的バイナリ Pod | `IMPLEMENTED`（資源ガードは PARTIAL） | `internal/cli/cli.go:420-443`、`internal/runtime/pod/run.go:183-372,544-582`、`internal/runtime/k8s/render.go:311-325`、`Dockerfile:9-16` | 成果物をアップロードし、`pod-wrapper` が digest 検証・stage 後に実行する。ただし wrapper のメモリ監視が設定資源と非連動（H6）。 |
| M1-3d | JS Pod | `IMPLEMENTED`（資源ガードは PARTIAL） | `internal/runtime/pod/run.go:100-104,218-246`、`Dockerfile:18-30`（Node 同梱） | `pod-wrapper` が同梱 `node` で JS 成果物を実行。メモリ監視の非連動は H6 と共通。 |
| M1-3e | 汎用 OCI 脱出ハッチ | `PARTIAL` | `internal/runtime/k8s/render.go:292-325,374-390`、`internal/control/http.go:246-353`、`docs/architecture.md:50` | OCI Deployment・Service・NetworkPolicy は生成されるが、`pod-wrapper` なし。宣言した secrets/binding は注入されず、bootstrap/refresh は `go-pod`/`js-pod` のみ（`http.go:266,339`）。preStop もない（H4）。 |
| M1-3f | GPU パススルー | `PARTIAL` | `internal/runtime/k8s/render.go:450-455`、`internal/configspec/types.go:180` | `gpu: true` は `nvidia.com/gpu: 1` の limit を追加するだけ。NVIDIA device plugin 導入・`/dev/dri` 等のデバイス/ノード選択・設定の CLI 導線はなく、GPU が割り当てられる環境依存の部分実装（M5）。 |
| M1-3g | Graceful Shutdown / Drain | `IMPLEMENTED`（OCI は wrapper なし） | `internal/gateway/tls.go:109-131`、`internal/app/isolate.go:122-156`、`internal/runtime/isolate/server.go:215-265`、`internal/runtime/pod/run.go:267-371`、`internal/runtime/k8s/render.go:412-418` | control gateway の HTTP shutdown、isolate の inflight drain、pod-wrapper の SIGTERM→待機→SIGKILL、preStop sleep は実装。OCI は direct image のため preStop なし。 |
| M1-3h | 暴走防止ガード | `PARTIAL` | `internal/runtime/isolate/server.go:357-367,404-417`、`workerd.go:218-300`、`wasm.go:154-164`、`pod/run.go:383-411`、`internal/runtime/k8s/render.go:394-409` | isolate はセマフォ concurrency/timeout/メモリ RSS/レスポンス上限あり。pod は RSS 監視があるが既定 256MiB 固定で `resources.memory` と非連動。isolate の CPU 上限/設定可能 timeout もない（H6, M8）。 |
| M1-4a | Shared SQLite（`ncruces/go-sqlite3`・FTS5・`sqlite-vec`） | `IMPLEMENTED`（一部 PARTIAL） | `internal/data/sqlitedb/sqlitedb.go:20-23,176-264,257-263`、`go.mod:13-15`、`internal/data/sqlitedb/sqlitedb.go:20` | ncruces driver で WAL、RO/RW pool、FTS5 登録、sqlite-vec を実際に runtime の接続初期化で利用。`sqlite-vec` は `github.com/luist18/sqlite-vec-go v0.1.0-alpha.1` の init auto-extension に依存し、DB ごとの `extensions` 選択は反映しない（M7）。 |
| M1-4b | Shared SQLite 管理 Web UI | `IMPLEMENTED` | `proto/motherbase/v1/sqlite.proto:77-83`、`internal/data/sqlitedb/sqlitedb.go:295-534`、`apps/web/src/screens/sqlite-page.tsx` | DB/テーブル一覧、Query(読み取り)、Exec(書き込み)、DeleteDatabase、UI が実装済み。 |
| M1-4c | SQLited 削除保護 | `IMPLEMENTED`（力任せの bypass あり） | `internal/configspec/validate.go:613-645`、`internal/data/sqlitedb/sqlitedb.go:493-505`、`apps/web/src/screens/sqlite-page.tsx` | config transition で削除/`deletion_protection: false` を拒否し、DeleteDatabase は `force` 未指定で拒否。`mb push --force` と API `force=true` は admin が明示的に bypass 可能（設計上の逃げ道）。UI は force=false 固定。 |
| M1-4d | インメモリ KVS＆分散リース | `IMPLEMENTED` | `internal/data/kv/kv.go:61-311`、`internal/data/kv/service.go:100-240`、`proto/motherbase/v1/kv.proto:74-80` | sharded map + TTL + fencing token lease を実装し、Connect service と UI から利用。 |
| M1-4e | S3 互換ストレージ | `IMPLEMENTED` | `internal/data/s3/s3.go:187-348`、`storage.go`、`http.go:55-202`、`sigv4.go:201-431` | filesystem-backed bucket/object、Connect API、path-style SigV4 HTTP、presigned URL を実装。画像変換は M3 延期。 |
| M1-4f | PVC 4 パターン（標準/高速 × 永続/一時） | `PARTIAL` | `internal/runtime/k8s/render.go:463-574`、`internal/install/manifest.go:61-74`、`internal/control/control.go:70-75` | render は 4 パターンを生成するが、`fast` は既定で存在しない `motherbase-fast` StorageClass を参照し、`mb init` は StorageClass を作らない。よって既定 k3d/k3s では fast 系が Pending（H5）。永続 PVC 保護は既定 true 付与・prune 回避だが解除経路なし（L2）。 |
| M1-5a | k3s NetworkPolicy | `PARTIAL` | `internal/runtime/k8s/render.go:576-653`、`internal/runtime/k8s/reconcile.go:397-429` | Pod/OCI ワークロードごとに ingress/egress NetworkPolicy を生成・適用し、control からの appPort と DNS/control のみ許可。ただし control/isolate-runner 用の NetworkPolicy はなく、isolate-runner の直接呼び出し経路は保護されない（H7）。 |
| M1-5b | 短命 Capability Token | `IMPLEMENTED` | `internal/mesh/capability.go:17-176`、`internal/control/http.go:210-237,295-315`、`internal/control/http.go:355-427` | HMAC-SHA256 署名の 15 分トークンを発行・検証し、isolate/pod の binding proxy が Bearer に自動付与。direct isolate invocation の認証欠落は H7。 |
| M1-5c | Casbin ACL によるアプリ間通信許可制 | `IMPLEMENTED`（データ層 bypass は C1） | `internal/mesh/authorizer.go:20-416`、`internal/gateway/invoke.go:12-88`、`internal/data/{sqlitedb,kv,s3}` の authorize 呼び出し | Casbin の `acl`/`invoke` enforcer を実際にコンパイル・更新。サービス呼び出しは caller binding + target `allow_requests_from` の両方要求。ただし Pod の共有データ PVC マウントが read ACL を迂回（C1）。 |
| M1-6a | CLI↔Web UI 双方向同期（`push`/`pull`/`diff`/JSON Schema） | `IMPLEMENTED` | `internal/configspec/parse.go:15-68`、`canonical.go`、`validate.go`、`schema.go:12-26`、`internal/control/config_server.go:250-505`、`internal/cli/cli.go:283-493`、`apps/web/src/screens/config-page.tsx` | YAML 厳格 parse/重複 reject、canonicalize/diff/schema、optimistic base_revision/ETag、CLI push/pull/diff/schema、UI の編集/検証/反映を実装。secret 値は config に含めない。 |
| M1-6b | シークレット暗号化＆2 世代ローテーション | `IMPLEMENTED` | `internal/secrets/secrets.go:146-205,240-404`、`internal/store/secrets.go:26-162`、`internal/control/http.go:200-209` | AES-256-GCM + キーリング、`AddSecretVersion` は最新 2 版だけ保持、`ForRuntime` は current と `*_PREVIOUS` を注入。CLI/API/UI で set/list/delete。master key のオンライン rotation API は未公開だが要求は秘匿値の 2 世代。 |
| M1-6c | アーティファクト世代管理＆ロールバック | `IMPLEMENTED`（Web UI upload は欠落） | `internal/artifacts/artifacts.go:79-254`、`internal/control/workload_service.go`、`internal/control/config_server.go:856-915`、`internal/cli/cli.go:530-585`、`apps/web/src/screens/workloads-page.tsx` | アップロード、digest/世代採番、active 切替、generation 0/明示指定 rollback、CLI/UI の rollback を実装。Web UI からのアップロードと GitHub 連携はない（M6）。 |
| M1-6d | リアルタイム＆履歴ログ | `IMPLEMENTED`（WebSocket 仕様は未導入） | `internal/logging/service.go:71-216`、`internal/logging/broadcaster.go`、`internal/store/logs.go`、`internal/control/http.go:355-427`、`apps/web/src/screens/logs-page.tsx`、`proto/motherbase/v1/logs.proto:41-43` | 履歴検索と Connect ServerStream（`WatchLogs`）による live 配信、UI 自動再接続を実装。`coder/websocket` はなく、ログは WebSocket ではなく Connect stream（M3）。 |

### M1 に含まれないが設定で受理される延期項目（参考）

| 項目 | 状態 | 根拠 | M1 違反か |
| :--- | :--- | :--- | :--- |
| Cron/One-off/Queue/Topic/CRDT trigger の実行 | `DEFERRED-BUT-ACCEPTED-IN-CONFIG`（M2 延期） | `types.go:188-196`、`validate.go:400-445`、実行時は `routing.go:85-87` の HTTP のみ | 実行時未実装自体は M2 延期だが、M1 スキーマで受理し検証成功にするのは不備（H1） |
| 永続 CRDT（`reearth/ygo`） | `DEFERRED-BUT-ACCEPTED-IN-CONFIG`（M2 延期） | `types.go:155-160`、`validate.go:249-255`、runtime service なし | 同上（H1） |
| Topic fan-out（`watermill`） | `DEFERRED-BUT-ACCEPTED-IN-CONFIG`（M2 延期） | `types.go:162-166`、`validate.go:257-263` | 同上（H1） |
| SQLite PITR（WAL 継続アーカイブ） | `DEFERRED-BUT-ACCEPTED-IN-CONFIG`（M2 延期） | `types.go:144`、`sqlitedb.go:322`、UI `sqlite-page.tsx:361-362,419-420` | UI が「PITR 有効」と表示するため実質的な誤表示（H2） |
| SQLite マイグレーション/ブランチング、Canary/Blue-Green、TCP/UDP proxy、画像変換、LLM gateway、チーム RBAC、OpenTelemetry tracing、OpenAPI/テストコンソール等 | 未実装（それぞれ M2/M3 延期） | 関連依存・実装なし。`project.env`/Namespace 分離も M2 | M1 の逐条要件には含まれないため、単純未実装は M1 違反ではない（設定受理事項は H1/H2/M8） |

---

## 3. 技術スタック適合マトリクス（全行・実行時利用の確認）

「go.mod/package.json にあるだけ」ではなく、実行時コードでの利用有無を明記する。

### 3.1 Backend（Go）

| 領域 / 指定技術 | 状態 | 実使用箇所・実行時利用 / 事実 | 逸脱・延期の区別 |
| :--- | :--- | :--- | :--- |
| Go | `IMPLEMENTED` | `go.mod:3` Go 1.27、`cmd/motherbase`/`cmd/mb`、`CGO_ENABLED=0` build（`.config/mise.toml:118-120`） | 適合 |
| JS Isolate: `workerd` | `IMPLEMENTED` | `Dockerfile:18-30` で同梱、`internal/runtime/isolate/workerd.go:166-183` で `exec.Command(workerd)` 実行、`server.go:369-370` で HTTP 呼び出し | 実行時利用あり。egress 設定は別ギャップ（M4） |
| Wasm: `tetratelabs/wazero` | `IMPLEMENTED`（bindings は PARTIAL） | `go.mod:15`、`internal/runtime/isolate/wasm.go:170-219` で Runtime/RuntimeConfig/Compile/Instantiate/_start 実行 | 実行時利用あり。binding 不可は H3 |
| Shared SQLite: `ncruces/go-sqlite3`、FTS5、`sqlite-vec`、PITR/Litestream | `IMPLEMENTED`（ncruces/FTS5/vec）; PITR は `DEFERRED-BUT-ACCEPTED-IN-CONFIG`（M2） | `sqlitedb.go:20-23,229-264`（driver/`fts5.Register`）、`github.com/luist18/sqlite-vec-go@v0.1.0-alpha.1/vec.go`（`sqlite3.AutoExtension` の init）、`sqlitedb.go:322` は PITR metadata のみ。WAL は `journal_mode(WAL)`（222）だけで継続アーカイブなし | 実行時利用あり。sqlite-vec は alpha の追加依存で DB ごとの extensions を無視（M7）。PITR は M2 延期 + 誤表示（H2） |
| 永続 CRDT: `github.com/reearth/ygo` | `NOT IMPLEMENTED`（M2 延期） | `go.mod` に依存なし、`internal` に import なし、CRDT service/handler なし。設定 `crdts` だけ受理 | M1 違反ではない（M2）。設定受理は H1 |
| k3s/k8s: `k8s.io/client-go`（`SharedIndexInformer`） | `PARTIAL` | `app/control.go:263-293` で client 生成、`runtime/k8s/reconcile.go` で Get/Create/Update/List/Delete を実行。`SharedIndexInformer`/Watch/Informer は不使用、`refreshObservedWorkloads` は API Listing 呼び出し時のみ、UI は 3 秒ポーリング | client-go は実行時利用。SharedIndexInformer 行の一部未達（L4） |
| HTTP/Gateway: 標準 `net/http` + `chi` | `PARTIAL`（`chi` は `NOT IMPLEMENTED`） | `control/http.go:25` は `http.NewServeMux()`、`gateway/gateway.go` は `net/http`。`go.mod`/`grep` に `chi` なし | **M1 技術選定違反（M2）**。機能自体は net/http で成立 |
| ACME: `caddyserver/certmagic` | `PARTIAL` | `go.mod:8`、`gateway/tls.go:15,78-88,200-239` で conditional に使用。ただし `control.go` で起動時 TLS 固定、`mb init` に 443/ACME 経路なし | 実行時コードはあるが配備導線未接続（H8） |
| WebSocket: `coder/websocket` | `NOT IMPLEMENTED`（M2 延期） | `go.mod` に依存なし、`internal` に import なし。ログは Connect ServerStream（`logging/service.go:105-113`）、gateway の `proxy_test.go` の upgrade は `httputil.ReverseProxy`/`Hijack` のテストのみ | M1 のログ機能は Connect stream で代替成立。M2 の CRDT/WebSocket は延期（M3）。指定ライブラリ未導入自体は逸脱 |
| API/CLI: `ConnectRPC` (`connect-go`) | `IMPLEMENTED` | `go.mod:6`、`control/http.go:27-46` で全 Connect handler 登録、`gen/go` 生成物、`internal/cli/client.go` が Connect client、TS 側 `@connectrpc/connect-web` | 適合 |
| Event/PubSub/DLQ: `ThreeDotsLabs/watermill` | `NOT IMPLEMENTED`（M2 延期） | `go.mod`/`internal` に依存・import なし。queue/topic trigger の文字列だけ受理 | M1 違反ではない（M2）。設定受理は H1 |
| 認証: `go-webauthn/webauthn` + `coreos/go-oidc` | `IMPLEMENTED` | `go.mod:10-11`、`auth/passkey.go:11-12,67-83,187-445`、`auth/oidc.go:15,149-306`、`auth/perimeter.go:9` | 実行時利用あり |
| 認可: `casbin/casbin` | `IMPLEMENTED` | `go.mod:9`、`mesh/authorizer.go:12-14,157-268,381-397` で Enforcer を実行時にコンパイル/Enforce | 実行時利用あり。データ PVC bypass は C1 |
| Cron: `robfig/cron/v3` | `NOT IMPLEMENTED`（M2 延期） | `go.mod`/`internal` に依存なし。cron trigger は設定受理のみ、k8s CronJob も未 render | M1 違反ではない（M2）。設定受理は H1 |
| CLI/Config: `kong` + `gopkg.in/yaml.v3` + `invopop/jsonschema` | `IMPLEMENTED` | `go.mod:7,12,20`、`cli/cli.go:17-18,197-210`、`configspec/parse.go:9,16-43`、`configspec/schema.go:8-25` | 実行時利用あり（現行 docs は TOML ではなく YAML に更新済み） |
| 観測性: `log/slog` + OpenTelemetry Go SDK | `PARTIAL`（slog は `IMPLEMENTED`、OTel は `NOT IMPLEMENTED`（M3 延期）） | slog は `app/control.go:202`、`logging/handler.go` 等で使用。`go.mod`/`internal` に OTel import なし、トレース保存/可視化なし | M1 の履歴ログは slog+SQLite で成立。OTel/トレースは M3 延期（L1） |
| インメモリ KVS | `IMPLEMENTED` | `internal/data/kv/kv.go:54-311`（64 shard、TTL heap 相当の map + janitor 任意、fencing token lease）、`kv/service.go` | 実行時利用あり |

### 3.2 Frontend（TypeScript / Web UI）

| 領域 / 指定技術 | 状態 | 実使用箇所・実行時利用 / 事実 | 逸脱・延期の区別 |
| :--- | :--- | :--- | :--- |
| UI フレームワーク: SolidJS v2 | `IMPLEMENTED` | `pnpm-workspace.yaml:25,32` Solid 2.0.5、`apps/web/src/index.tsx:1-12`、`app.tsx`、各 screen の `solid-js` hooks | 適合 |
| スタイリング: CSS Modules | `IMPLEMENTED` | 各 `*.module.css` と `import styles from ...module.css`（例 `code-editor.tsx:16`, `shell.tsx:33-34`）、`global.css` | 適合 |
| UI 基盤: `ui-sdk` | `NOT IMPLEMENTED`（M1 技術選定違反） | `apps/web/package.json:12-22` に依存なし、`grep` 一致なし。`components/ui.tsx` は自作 | **M1 技術スタック違反（M2）** |
| デザインシステム: Adobe Spectrum 2 | `NOT IMPLEMENTED`（M1 技術選定違反） | Spectrum パッケージ/トークン依存なし。`apps/web/src/global.css:1-51` は `Adobe Clean` 等を模した独自 CSS 変数のみ | **M1 技術スタック違反（M1-UI）** |
| ルーティング・状態・データ: TanStack Solid 群（Router/Query/Table/Virtual/Form/Hotkeys/Pacer/DB/Store/Devtools） | `NOT IMPLEMENTED`（M1 技術選定違反） | 全 TanStack 依存なし。独自 hash routing `_routing.ts`/`shell.tsx:47,57-98`、独自 signal/table/form | **M1 技術スタック違反（M2）**。`@solidjs/router` も catalog にあるが未使用 |
| API クライアント: `@connectrpc/connect-web` | `IMPLEMENTED` | `apps/web/src/client.client.ts:1-27` で `createConnectTransport` 使用、`@motherbase/api` の生成 Connect clients、`packages/api/src/_clients.ts` | 実行時利用あり。ただし `apps/web/package.json:17-18` は 2.4.1 固定で catalog 2.4.2 と不一致、lockfile に両版（L5） |
| エディタ: CodeMirror 6 | `IMPLEMENTED` | `apps/web/src/components/code-editor.tsx:1-112` で `EditorView`、`@codemirror/lang-sql`/`lang-yaml`、`EditorState` を使用 | 適合 |
| トポロジー: `@dschz/solid-flow` + `elkjs` | `NOT IMPLEMENTED`（M2 延期） | 依存・画面・ルートなし（`apps/web/src/_routing.ts` のルートは overview/config/workloads/sqlite/secrets/logs/kv/s3 のみ） | M1 違反ではない（M2 の構成トポロジー図）。依存未導入 |
| メトリクス: `uPlot`（`@dschz/solid-uplot`） | `NOT IMPLEMENTED`（M1 技術選定違反） | `uplot`/`@dschz/solid-uplot` 依存なし。ホスト CPU 推移は自作 SVG sparkline（`overview-page.tsx:247-258`） | **M1 技術スタック違反（M3）**。ホスト監視 UI は動くが指定可視化ライブラリ不使用 |

---

## 4. セマンティック設定ギャップ（設定/スキーマが受理するが runtime が無視・部分対応）

`go run ./cmd/mb schema -o /tmp/opencode/audit-spec-schema.json` で確認できる受理項目と、実際の runtime 対応を対照する。

| 設定/機能 | スキーマ・検証での受理 | runtime の実態 | 判定と関連所見 |
| :--- | :--- | :--- | :--- |
| Trigger `cron` / `once` / `queue` / `topic` / `crdt` | `configspec/types.go:188-196` の enum、`validate.go:400-445` で型別フィールド検査（cron schedule は非空のみ、queue/topic の参照先・schedule 構文は未検証） | `routing.go:85-87` は HTTP のみ対象。`k8s/render.go` は Deployment/Service/Secret/NP/PVC のみで CronJob/Job なし。queue/topic/crdt service/scheduler なし | **DEFERRED-BUT-ACCEPTED-IN-CONFIG（M2 延期）**。実行時無視 + 検証不足（H1, M8） |
| Egress `deny` / `allow` / allowlist | `configspec/egress.go:62-167` で全モード受理、`validate.go:359-374` で validate | Pod は `render.go:576-653` で NetworkPolicy 化（allowlist は reconcile 時 DNS 解決 + TCP443 固定）。isolate は `control/http.go:236` が `AllowEgress: !IsDeny()` を送るが、`internal/runtime` に消費コードなし。workerd は `workerd.go:489` で `globalOutbound = "bindingsProxy"` 固定、wasm はソケットなし | **PARTIAL/無視**（M4）。isolate の allow/allowlist は機能しない |
| `crdts.*` 宣言（`persist`/`auth_hook`/`on_update_topic`） | `types.go:155-160`、`validate.go:249-255` は名前パターンのみ検査。bindings の `crdts.*` 参照は `validate.go:535-538` で受理し ACL も生成 | CRDT エンジン/WebSocket/認可フック/更新トピックは一切なし。`auth_hook`/`on_update_topic` の参照検証もなし | **DEFERRED-BUT-ACCEPTED-IN-CONFIG（M2 延期）** + 未検証（H1） |
| `topics.*` 宣言（`allow_publish_from`/`allow_subscribe_from`） | `types.go:162-166`、`validate.go:257-263` は名前パターンのみ。bindings `topics.*` 参照は受理 | publish/subscribe broker なし、allow list の参照検証なし、ACL は resource 名だけ生成して対応サービスなし | **DEFERRED-BUT-ACCEPTED-IN-CONFIG（M2 延期）** + 未検証（H1） |
| OCI 脱出ハッチの wrapper/env/secret/NP 等価 | `runtime: oci-pod` 受理、`image` 必須、`artifact`/`secrets`/`bindings`/`visibility`/`egress` 設定可能。`render.go:311-390` は NP を生成 | NP は適用。しかし container command/wrapper なし、`renderContainerEnv` は workload/controlURL/dataDir/`MOTHERBASE_WORKLOAD_TOKEN` のみで secrets/binding URL/capability proxy なし、preStop なし。bootstrap/refresh API は oci を拒否（`http.go:266,339`） | **PARTIAL**（H4）。宣言した secrets/bindings が無効 |
| Wasm binding | `wasm-isolate` + `bindings` 受理、`http.go:229` で BindingNames 配布 | `wasm.go:136-140` で環境変数 URL を入れるだけ。WASI preview1 にソケットなし、ホスト import なし、stdout JSON envelope のみ。`protocol.go:96-97` も明記 | **PARTIAL**（H3）。データ/KV/S3/サービスに接続不能 |
| GPU | `gpu: bool` 受理（isolate は validate で拒否 `validate.go:291-294`） | `render.go:450-455` で `nvidia.com/gpu:1` limit 追加のみ。device plugin 導入・`/dev/dri`・generic device・nodeSelector/toleration なし | **PARTIAL**（M5） |
| PITR / branching | `pitr: bool` 受理（`types.go:144`）、`DatabaseInfo.pitr` に反映（`sqlitedb.go:317-323`）、UI が「PITR 有効」表示（`sqlite-page.tsx:361-362,419-420`）。branching は設定/API なし | WAL journaling（`sqlitedb.go:222`）のみ。継続アーカイブ・スナップショット・ポイントインタイム復元・ブランチ機能なし | **DEFERRED-BUT-ACCEPTED-IN-CONFIG（M2）** + UI 誤表示（H2）。branching は M3 未実装 |
| PVC 削除保護 | Persistent volume は render 時に `motherbase.dev/deletion-protected: "true"` を常時付与（`render.go:501-508`）。prune が該当 PVC を削除しない（`reconcile.go:586-604`） | 永続 PVC の保護自体は機能するが、設定項目で on/off できず、保護解除・強制削除 API/CLI なし。ephemeral は保護対象外 | **PARTIAL / 運用上の行き止まり**（L2） |
| Public visibility / 認証 | `visibility: public|protected|internal` 検証（`validate.go:283-287`） | `gateway.go:244-260`: public は無認証、protected は `p.IsHuman()`（session/API token/perimeter）必須で未認証 401、internal は外部 404。内部呼び出しは capability+Casbin `CanInvoke` 経由 | **IMPLEMENTED**（要件は満たす）。データ PVC bypass は別所見 C1 |
| `project.env` | `types.go:31-35`、`validate.go:75-80` で必須。URL/namespace には反映されない | M2 環境分離（Namespace）延期。`grep` で runtime 使用なし | **DEFERRED-BUT-ACCEPTED-IN-CONFIG（M2）**（M8） |
| Workload `replicas` / `resources.cpu` / timeout（isolate） | `replicas` は 1 以上検証（`validate.go:288-290`）、`resources.cpu` は quantity 検証（`validate.go:391-398`） | isolate の `workloadDesiredReplicas` は常に 0（`config_server.go:175-178`）で runtime は `MaxConcurrent` セマフォ（`server.go:404-409`）。isolate の memory だけ `http.go:216-221` で使用、CPU は無視、`TimeoutMs` は固定 30000（`http.go:233`） | **PARTIAL/無視**（M8） |
| SQLite `extensions` | `types.go:143`、`validate.go:225-228` は `fts5`/`sqlite-vec` のみ許可、canonical で既定両方（`canonical.go:202-205`） | 接続初期化で必ず `fts5.Register`（`sqlitedb.go:257-263`）、`sqlite-vec-go` の `init()` が `sqlite3.AutoExtension` を常時登録。DB ごとに宣言した extensions を切り替えない | **PARTIAL/無視**（M7） |

---

## 5. 確定した逸脱所見（重大度別・期待、実際、影響、修正、回帰テスト）

### Critical

#### C1. Pod/OCI が全データを含む `motherbase-data` PVC を read-only マウントし、Binding/Casbin ACL を迂回できる
- **証拠**: `internal/runtime/k8s/render.go:469-483`（全 pod/OCI に `motherbase-data` PVC を `/var/lib/motherbase` へ readOnly mount）、`internal/control/control.go:277`（`control.db`）、`internal/artifacts/artifacts.go:38`（artifacts ディレクトリ）、`internal/data/sqlitedb/sqlitedb.go:66`（`databases/`）、`internal/data/s3/s3.go:77-79`（`s3/objects`）。設計要件は `docs/architecture.md:48,67,80` / `docs/features.md:43`（Binding と明示 ACL のみ、ワークロード単位 read/write）。
- **期待**: ワークロードは宣言した Binding と Capability Token 経由の API だけを通じてデータへアクセスする。データ分離の最終防衛線はワークロードごとの ACL。
- **実際**: Pod/OCI は `workload.Bindings` の有無に関係なく、MotherBase のデータディレクトリ全体（他ワークロードの成果物、全 SQLite DB、S3 オブジェクト、制御 DB）を read-only ではあるが直接読める。SQLite を `cat` したり S3 オブジェクトを直接読んだりする経路が ACL を経由しない。
- **影響**: Zero-Trust データ分離の Critical な破綻。あるアプリに任意コード実行を許した時点で、同じノード上の他アプリのデータ・成果物・制御 DB が漏洩する。OCI イメージにも同様にマウントされる。
- **修正案**: ワークロードに `motherbase-data` 全体をマウントしない。成果物だけを読み取り専用の専用 Projected/EmptyDir/InitContainer で stage するか、API 経由で取得する。制御プレーン用データ（`control.db`, secrets, 全 DB/S3/artifacts）とワークロード成果物を物理的に分離し、SQLite/KV/S3 は Gateway 経由のみにする。共有 PVC が必要なら per-workload subPath/専用 PVC にする。
- **回帰テスト案**: render 単体テストで「binding のない Pod に `motherbase-data` の VolumeMount が存在しない」ことを assert。k3d E2E で DB binding のない pod が `/var/lib/motherbase/databases/main.db` / S3 オブジェクトを読めず、Permission または不在になることを確認。

### High

#### H1. M2 の trigger/CRDT/Topic 設定を M1 スキーマが受理し、検証成功・保存するが runtime は完全に無視する
- **証拠**: スキーマ enum と検証は `internal/configspec/types.go:155-196`、`validate.go:400-445`、生成スキーマ（補助実行の `audit-spec-schema.json` の `triggers.items.type.enum` が `http,cron,once,queue,topic,crdt`）。`internal/configspec/parse_test.go:11-90` の architecture sample は `queue` trigger と `crdts`/`topics` を含んで Parse 成功を assert。runtime は `internal/control/routing.go:85-87` が HTTP のみ、`internal/runtime/k8s/reconcile.go` の適用型は Deployment/Service/NP/Secret/PVC のみ、queue/topic/crdt service は存在しない。
- **期待**: M1 では未対応機能を明示的にエラー/警告にするか、M2 まで実装して実行時に機能させる。設定が「有効」と受理され、Workload が deployed と表示されるなら機能するべき。
- **実際**: `mb push` は valid revision として受理し、非 HTTP trigger しか持たない Workload を保存・reconcile するが、発火処理はない。CRDT/Topic bindings には ACL が生成されるが対応サービスはない。`schedule` の cron 構文、queue 名や topic の実在、CRDT の `auth_hook`/`on_update_topic` 参照も検証しない。
- **影響**: 設定した定期実行/非同期処理/CRDT データが動かず、データが永続化されないことに気付きにくい。Config の正規状態と Web UI/CLI が嘘の成功を返す。M2 延期自体は M1 要件違反ではないが、M1 の設定契約・検証として High の不整合。
- **修正案**: M1 の `Validate` で非 HTTP trigger・`crdts`・`topics` を feature flag なしでは明示的に拒否する（または `unsupported in M1` エラー）。併せて参照整合性検証（trigger の queue/topic、topic allow list、CRDT auth_hook/on_update_topic）を追加。M2 実装時に watermill/ygo/cron と接続する。
- **回帰テスト案**: `configspec` の負のテストで cron/once/queue/topic/crdt trigger と crdt/topic 宣言が M1 設定エラーになること（または明示的な警告コードが返ること）。Control API の PushConfig テストで未対応種別が `FailedPrecondition`/`InvalidArgument` になり revision が増えないこと。E2E で未対応 trigger が deployed 表示されないこと。

#### H2. SQLite PITR フラグを受理し Web UI が「PITR 有効」と表示するが、継続アーカイブ/復元機構が存在しない
- **証拠**: `internal/configspec/types.go:144`、`internal/data/sqlitedb/sqlitedb.go:322` は `DatabaseInfo.Pitr` に設定値を返すだけ。`apps/web/src/screens/sqlite-page.tsx:361-362,419-420` が `PITR 有効`/`有効` と表示。`sqlitedb.go:213-227` は `journal_mode(WAL)` のみで、`grep` 上 `litestream`/WAL archive/バックアップ/復元 API は存在しない。`docs/roadmap.md:22` の M2 項目（SQLite PITR）。
- **期待**: M1 では `pitr: true` を拒否/無効表示にするか、実装するなら WAL 継続アーカイブとポイントインタイム復元を提供する。
- **実際**: 設定・スキーマ・UI は PITR 有効を約束するが、ランタイム/API/CLI/UI に復元手順がなく、WAL ファイルを消した場合の復旧手段もない。M2 延期の機能を M1 の設定と UI が「有効」と誤認させる。
- **影響**: バックアップがあると誤認して運用し、障害時にデータ復旧不能。M1 設定契約の重大な虚偽表示。
- **修正案**: M1 では `pitr: true` を検証エラーまたは未対応フラグとして明示し、UI は「M2 で対応予定/未対応」と表示する。M2 で Litestream 相当の継続アーカイブ・スナップショット・復元 API/CLI を実装する。
- **回帰テスト案**: M1 で `pitr: true` が設定エラーになること、または未対応表示になること。M2 実装後はスナップショット作成→書き込み→指定時刻復元の E2E テスト。

#### H3. Wasm Isolate は binding URL を環境変数に持つだけで、binding を呼べずデータへ接続できない
- **証拠**: `internal/runtime/isolate/wasm.go:136-140` に「WASI preview1 exposes no sockets... cannot call them until host-side WASI bindings exist」と明記。`internal/runtime/protocol/protocol.go:96-97` も同旨。`wasm.go:174-219` は WASI preview1 を instantiate し `_start` を呼び stdout の JSON envelope を HTTP response に変換するだけ。`handleWasm` に binding proxy 呼び出しのホスト import はない。
- **期待**: M1 の「JS / Wasm / Go アプリを安全にデプロイしてデータと繋ぐ」、Wasm Isolate の binding 利用。
- **実際**: Wasm ゲストは SQLite/KV/S3/サービス binding を呼べない。環境変数に URL が入っているため契約上は対応しているように見えるが、実際のソケット/HTTP ホスト API がない。
- **影響**: Wasm ワークロードは計算/envelope 返却しかできず、M1 データ基盤と接続できない。Wasm 実行層を選ぶ実用アプリが作れない。
- **修正案**: wazero のホストモジュールで binding proxy への HTTP クライアント（または WASI HTTP/preview2）を暴露し、`MOTHERBASE_BINDING_*` URL を実際に呼べるようにする。少なくとも binding 非対応を M1 設定エラー/明示警告とし、対応済みと誤認させない。ゲスト向けの正式なリクエスト/レスポンス契約を定義する。
- **回帰テスト案**: Rust/Go の WASI テストゲストが署名付き binding 経由で `SQLiteService/Query` を実行し結果を返せること。ソケットなしでは binding access が拒否されることの明示テスト。

#### H4. OCI 脱出ハッチは pod-wrapper と等価ではなく、secrets/bindings/ライフサイクル/セキュリティ環境が欠落する
- **証拠**: `internal/runtime/k8s/render.go:292-325`: `isOCI` 分岐は `container.Image = workload.Image` を設定するだけで、`pod-wrapper` command・`renderLifecycle`・secret/binding 環境注入を行わない。`render.go:394-410` の env は `MOTHERBASE_WORKLOAD`, `MOTHERBASE_CONTROL_URL`, `MOTHERBASE_DATA_DIR`, `MOTHERBASE_WORKLOAD_TOKEN` のみ。`internal/runtime/pod/run.go:544-571` の wrapper だけが `boot.Secrets` と binding env / capability token を注入。`internal/control/http.go:266,339` は OCI を bootstrap/refresh 対象外とし、`render.go:317` の security context も wrapper と異なる。設計は `docs/architecture.md:50`「OCI 脱出ハッチ利用時も同等の環境変数・NetworkPolicy を適用する」。
- **期待**: OCI にも宣言 secrets の注入、binding proxy / capability token 更新、Termination preStop/drain、同等の isolation 設定。NetworkPolicy は同等。
- **実際**: NetworkPolicy だけは生成される。OCI コンテナは wrapper なしで起動し、`workload.secrets` と `workload.bindings` は実行時に一切注入されない。長期有効な派生 `MOTHERBASE_WORKLOAD_TOKEN` が Secret env として OCI に渡るが、bootstrap API は `oci-pod` を拒否するため用途不明のまま露出する。
- **影響**: 実用的な OCI ワークロードがデータ/シークレットへ接続できず、M1 の脱出ハッチ要件を満たさない。Graceful drain も wrapper の preStop/drain と等価でない。OCI に機密トークンを露出する攻撃面も生じる。
- **修正案**: OCI コンテナを `pod-wrapper` 経由で起動できるようにする（entrypoint/init container で wrapper を注入、または sidecar で binding proxy/capability refresh を提供）。OCI に secrets/binding 環境を wrapper と同一ルールで注入し、`handlePodBootstrap` の runtime 判定を OCI 対応にするか wrapper 自前の secret 配布にする。不要な `MOTHERBASE_WORKLOAD_TOKEN` は OCI に渡さない。
- **回帰テスト案**: render テストで OCI の env に secrets と binding URL が存在し、preStop/termination と wrapper 相当が設定されること。E2E で OCI イメージが secret を読み、binding 経由で DB を問い合わせ、SIGTERM で graceful 終了できること。

#### H5. 既定の `mb init` 環境で `fast` PVC パターンが使用不能（StorageClass 未作成・CLI 導線なし）
- **証拠**: `internal/runtime/k8s/render.go:34-35` で `defaultFastStorageClass = "motherbase-fast"`、`render.go:194-200,496,545-549` で `tier: fast` の PVC/エフェメラルテンプレートが `storageClassName: motherbase-fast` を参照。`internal/install/manifest.go:61-74` の生成物は Namespace/SA/Role/RoleBinding/Secret/PVC(母艦)/Deployment/Service のみで StorageClass を含まない。`internal/install/install.go:160-164` の k3d 引数にも StorageClass 導入なし。`internal/app/control.go:46-61,85-99` の ControlOptions/flags に StandardStorageClass/FastStorageClass はなく、`renderOptionsFrom`（`internal/control/control.go:456-477`）の上書き値を外から設定できない（テストの programmatic Options のみ）。`grep -R StorageClass` は render/test/CLI でなく、作成コードなし。
- **期待**: 4 パターン（標準/高速 × 永続/一次）が既定インストールで利用可能。少なくとも `mb init` で必要な StorageClass を作るか既存クラスを選択できる。
- **実際**: 標準 (`local-path`) は k3s/k3d に存在する想定で動作するが、`fast` 系は存在しないクラスを指定するため PVC は `Pending` のまま。利用者が StorageClass を手作業で作らない限り、4 パターン中の 2 パターンが機能しない。`mb init`/CLI にストレージクラス設定口もない。
- **影響**: M1 データ基盤の PVC 4 パターン要件が既定環境で未達。Workload が volume 待ちで起動しない。高速ティアを選択する設定が valid として push されるのに reconcile は失敗/待機する。
- **修正案**: `mb init` のマニフェストに高速用 StorageClass（例: local-path の別名/プロビジョナまたは実ストレージに応じたクラス）を追加するか、`--fast-storage-class`/`--standard-storage-class` を `ControlOptions`/CLI に追加して `RenderOptions` へ渡す。存在しないクラスは検証/警告する。k3d/k3s のマニフェストに StorageClass を含める。
- **回帰テスト案**: `RenderManifests` に fast 用 StorageClass が含まれること、または CLI で指定したクラスが PVC に反映されること。k3d E2E で fast persistent/ephemeral 両方の PVC が `Bound` になること。存在しないクラス指定時の明確なエラー/警告テスト。

#### H6. Pod の暴走防止メモリ上限が `resources.memory` と連動せず、既定 256MiB 固定で誤 kill する
- **証拠**: `internal/runtime/k8s/render.go:394-410` の `renderContainerEnv` は `MOTHERBASE_WORKLOAD`, `MOTHERBASE_CONTROL_URL`, `MOTHERBASE_DATA_DIR`, `MOTHERBASE_WORKLOAD_TOKEN` のみで `MOTHERBASE_MEMORY_LIMIT_BYTES` を設定しない。`internal/app/pod.go:97` は env 未設定時 0、`internal/runtime/pod/run.go:496-498` が `MemoryLimitBytes <= 0` を 256MiB に固定。一方 `internal/runtime/k8s/render.go:442-449` は config の `resources.memory` を Kubernetes limit に設定する。
- **期待**: `resources.memory`（または k8s の limit）と pod-wrapper の RSS 監視が同じ/整合した上限を使い、M1 の resource limit / runaway guard を矛盾なく提供する。
- **実際**: 例: `resources.memory: 512Mi` の Pod を Kubernetes は 512Mi まで許すが、wrapper は 256MiB で RSS を監視して SIGKILL する。逆に 128Mi 設定なら kubelet OOM kill が先に起き wrapper の監視値は無関係。設定を変えても wrapper の guard は変わらない。
- **影響**: 大きめの正当な Pod が予告なく落ちる、または設定したリソース上限の一部が実行時に無視される。M1 の資源保護/暴走防止の信頼性が低い。
- **修正案**: `renderContainerEnv` で `resources.memory` を parse した byte 数を `MOTHERBASE_MEMORY_LIMIT_BYTES` として渡す（未指定なら k8s limit との関係を明示し、wrapper 監視を無効にする/別途上限を設定）。併せて CPU/メモリの設定値を Pod wrapper と Kubernetes 双方で同じソースから計算する。
- **回帰テスト案**: render テストで `resources.memory: 512Mi` が env の `MOTHERBASE_MEMORY_LIMIT_BYTES` に 536870912 として出ること。integration/unit で子プロセスが設定上限を超えた時だけ kill され、256MiB 固定でないことを確認するテスト。

#### H7. Zero-Trust メッシュの NetworkPolicy が isolate-runner/control を保護せず、isolate 呼び出しも capability を検証しない
- **証拠**: `internal/install/manifest.go:61-74` は control/isolate-runner 用 NetworkPolicy を作らない。`internal/runtime/k8s/render.go:576-603` の NetworkPolicy は Pod/OCI workload のみ。`internal/runtime/isolate/server.go:313-320` の `serveInvocation` は `X-MotherBase-Workload` と `X-MotherBase-Artifact-Digest` ヘッダだけを読み、internal secret も capability も検証せずに実行に進む（control 側 `handleIsolateRuntimeConfig` だけが internal secret を検証）。`routing.go:128-138` が gateway から同ヘッダを付けるが、isolate-runner Service `:8082` は直接到達可能な設計。
- **期待**: `docs/architecture.md:74-80` の「すべての内部アプリはデフォルト拒否。Pod 間通信を全面遮断。Gateway が Capability Token を検証」。isolate 呼び出しは gateway の認証・visibility・Capability/Casbin を経てのみ実行される。
- **実際**: 管理対象 Workload の NetworkPolicy は ingress を control ラベルのみ・egress を DNS/control のみに制限するため Workload 間直接通信は概ね塞がれる。しかし isolate-runner Pod には NetworkPolicy がなく、同一 namespace の非管理 Pod/ノード内プロセスから `motherbase-isolate-runner:8082` へ直接アクセスできる。その場合、公開範囲 `internal` の Workload も、protected の外部 Gateway 認証も、capability 発行の Gateway 検証も経由せず isolate を実行できる（active digest を入手できれば）。
- **影響**: Zero-Trust メッシュの defense-in-depth が破れ、isolate workload の認可バイパス・実行強制の経路が残る。M1 の「NetworkPolicy + 短命 Capability Token + Casbin ACL による許可制」を完全には満たさない。
- **修正案**: isolate-runner/control にも default-deny の NetworkPolicy を追加し、ingress は control Pod からのみ（`:8082`）、egress は DNS と control のみ許可。isolate invoke には gateway が short-lived 署名トークン/内部シークレット入りヘッダを付与し、isolate-runner で必須検証する。直接リクエストは 401/403 にする。namespace 外/管理外 Pod の分離も NetworkPolicy で保証する。
- **回帰テスト案**: `mb init` で生成される全 Deployment（control/isolate-runner）に NetworkPolicy が存在することの render テスト。isolate-runner への直接 HTTP リクエストが 401 になること、および NetworkPolicy で許可されない Pod からの接続が拒否される E2E。

#### H8. 自動 ACME TLS の配備導線・動的反映・Host ルーティングが未完成
- **証拠**: certmagic 実装は `internal/gateway/tls.go:70-89,200-239`。`internal/control/control.go:238-250` は起動時に `srv.TLSConfig()` を `gateway.Serve` へ渡し、`tlsConfigFromSpec`（`control.go:584-608`）は起動時にしか計算しない。`PushConfig` は `config_server.go:473-482` で authorizer と security だけ更新し TLS は更新しない。`mb init` の control Deployment はコンテナ 8080 のみ（`manifest.go:316-343`）、Service は 80→8080（`manifest.go:399-400`）、k3d は hostPort→80 のみ（`install.go:160-164`）、`controlPublicURL` は常に `http://localhost...`（`manifest.go:305-314`）。`gateway.go:214` は Host を渡すが `control/routing.go:147` は `MatchRoute(_, method, path)` と Host を無視。`docs/roadmap.md:10` の M1 自動 ACME TLS。
- **期待**: ACME 証明書取得に必要な 80/443/HTTP-01/TLS-ALPN 経路、設定方法、証明書更新、`mb push` の TLS 設定反映、カスタムドメインの Host ルーティングが M1 で成立する。
- **実際**: `certmagic` の TLSConfig 構築/ユニットテストはあるが、既定インストールは HTTP 8080/80 のみで TLS を expose せず、ACME email/domains を渡す CLI/マニフェスト導線がない。TLS モード変更を `mb push` しても起動中の listener/serving config は変わらず、再起動が必要。複数ドメインを設定しても `MatchRoute` は Host を無視し path だけでルート選択する。
- **影響**: M1 の「自動 ACME TLS」「カスタムドメイン」が実際の単一イメージ導入では使えない/設定変更が反映されない。Host が異なる複数アプリのルーティング衝突が起きる。
- **修正案**: `mb init` に TLS/ACME の設定・443 ポート/Service/k3d マッピングを追加するか、少なくとも README に手動手順ではなく自動設定を実装する。`PushConfig` で TLS 変更を検知して listener を安全に reload/再生成する（または制御プレーンの rolling restart を明示）。Route に Host/Domain を追加し `MatchRoute(host,...)` で Host を評価する。`controlPublicURL` を設定可能にする。
- **回帰テスト案**: custom TLS 証明書での HTTPS 起動テスト、`mb init --dry-run` の 443/Service 設定テスト、`PushConfig` で TLS 設定変更後に新設定が反映されるテスト、Host が異なる同一 path のルーティングテスト。ACME はステージング/モック issuer で ManageSync 統合テスト。

#### H9. 指定 UI 基盤（`ui-sdk`、Adobe Spectrum 2、TanStack Solid 群）が実装に存在せず、独自実装で全面置換されている
- **証拠**: `apps/web/package.json:12-22` の依存は CodeMirror 6、ConnectRPC、SolidJS、`@motherbase/api` のみ。`pnpm-workspace.yaml:17-34`、root `package.json` にも `ui-sdk`、Spectrum、TanStack Solid 群はない（`grep` 一致なし）。`apps/web/src/components/ui.tsx` は独自コンポーネント、`apps/web/src/_routing.ts`/`shell.tsx:47,57-98` は独自 hash routing、`apps/web/src/global.css:1-51` は Adobe Clean 等を模した独自 CSS 変数。`docs/tech_stack.md:33-41` の指定（SolidJS v2, CSS Modules, ui-sdk, Adobe Spectrum 2, TanStack Solid 群, connect-web, CodeMirror 6, solid-flow+elkjs, solid-uplot）。
- **期待**: M1 Web UI は指定の UI ビヘイビア基盤、Spectrum 2 トークン/デザインシステム、TanStack Router/Query/Table/Virtual/Form/Hotkeys/Pacer/DB/Store/Devtools を薄いアダプタ層で吸収して利用する。
- **実際**: SolidJS v2/CSS Modules/Connect-web/CodeMirror 6 は使うが、ui-sdk・Spectrum 2・TanStack は一切導入されず、独自の UI コンポーネント、CSS 変数、hash ルーター、signal ベース状態、手書きテーブル/フォームで置換されている。トポロジー画面自体もなく solid-flow/elkjs は M2 延期として未導入、メトリクス描画も uPlot でなく SVG。
- **影響**: 指定技術スタックへの適合性が M1 UI の基盤部分で不成立。デザイントークン/アクセシビリティ/ルーティング/データフォーム/仮想スクロール/キーボード/Devtools の標準化が失われ、将来の M2/M3 UI 追加時に全方位で手戻りする。見た目を模倣しても仕様上の採用技術ではない。
- **修正案**: `ui-sdk`、Adobe Spectrum 2 のトークン/コンポーネント（または公式互換パッケージ）、TanStack Solid 群を導入し、互換性メモに従い薄いアダプタ層で既存画面を段階移行する。`@solidjs/router` 等の未使用 catalog 依存は整理する。どうしても採用変更する場合は `docs/tech_stack.md` とユーザー承認を更新する（コードだけ先に逸脱させない）。
- **回帰テスト案**: 依存定義と import 実使用を検査する workspace/CI テスト（指定ライブラリの import を必須化、または意図的例外を明示）。UI スモークテストで Spectrum コンポーネント/トークン、TanStack Router 遷移、Form/Query の利用を確認。既存画面の a11y/ルーティング回帰テストを維持。

---

### Medium

#### M1. ホスト監視グラフが指定 `uPlot`（`@dschz/solid-uplot`）不使用の自作 SVG
- **証拠**: `apps/web/src/screens/overview-page.tsx:247-258` が `<svg><polygon>/<polyline>` を手書き（`_metrics.ts` の `sparklinePoints`）。`package.json`/`pnpm-workspace.yaml` に `uplot`/`@dschz/solid-uplot` なし。
- **期待**: `docs/tech_stack.md:41` の `uPlot`/`@dschz/solid-uplot` をホスト監視時系列に使用。
- **実際**: 自作 SVG スパークライン。機能的には簡易表示できるが、指定技術選定ではない。
- **影響**: 高頻度更新・タイムライン/レイテンシ可視化の標準ライブラリ不使用。M1 ホスト監視 UI の技術スタック逸脱。
- **修正案**: `@dschz/solid-uplot`（または互換アダプタ）を導入し、CPU/メモリ/レイテンシ履歴の uPlot コンポーネントへ移行。不要なら仕様変更を明文化。
- **回帰テスト案**: overview の描画テストで uPlot コンテナ/系列が描画され、データ更新で再描画されること。依存チェックで指定ライブラリ import を確認。

#### M2. HTTP/Gateway で指定 `chi` がなく `http.NewServeMux` を使用
- **証拠**: `go.mod:5-24` に `chi` なし。`internal/control/http.go:24-59` は `http.NewServeMux()` に Connect handler とパスを登録。`internal/gateway/gateway.go` は `net/http` の自前 middleware 処理。
- **期待**: `docs/tech_stack.md:15` の「標準 net/http + chi」を Gateway のルーター/ミドルウェア構成に使用。
- **実際**: net/http は使用するが chi は未導入・未使用。ルーティング/ミドルウェアは ServeMux と独自実装。
- **影響**: M1 Gateway の明示的技術選定違反。ルートパラメータ/ミドルウェア再利用性・可観測性の標準化が失われる。
- **修正案**: `github.com/go-chi/chi/v5` を導入し、Connect handler/API/予約パス/ミドルウェアを chi Router へ移行（Gateway は ReverseProxy ミドルウェアとして統合）。または仕様側を更新する。
- **回帰テスト案**: 既存の API/ゲートウェイ/ルート優先順位テストを chi 移行後も実行し、404/405、reserved path、CORS、rate limit の回帰を確認。

#### M3. 指定 `coder/websocket` が未導入（M1 ログは Connect ServerStream で代替、M2 の WS/CRDT/PubSub は延期）
- **証拠**: `go.mod`/`internal` に `coder/websocket` import なし。`internal/logging/service.go:105-113` は Connect `ServerStream[LogEntry]`、`proto/motherbase/v1/logs.proto:41-43` は `WatchLogs` streaming RPC。`internal/gateway/proxy_test.go:328` の upgrade テストは stdlib `Hijack` 経由の proxy テストで WebSocket ライブラリ不使用。`docs/roadmap.md:21` の WebSocket/SSE ゲートウェイは M2。
- **期待**: `docs/tech_stack.md:17` の `coder/websocket` をリアルタイムログ・CRDT・Pub/Sub に活用。
- **実際**: M1 ログは Connect の HTTP streaming で成立しており、coder/websocket は未導入。CRDT/PubSub 自体が M2 延期。接続前認可フックや WebSocket ゲートウェイもない。
- **影響**: M1 のログ機能は動くが、指定ライブラリ/アーキテクチャ（WebSocket 終端）への適合性はない。M2 着手時に WebSocket 基盤の追加が必要。
- **修正案**: M1 のログを WebSocket にすると決めているなら coder/websocket を導入して接続認可を実装。Connect streaming を正式採用するなら docs/tech_stack.md を改定し、M2 の CRDT/PubSub 実装時に coder/websocket を導入する。
- **回帰テスト案**: WS upgrade と認可/再接続の統合テスト（採用時）。Connect stream の再開/切断/バックプレッシャテストは既存どおり。

#### M4. Egress 設定が isolate で無視され、Pod の allowlist も TCP 443・reconcile 時 DNS 固定に限定
- **証拠**: `internal/control/http.go:236` は `AllowEgress: !workload.Egress.IsDeny()` を `IsolateRuntimeConfig` に渡すが、`internal/runtime` に `AllowEgress` の利用箇所はない（`grep` で protocol 定義と control 設定のみ）。`internal/runtime/isolate/workerd.go:489` は常に `globalOutbound = "bindingsProxy"`、`wasm.go` はソケットなし。Pod 側 `internal/runtime/k8s/render.go:634-648` は allowlist を reconcile 時に `ResolveHost` して CIDR 化し、TCP port 443 のみ許可。`docs/features.md:44`、architecture sample `egress`.
- **期待**: Workload の egress toggle/allowlist（allow/deny/ホスト一覧）が実行時ポリシーとして機能する。
- **実際**: isolate の `allow`/allowlist は一切許可されず常に binding proxy 経由のみ（外部 API 呼び出し不能）。Pod の allowlist は 443 固定、DNS 解決結果を reconcile 時に固定するため CDN/動的 IP/80/非 443、WebSocket 等に対応できず、DNS 失敗時は reconcile 全体が失敗する。
- **影響**: 設定の `egress: allow` や許可ドメイン指定が期待どおり動かず、外部連携アプリが動作しない。逆に deny 既定は安全側だが、仕様の機能提供は不足。
- **修正案**: isolate に許可された egress proxy（allowlist 検証付き）を実装するか、M1 では isolate で `allow`/allowlist を検証エラーにする。Pod は NetworkPolicy + egress proxy（FQDN/動的 DNS/ポート制御）または明示ポート仕様に拡張し、reconcile 失敗の扱いを明確化。
- **回帰テスト案**: isolate で `egress: allow` が外部 endpoint に到達できること（または設定エラー）、allowlist 外が拒否されること。Pod allowlist の 443/80/ダイナミック DNS と、許可外アクセスの拒否テスト。

#### M5. GPU パススルーは `nvidia.com/gpu: 1` の resource limit のみで、デバイス/プラグイン/ノード割当の実装がない
- **証拠**: `internal/runtime/k8s/render.go:450-455` の `if workload.GPU` が `nvidia.com/gpu` を 1 つ追加するだけ。`render.go:36` の既定リソース名は programmatic `RenderOptions.GPUResourceName` で上書き可能だが CLI/env からの設定口がない（`app/control.go:46-61,85-99`）。`/dev/dri`、device plugin、nodeSelector/affinity/toleration、RuntimeClass のコードなし。`docs/architecture.md:31`/`features.md:11` は `/dev/dri` 等も含む GPU/ハードウェアパススルー。
- **期待**: GPU/ハードウェアデバイスを Pod 層へ割り当て、GPU がない/未導入環境で適切に検証/表示する。
- **実際**: NVIDIA device plugin とノードラベルが外部で導入され、そのリソース名を使う環境でだけ Deployment の limit が設定される。`/dev/dri` 等の汎用デバイス、ドライバ/プラグインの導入、GPU 割当可能性の検証はない。
- **影響**: `gpu: true` が設定されても環境によっては Pod が Pending のまま、または Intel/AMD iGPU では動かない。要件の「GPU パススルー完備」は部分実装。
- **修正案**: CLI/ControlOptions から GPU resource name/device plugin 種別/device mount を設定可能にし、`/dev/dri` 等の汎用デバイスパススルー（HostPath/device plugin）と nodeSelector/toleration を生成する。GPU 未有効環境では設定検証で警告/エラーにする。
- **回帰テスト案**: render テストで GPU resource/device/nodeSelector が期待どおり設定されること。k3d + モック/実 GPU 環境で `gpu: true` Pod がスケジュールされデバイスを認識できること、GPU 未導入時に明確なエラーとなること。

#### M6. README / features が約束する Web UI アーティファクトアップロードと GitHub 連携が存在しない
- **証拠**: `docs/features.md:12`「CLI / Web UI からのビルド済みアーティファクト直接アップロード、および GitHub リポジトリ連携」、`README.md:12`「CLI / Web UI / GitHub 連携から...デプロイ可能」。実際に `grep -R uploadArtifact apps/web/src` は 0 件（UI の upload は S3 画面のみ）。Workloads UI `apps/web/src/screens/workloads-page.tsx` は一覧・成果物一覧・ロールバックのみで upload API を呼ばない。実際のアップロードは CLI `internal/cli/cli.go:427` の `UploadArtifact` のみ。GitHub 連携の実装/依存/API は `internal`/`apps`/`packages`/`proto` になし。
- **期待**: M1 で Web UI からビルド済み成果物を直接アップロードでき、README/features の記載が実装と一致する。
- **実際**: CLI 専用。Web UI は設定 YAML の push で `artifactDigests: {}` 固定（`config-page.tsx:165-171`）であり、新規成果物を画面から配備できない。GitHub リポジトリ連携は存在しない。
- **影響**: ユーザー向けドキュメントの虚偽表示。GUI 運用者が CLI なしでデプロイできず、GitHub 連携を前提とした導線が欠落。
- **修正案**: Web UI にファイル/成果物アップロードと digest 指定 push を実装する。GitHub 連携を実装するか、M2/M3 の延期であることを docs/README に明記して「可能」と書かない。少なくとも機能一覧の表現を現実に合わせる。
- **回帰テスト案**: Web UI コンポーネントテストでファイル選択→`artifacts.uploadArtifact`→設定 push の呼び出しを確認。API/E2E で UI upload が世代を作ること。GitHub 連携を実装するなら webhook/認証/同期テスト。

#### M7. SQLite の DB ごと `extensions` 設定が実行時に反映されず、sqlite-vec は alpha の自動拡張常時登録
- **証拠**: `internal/configspec/types.go:143`、`validate.go:225-228`、`canonical.go:202-205` は宣言した `extensions` を保持。`internal/data/sqlitedb/sqlitedb.go:257-263` は全接続で無条件に `fts5.Register`。`sqlitedb.go:20` のブランク import `github.com/luist18/sqlite-vec-go` はモジュールソース `vec.go` の `init()` で `sqlite3.AutoExtension(bindings.Register)` を実行し、全 DB に sqlite-vec を常時登録する。`sqlitedb.go:317-323` は設定値を `DatabaseInfo.Extensions` に返すだけ。
- **期待**: `databases.<name>.extensions` が `[fts5]` や `[]` ならその DB で sqlite-vec を有効にしない、または両方常時提供する仕様に設定を合わせる。`sqlite-vec` の追加 alpha ライブラリの選定理由/代替を明記する。
- **実際**: どの DB でも FTS5 と sqlite-vec が常に利用可能で、設定は表示メタデータとしてのみ機能する。`sqlite-vec` は `v0.1.0-alpha.1` の第三者ライブラリに依存する。
- **影響**: 設定の意図（拡張機能の最小化/互換性）が無視され、監査上「拡張機能なし」と表示しても実際は有効。alpha 依存のサプライチェーン/API 安定性リスク。
- **修正案**: DB ごとの connection initializer で指定 extensions に応じて fts5/vec を登録する（vec は条件付き AutoExtension 制御または個別 DB ロード）。`sqlite-vec` のライブラリ選定を docs/tech_stack に明記し、可能なら安定版/公式バインディングへ移行する。
- **回帰テスト案**: `extensions: [fts5]` の DB で `vec_version()` が失敗（または設定仕様で明示的に成功）、`extensions: [sqlite-vec]` で vec0 が使えること。DB ごとの状態が混ざらないことの並列テスト。

#### M8. `project.env`、isolate の `replicas`/CPU/timeout、trigger 参照など、受理されるが実行時に沈黙無視/未検証の設定が残る
- **証拠**: `project.env` は `types.go:31-35` / `validate.go:75-80` だけで runtime 使用なし（M2 Namespace 分離延期）。isolate の `replicas` は `types.go:181` と `validate.go:288-290` で 1 以上を受理するが `config_server.go:175-178` は常に 0 を返し、runtime は `server.go:404-409` の `MaxConcurrent` だけ。`resources.cpu` は `validate.go:391-398` で受理するが `http.go:216-221` は memory だけ parse し、`TimeoutMs` は `http.go:233` 固定 30000。`validate.go:412-437` は cron schedule を非空のみ確認、queue/topic 名の実在や重複、CRDT の `auth_hook`/`on_update_topic` 参照を検証しない。
- **期待**: 受理する設定は実行時に効くか、明示的に未対応/延期エラーにする。参照フィールドは存在確認する。
- **実際**: isolate のスケール指定や CPU 上限は無視され、`project.env` は表示だけ、壊れた参照や cron 式も valid として push 可能。UI/API は保存成功を返す。
- **影響**: ユーザーの設定意図と実行資源が乖離し、SLA/スケーリング誤認。誤設定が本番まで通る。
- **修正案**: M1 で未使用フィールドは検証エラー/警告（`env` は M2 機能として明示、isolate の `replicas` は禁止または `MaxConcurrent`/レプリカへ意味を定義）。CPU/timeout を runtime config に反映。参照チェックと cron parser 検証を追加。
- **回帰テスト案**: isolate の `replicas`/`resources.cpu` 設定時に明確な仕様どおりの反映またはエラーを確認。未知 queue/topic/crdt auth_hook 参照、不正 cron 式の負テスト。

#### M9. ホスト監視が単一ノードのホストではなくコンテナ `/proc` とデータ PVC の statfs を見る
- **証拠**: `internal/control/control.go:413-417` は `HostProcRoot: normalized.HostProcRoot`（CLI `RunControl` では未設定で空→`/proc`）、`DiskPath: normalized.DataDir`。`internal/app/control.go:85-99` の binds に host-proc/root 設定なし。`install/manifest.go:262-342` に hostPath `/proc` やホストルートのマウントなし。`hostmonitor/collector.go:95-118` は `/proc/stat`, `/proc/meminfo`, `/proc/loadavg`, `/proc/uptime`, statfs(DataDir)。
- **期待**: M1「ホスト監視」が単一ノードホストの CPU/メモリ/ディスク/負荷を表示する。
- **実際**: 既定ではコンテナ名前空間の `/proc`（環境によりホスト値/コンテナ値が混在）と `DataDir` のファイルシステムを見る。制御コンテナは read-only ではないが hostPath マウント無し。`HostProcRoot` はテスト用 programmatic オプションだけで、CLI/インストールから設定できない。
- **影響**: ホスト全体の空き容量/負荷と異なる値を表示する可能性があり、監視目的の信頼性が不足。M1 ホスト監視は PARTIAL。
- **修正案**: `mb init` で host `/proc`（必要なら host root の `/` read-only）を hostPath でマウントし、割当可能なDiskPath/ProcRoot を安全に設定する。CLI/env で `MOTHERBASE_HOST_PROC_ROOT`/disk path を公開し、コンテナ制約を docs に明記する。k3s/k3d で root ディスク statfs を計測する。
- **回帰テスト案**: manifest に hostPath mount が入っていることのテスト。collector の fixture テストに加えて、k3d 上でホストの disk total と UI 表示の整合を確認する E2E（許容誤差付き）。

---

### Low

#### L1. OpenTelemetry が未導入（M3 延期のトレーシング行）
- **証拠**: `go.mod`/`internal` に `opentelemetry`/`otel` import なし。`docs/tech_stack.md:24` は `log/slog` + OpenTelemetry Go SDK と SQLite 経由の可視化を記載。slog 自体は使用（`app/control.go:202` 等）。`docs/roadmap.md:31` の軽量分散トレーシングは M3。
- **期待**: tech_stack 行のうちトレースは OTel Go SDK で収集し SQLite/UI に表示。
- **実際**: M1/M3 とも OTel 依存・トレース保存/表示なし。
- **影響**: 現時点の M1 機能（構造化ログ/履歴）は成立するが、tech_stack 記載の観測性は未達。M3 から着手必要。
- **修正案**: M3 で OTel Go SDK、span processor、SQLite exporter/trace UI を実装。それまでは docs に未実装を明記するか、slog のみの現状に合わせる。
- **回帰テスト案**: trace span が要求 ID で記録され UI/API で参照できること。M1 では未導入の明示チェック/ドキュメント整合。

#### L2. PVC 削除保護は既定 true 固定で解除/強制削除 API がなく、運用上の行き止まりがある
- **証拠**: `render.go:501-508` は永続 PVC に常に `motherbase.dev/deletion-protected: "true"` を付与し、`reconcile.go:598-600` はその注釈があると削除をスキップする。`reconcile.go:485-518` はラベル/注釈更新のみ。CLI/API/UI に解除/削除コマンドなし、設定 `VolumeSpec` に deletion protection フィールドもない。`docs/features.md:38` は「永続ボリュームの削除保護に対応」。
- **期待**: 永続 PVC 削除保護が提供され、運用者が意図的に解除/削除できる管理経路がある（または docs に恒久保護と明記）。
- **実際**: 永続 PVC は保護されるが、Workload 削除後も誰も解除・削除できない孤児 PVC が残る。ephemeral は保護されない。UI/CLI に管理機能なし。
- **影響**: ストレージ容量が回収できず、トラブル時のクリーンアップがクラスタ手作業になる。機能の完成度は PARTIAL。
- **修正案**: `deletion_protection`（または `retain`）を volume 設定/管理 API に追加し、管理者による明示解除/force 削除を実装。UI/CLI のボリューム一覧/削除導線を用意する。
- **回帰テスト案**: reconcile が注釈付き PVC を保持し、保護解除/force 削除後に削除されるテスト。Workload 削除時の意図した PV 保持/解放の E2E。

#### L3. isolate-runner が `motherbase-data` PVC を read-only マウントしており「PVC 不可」のアーキテクチャ記述と不一致
- **証拠**: `docs/architecture.md:48`「PVC 不可」とあるが、`internal/install/manifest.go:363-364` は isolate-runner コンテナに `motherbase-data` PVC を `/var/lib/motherbase` readOnly マウントする。`internal/runtime/isolate/server.go:343` が成果物をその dataDir から読むため。
- **期待**: Isolate 層は PVC を持たず、成果物は制御プレーンから読み取り/転送する分離設計。
- **実際**: isolate-runner 自身は共有 PVC を読む（ゲスト環境には data path を渡さないため workerd/wasm ゲストが直接読む経路はないが、Pod 攻撃面/設計記述との不整合）。
- **影響**: アーキテクチャの隔離保証の記述と manifest が不一致。共有 PVC が isolation runner の侵害時に全データ読み取り面になる。
- **修正案**: 成果物専用の読み取り専用ボリューム/API 配布に分離し、必要データだけを isolate-runner に渡す。設計記述を更新するなら理由とゲスト非公開を明記。
- **回帰テスト案**: install manifest で isolate-runner の VolumeMount が `motherbase-data` 全体でないこと（専用 artifacts volume 等）。isolate-runner 侵害を想定したアクセス範囲テスト。

#### L4. `k8s.io/client-go` の `SharedIndexInformer` によるリアルタイム監視がなく、GET/List/ポーリングのみ
- **証拠**: `docs/tech_stack.md:14` は `SharedIndexInformer` によるリアルタイム監視を記載。`internal/runtime/k8s/reconcile.go` は操作ごとの Get/Create/Update/List、`internal/control/config_server.go:690-738` の Observe は API 呼び出し時に Deployment Get するだけ。`apps/web/src/screens/overview-page.tsx:138-140` は 3 秒 `setInterval` polling。`NewSharedIndexInformer`/Watch/Informer のコードなし。
- **期待**: client-go の SharedIndexInformer で Deployment/Pod/PVC 等の状態変化をリアルタイム監視する。
- **実際**: 状態観測は API リクエスト時と UI ポーリング頼み。Watch 接続/キャッシュ/イベント駆動の更新なし。
- **影響**: M1 の「k3s API 調停・監視」は基本操作できるが、状態の即時性・API 負荷・スケール性が仕様の想定より弱い。M1 技術スタック行の一部未達。
- **修正案**: client-go SharedIndexInformer/Workqueue を導入し、Deployment/Service/PVC/NetworkPolicy のイベントで WorkloadState を更新する。UI はイベント/SSE/Connect stream で更新する。不要なら tech_stack を現行設計に合わせる。
- **回帰テスト案**: fake client-go で Watch イベントにより WorkloadStatus が push なしで更新されることのテスト。UI/API のポーリング停止後の状態反映テスト。

#### L5. `apps/web` の ConnectRPC バージョンが workspace catalog と不一致で、lockfile に複数版が混在
- **証拠**: `apps/web/package.json:17-18` は `@connectrpc/connect: 2.4.1` / `@connectrpc/connect-web: 2.4.1` を直接固定。`pnpm-workspace.yaml:21-22` の catalog は 2.4.2。`pnpm-lock.yaml:115,320-326` に 2.4.1 と 2.4.2 の両方が存在。`packages/api/package.json:17-18` は catalog 利用。
- **期待**: ts-template の catalog 一元管理に従い、workspace 間で同じ ConnectRPC バージョンを使う。
- **実際**: Web と API パッケージでマイクロバージョン違いが混在し、型生成/transport のバージョン乖離と重複依存が発生する。`check-workspaces` は catalog 未使用の直接固定を検出しない。
- **影響**: RPC 互換性のデバッグ困難、lockfile 肥大、ts-template 依存管理ルール違反（機能は現状動く）。
- **修正案**: `apps/web/package.json` を `"@connectrpc/connect": "catalog:"`, `"@connectrpc/connect-web": "catalog:"` に統一する（または catalog を 2.4.1 に合わせる）。check-workspaces に catalog 強制チェックを追加する。
- **回帰テスト案**: workspace 検証スクリプトが catalog 外の固定バージョンを拒否するテスト。lockfile に単一バージョンのみ存在することを確認。

---

## 6. プロセス要件・テンプレート適合監査

| 要件 | 判定 | 証拠 / 備考 |
| :--- | :--- | :--- |
| ts-template foundation の適応 | **PASS（概ね適合）** | `.config/{mise.toml,tsconfig*.json,vite*.ts,global.d.ts}`、各 workspace の `.config/`、`package.json`/`pnpm-workspace.yaml`/`tsconfig.json`、`.vite-hooks/pre-commit`、`scripts/check-*`、`sort-workspaces.mjs`、`skills-lock.json` が存在。per-workspace `mise test/test:check` も設定済み。テンプレートの汎用 release/create/init/CI スクリプトはこのプロジェクト向けに削除/置換されている。テンプレート由来 `LICENSE` はないが、ユーザー要件には明示されていない。 |
| Go の静的検証 | **PASS** | `.config/mise.toml:54-76` の `test:check` が `lint:go` を依存実行。`gofmt -l`、`go vet ./...`、`golangci-lint run` を実行し、`.golangci.yml` は `default: standard` + `bodyclose`/`errorlint`/`gocritic`/`gosec`/`misspell`/`nilerr`/`nilnil`/`revive`/`rowserrcheck`/`sqlclosecheck`/`unparam` を有効化。`test:go` は `go test -race -count=1 ./...`（race のため `CGO_ENABLED=1`、ビルドは `CGO_ENABLED=0`）。`audit` に `govulncheck`/`osv-scanner`/`pnpm audit` あり。 |
| GitHub Actions なし | **PASS** | `.github/` ディレクトリなし（`test -d .github` → absent）。`.agents/skills/security-audit/**/examples/github-actions.yml` はスキル配布物の参考例であり、リポジトリのアクティブ workflow ではない。`.config/mise.toml` から actionlint/zizmor も除去され、代わりに Go 検証が入っている。 |
| 全コマンドを mise tasks 経由 | **PASS（実質適合）** | README のセットアップ/検証/ビルド/イメージ/proto/e2e はすべて `mise run ...`。`.config/mise.toml` に `setup`/`build`/`build:web`/`build:go`/`build:image`/`test`/`test:check`/`test:go`/`test:ts`/`test:coverage`/`lint:go`/`check`/`audit`/`proto:generate`/`proto:check`/`dev`/`e2e:k3d` が定義。Dockerfile 内の `pnpm`/`go` 直接呼び出しは `build:image` が `docker build` するコンテナ内ビルド実装であり、開発者向けコマンドとしては mise task 経由。 |
| skills | **PASS** | `.agents/skills/{japanese,security-audit,test-audit,vitest}`、`skills-lock.json`、`scripts/check-skills.mjs`、`test:check` から check-skills 実行。`setup` は `skills experimental_install` を使用。 |
| ディレクトリ分離 | **PASS** | `cmd/`（エントリ）、`internal/`（Go 実装）、`apps/web/`（Web UI）、`packages/api/`（TS API）、`proto/`/`gen/`、`deploy/`、`tests/acceptance/`、`scripts/`、`docs/` に分離。 |
| AGENTS.md の命名/コメント規約 | **PASS（顕著な違反なし）** | TS/CSS は kebab-case、内部 TS は `_` 接頭辞、`.client.ts` 等の runtime suffix 遵守（例 `_passkey.client.ts`、`client.client.ts`）。Go のコメントは主に公開 API ドキュメント/理由/テスト構造で、既定ルールに反する大量コメントは見当たらない。 |

---

## 7. M2/M3 延期と M1 違反の切り分け（明示）

### M1 違反・M1 設定契約不備として計上したもの

- C1: 共有データ PVC の全ワークロード read-only マウント（Zero-Trust データ分離）。
- H1/H2: M2 延期機能（trigger/CRDT/Topic/PITR）を M1 スキーマが受理・保存し、UI が有効と表示する点（延期自体ではなく M1 設定契約の不備）。
- H3: Wasm Isolate の binding 不能（M1 の実行層＋データ接続要件）。
- H4: OCI 脱出ハッチの wrapper/secret/binding 等価性欠落（M1 実行層要件、architecture 明記）。
- H5: fast PVC が既定インストールで利用不能（M1 PVC 4 パターン）。
- H6: pod-wrapper メモリ監視と `resources.memory` の不一致（M1 暴走防止/資源制御）。
- H7: isolate-runner の NetworkPolicy 不在と invoke 認証欠落（M1 Zero-Trust メッシュ）。
- H8: 自動 ACME TLS の配備・動的反映・Host ルーティング未接続（M1 Gateway セキュリティ）。
- H9: M1 UI 基盤の指定スタック（ui-sdk/Spectrum 2/TanStack）未実装（技術スタック適合）。
- M1–M9 のうち M2/M3 延期を除く M1 関連の部分実装（uPlot/chi/Web UI アップロード claim/egress/GPU/SQLite extensions/project.env 等の受理無視/host monitoring）は、それぞれの重大度で計上。

### M2 延期であり M1 違反とはしないもの（ただし設定受理は H1/H2 で別計上）

- トリガー統一/イベント駆動（Cron/One-off/queue/DLQ/トピック Fan-out/watermill/Webhook/Pre-Post deploy hooks）
- 永続 CRDT（`reearth/ygo`）、WebSocket/SSE ゲートウェイ（`coder/websocket`）、接続前認可フック、CRDT インスペクタ、CRDT 更新トリガー
- 静的サイト/SPA ホスティング、期限付き共有リンク、暗号化バックアップ/リストア、SQLite PITR、脱ロックイン標準エクスポート、ハウスキーピング（VACUUM/GC）、異常通知、監査ログ、一時停止モード
- 環境分離 Namespace（`project.env` は受理のみ）、`mb dev`、`mb types`、`mb db pull`/`mb s3 sync`、DLQ ローカル再現、構成トポロジー図（`@dschz/solid-flow` + `elkjs`）、`mb upgrade`
- 構成トポロジー図の指定ライブラリが未導入なのは M2 延期として M1 違反には数えないが、コード/依存がないことは明記する。

### M3 延期であり M1 違反とはしないもの

- Durable Execution、Canary/Blue-Green 切替、HTTP エッジキャッシュ/タグパージ、TCP/UDP プロキシ
- エンドユーザー向け認証 BaaS、メール送信抽象化、オンザフライ画像変換、LLM/AI ゲートウェイ
- チーム RBAC（現行は単一ユーザー＋admin/operator/viewer ロールの基礎のみ）、軽量分散トレーシング（OpenTelemetry。ライブラリ未導入は tech_stack 適合上 Low/未実装）、テストコンソール/OpenAPI ビューア、アプリテンプレート、リソース予算保護、SQLite マイグレーション＆ブランチング（PITR 設定受理は H2、branching はコード/設定なし）

---

## 8. 結論・推奨優先順位

1. **最優先（Critical/High）**: C1 の共有データ PVC マウントを廃止・分離し、Pod/OCI は宣言 Binding のみでデータへ届くようにする。H7 の isolate-runner NetworkPolicy/invoke 認証も同時に塞ぐ。
2. **次優先（High）**: H1/H2 の M1 スキーマ gating を入れ、未実装 M2/M3 機能を「valid な設定」「PITR 有効」として受理しない。H3 Wasm bindings、H4 OCI wrapper 等価、H5 fast StorageClass、H6 wrapper メモリ設定連動を修正する。
3. **M1 適合の仕上げ（High/Medium）**: H8 ACME/TLS/ホストルーティングを導入導線まで完成させる。H9/M1/M2 の UI・Gateway 技術スタック（ui-sdk/Spectrum 2/TanStack/uPlot/chi）を導入または仕様改定する。M6 の Web UI/GitHub 記載を実装または撤回する。M4 egress、M5 GPU、M7 extensions、M8/M9 設定・ホスト監視を明確化する。
4. **延期項目（M2/M3）**: watermill/ygo/robfig-cron/coder-websocket/OTel/solid-flow+elkjs 等は、設定で受理する前に M1 で明示的に feature-gate し、M2/M3 で実装する。
5. 上記修正後は、本報告の各回帰テスト案（render 単体、configspec 負テスト、k3d E2E データ分離/NetworkPolicy/StorageClass、Wasm/OCI binding 統合テスト）を `mise run ...` タスク経由で追加し、`mise run test:check`/`test:go`/`test:ts` と `e2e:k3d` で検証する。
