# 09 テスト品質・カバレッジ・検証プロセス監査

対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
監査日: 2026-12-20
モード: リポジトリは読み取り専用（変更・削除・コミット・k3d/e2e/install/format-fix は未実行）。スクラッチは `/tmp/opencode/audit-tests-*` のみ。

## 0. 調査範囲と確認事実

- 全 `*_test.go`、`apps/web/tests`（26 ファイル）、`packages/api/tests`、`tests/acceptance`（9 ファイル）、`scripts/tests`（10 ファイル）、設定（`.config/mise.toml`、`.config/vite*.ts`、`apps/web/.config/vite.config.ts`、`packages/api/.config/vite.node.config.ts`、`.golangci.yml`、`Dockerfile`、`README.md`、`docs/tech_stack.md`）を確認。
- 既存ログ: `/tmp/opencode/final-test.log`（18:46、Go 全パッケージ ok、`internal/runtime/isolate` 20.381s、acceptance 6.375s、`packages/api` 11 tests、`apps/web` 26 files / 234 tests、`scripts/tests` 73 tests、skipped 0 と表示）、`/tmp/opencode/test-coverage.log`（16:37、API 4 tests / web 3 tests 時点の古いログ）。
- 対象テストのみ実行: `GOCACHE=/tmp/opencode/audit-tests-gocache GOTMPDIR=/tmp/opencode/audit-tests-gotmp go test -json -count=1 ./internal/runtime/isolate -run 'TestWorkerdIntegration|TestReadOnlyDataDirWorkerdUsesRuntimeDir|TestWasmEchoInvocation'`。結果は wasm は pass、workerd 2 テストは `workerd binary not available` で SKIP（`workerd_test.go:82`、`runtime_dir_test.go:116`）。現在の環境に `workerd` は無い。
- コード規模の目安: Go 本体 21,149 行 / 内部テスト 25,047 行 + acceptance 2,775 行。Web UI 本体 9,397 行 / テスト 6,280 行。API パッケージ 3,180 行（大半が生成コード）/ テスト 151 行。
- `.github` は存在せず CI ワークフローは無い。関連する再現可能ゲートはローカルの `mise` タスクのみ。

## 1. エグゼクティブサマリー

テスト数と単体テストの質は高い部類で、認証の否定系、ゲートウェイのヘッダー剥離/CORS、Kubernetes レンダー/調停、Pod の読み取り専用 DataDir からのアーティファクト staging、SQLite FTS5/vec、S3 署名改ざんなどは具体的な契約を検証している。一方で、**「green なテスト」と「実スタックで動く証拠」の間に大きなギャップ**がある。

最重要の問題は次の 7 点。

1. **workerd 統合テストが標準ゲートで常にスキップされ、e2e も workerd ワークロードを実行しない**（TQ-01）。
2. **`tests/acceptance` は実サーバーバイナリではなく `internal/control` を直接起動し、Kube と runner が偽物**。実 K8s API 検証、実コンテナ/workerd/OCI 実行、実クラスタのインストールを検証しない（TQ-02）。
3. **カバレッジは TS の手動タスクだけで、Go はカバレッジ 0 のゲート無し**。記録されたカバレッジログは 4/3 テスト時点の stale。API パッケージは生成コードと `index.ts` を除外して 1 ファイル 100% と報告される（TQ-03）。
4. **`mise run test` は proto ドリフト、Web UI ビルド、Docker イメージ、k3d 実インストールを検証しない**。`internal/webui` テストは未ビルドでも成功する。クリーンクローンでは `workerd` が mise 管理外、Go race 用の gcc も未宣言（TQ-04）。
5. **k3d 検証で見つかった欠陥（chmod、自己 prune、traefik、URL/8080 衝突、readOnly マウント、artifact コピー、status unavailable、runtime dir）の回帰テストは unit/偽 Kube 止まり**で、実クラスタ再発を捕まえるのは healthz と root HTML のスモークのみ（TQ-05、第 4 節）。
6. **TS Connect クライアント/Web UI と Go サーバーの実プロトコル境界が未検証**。Web UI は手書き fake clients、client テストは fetch mock。実サーバーに対する TS クライアントやブラウザーの契約テストが無い（TQ-06）。
7. **インストーラーの認証情報再利用が失敗時に fail-closed ではなく、任意の `kubectl` エラー/不正 JSON で新規認証情報を生成**する。失敗注入テストも無い（TQ-07）。

### 深刻度別一覧

| ID | 深刻度 | 概要 | 主な根拠 |
| --- | --- | --- | --- |
| TQ-01 | 高 | workerd テストが標準ゲートで SKIP、e2e も未実行 | `internal/runtime/isolate/workerd_test.go:20-28`、`:81-82`、`runtime_dir_test.go:114-116` |
| TQ-02 | 高 | acceptance が in-process control + 偽 Kube/偽 runner | `tests/acceptance/helpers_test.go:25-31,171-205` |
| TQ-03 | 高 | Go カバレッジ無し、TS も手動のみ、stale ログ、API の 100% 表示が実質 1 ファイル | `.config/mise.toml:39-52`、`packages/api/.config/vite.node.config.ts:9-13`、`/tmp/opencode/test-coverage.log` |
| TQ-04 | 高 | 検証ゲートに proto/build/image/e2e/coverage が無い。未ビルド UI でも pass | `.config/mise.toml:54-68`、`internal/webui/webui_test.go:83-105` |
| TQ-05 | 高 | k3d 欠陥の実環境回帰守備がスモークのみ | `scripts/e2e-k3d.mjs:232-243`、レンダー/調停テストは fake Kube |
| TQ-06 | 高 | Go/TS 間の Connect JSON と UI の実サーバー契約が未検証 | `apps/web/tests/_fake-clients.ts:80-...`、`apps/web/tests/client.test.ts:10-59` |
| TQ-07 | 高 | インストーラーが `kubectl` 失敗時に黙って認証情報を再生成 | `internal/install/install.go:264-292`、`:155-169` |
| TQ-08 | 中 | 実装結合・自明・自己参照テスト（生成 descriptor 一覧、定数、HMAC 再計算、同一 parser で round-trip 比較） | `packages/api/tests/clients.test.ts:19-...`、`internal/app/isolate_test.go:146-151` ほか |
| TQ-09 | 中 | 3 データサービスで行列 authorizer を重複実装、gateway は常時 true の fake authorizer | `kv_test.go:51-73`、`s3_test.go:66-88`、`sqlitedb_test.go:58-78`、`gateway/invoke_test.go:72-76` |
| TQ-10 | 中 | テスト専用 production seam と内部フィールド直接改変 | `internal/cli/cli.go:28-33,161-167`、`control/observe_test.go:180-181` |
| TQ-11 | 中 | 実時間 sleep/poll、固定ポート、ホスト環境依存、暗黙 SKIP、テストの errcheck 除外 | `tests/acceptance/data_plane_test.go:261-273,402-419`、`scripts/e2e-k3d.mjs:9`、`.golangci.yml:31-38` |
| TQ-12 | 中 | Dockerfile/マイグレーション/healthcheck の実検証無し | `Dockerfile:18-37`、`internal/store/store_test.go:65-94` |
| TQ-13 | 中 | ACME 発行、GPU、OCI 実行、k3s 実機、idempotence、非 HTTP トリガー、ui-sdk 等の仕様適合が未検証 | 第 4 節のマトリクス |
| TQ-14 | 中 | k3d 実インストールの再実行/再利用、apply 失敗時の後始末、Kube API 失敗注入が無い | `internal/install/install_test.go`、`internal/runtime/k8s/reconcile_test.go:435-462` |
| TQ-15 | 低 | gitleaks:allow のインライン bypass、skills 検証が実質 no-op、setup が失敗を握り潰す | 第 6 節 |

## 2. 重大な指摘（詳細）

### TQ-01 [高] workerd 統合テストが標準ゲートでスキップされ、e2e も JS isolate を動かさない

- 根拠:
  - `internal/runtime/isolate/workerd_test.go:20-28` は `MOTHERBASE_WORKERD_BIN` も PATH 上の `workerd` も無いと `t.Skip`。
  - `internal/runtime/isolate/runtime_dir_test.go:114-116`（read-only DataDir + workerd の runtime dir 回帰）も同じ `resolveWorkerd` でスキップされる。
  - 実行確認: 現在 `workerd` 不在で `TestWorkerdIntegration` と `TestReadOnlyDataDirWorkerdUsesRuntimeDir` が `--- SKIP`。`/tmp/opencode/final-test.log:180` は `ok internal/runtime/isolate 20.381s` としか出さず、パッケージ単位の green はスキップを隠す。`go test` は既定で `-v` でない限り skip を集計表示しない。
  - `README.md:49` は「workerd が PATH にあれば実行、Docker イメージには同梱されるので k3d 上では常に利用可能」と説明するが、`scripts/e2e-k3d.mjs:232-243` は healthz と root HTML のみを確認し、isolate ワークロードをデプロイ/起動しない。`mise run e2e:k3d` は Go テストをコンテナ内で実行しない。`.config/mise.toml` のツールに workerd は無い。
  - `Dockerfile:18-19,30-31` が workerd を同梱しているかどうかもテストされない。workerd バイナリの欠落・起動失敗・JS isolate 実行は `mise run test` では検出できない。
- 影響: workerd ランタイム、read-only マウント下の workerd runtime dir、workerd のタイムアウト再起動、secrets/env/binding 注入が実質未検証のまま green になる。
- 修正:
  1. `MOTHERBASE_REQUIRE_WORKERD=1` のような fail-closed モードを追加し、バイナリがなければ SKIP ではなく失敗させる。検証ゲートではこれを使う（または Docker ステージ内で `go test` を実行）。
  2. mise で workerd を管理できない場合は、検証タスクで Docker イメージ内から `go test -race ./...` を走らせるか、`@cloudflare/workerd-linux-64` を固定版で取得する。
  3. e2e-k3d に js-isolate ワークロードを追加し、実際に workerd 経由で HTTP リクエストを処理させる。

### TQ-02 [高] `tests/acceptance` は実スタックの受け入れテストではなく、in-process control + 偽 Kube/偽 runner の結合テスト

- 根拠:
  - `tests/acceptance/helpers_test.go:25-31` は `k8s.io/client-go/kubernetes/fake` と `internal/control` を直接 import。
  - `:171-205` は `fake.NewSimpleClientset()` と `httptest.NewServer(upstreamRecorder)` を作り、`control.New(control.Options{...})` をその場で起動する。実バイナリ `motherbase control`（`cmd/motherbase` / `internal/app` の環境変数・フラグ配線・シグナル・ロール起動）は通らない。
  - `:42-80` は `cmd/mb` だけを `go build` して CLI ブラックボックスにしているが、サーバーは in-process。`tests/acceptance/helpers_test.go:198-200` の `Configure` で `control.Options` を直接いじれる。
  - 偽 Kube は API サーバーのスキーマ検証・RBAC・不変フィールド・controller を実行しない。そのため `auth_cli_test.go` は go-pod の status を `pending` と期待し、Deployment の status をテストが手動で書き換えない限り `deployed` にならない（`internal/control/observe_test.go:145-175` も manual mutation）。実 Deployment/Pod/Service/PVC の調停は一切通らない。
  - 偽 runner は `runner:GET:/path` を返すだけで、isolate/pod の実際の通信・artifact 配信・workerd・OCI コンテナ実行を検証しない。
  - 受け入れテストは `control.WorkloadBootstrapToken` や `configspec.Parse/EncodeYAML` をテスト側の期待値計算にも使っている（後述 TQ-08）。
- 影響: `internal/control` の HTTP/Connect 契約はかなり検証されるが、「k3s/k3d 上で MotherBase が動く」証拠にはならない。実際の k3d 検証で問題になった欠陥の多くは fake client では再現しない。
- 修正:
  - 2 層に分離する。①プロトコル/CLI/認証境界は、ビルド済み `motherbase control` バイナリを一時 DataDir・実 HTTP・実 SQLite で起動する黒箱テストにする（KubeClient 無しでも動く noop reconcile 経路がある）。②Kubernetes 調停は envtest（実 apiserver/etcd）または kind/k3d で、実際の Deployment/Pod 状態を観測する。
  - fake runner で満足しているテストは「control API の結合テスト」と明示的に命名・配置し、真の acceptance/e2e と分ける。

### TQ-03 [高] カバレッジの実効性: Go は皆無、TS は手動のみ、API の 100% は生成コード除外後の 1 ファイル

- 根拠:
  - `.config/mise.toml:30-52` の `test` は `test:check` + `test:go` + `test:ts` で、`test:coverage` は別タスク。`test:go` は `go test -race -count=1 ./...` で `-cover` もしきい値も無い。`test:ts` はカバレッジなし。
  - `.config/vite.pkg.configs.ts:12-17,146-151` に 85% しきい値があるが、`test:coverage` を手動実行したときだけ適用。CI は無い。
  - `packages/api/.config/vite.node.config.ts:9-13` は `src/index.ts` と `src/gen/**` を除外し `src/**/*.ts` を含める。残るのは `_clients.ts` のみ。`/tmp/opencode/test-coverage.log` は API で `1 file fully covered`、Statements 1/1 と報告しており、生成 API 全体ではなく 1 ファイルの 100% を表示している。
  - `apps/web/.config/vite.config.ts:10-17` は `src/index.tsx` を除外し `src/**/*.ts, tsx` を含めるが、記録ログは web 3 tests 時点（`2 files fully covered`, 9 statements）の古い内容。現在は 234 tests あり、ログは現状を表さない。
  - `apps/web/.config/vite.config.ts:17` は `happy-dom`。`.config/vite.pkg.configs.ts:154-170` の `browserTestConfig`（Playwright chromium/firefox/webkit）はどこからも使われていない。`playwright` / `@vitest/browser-playwright` は依存にあるが実テストなし。
  - `packages/api` の 11 テストは生成 descriptor のメソッド名一覧のコピーと fake Transport の最小確認（TQ-08）。生成コードを除外した coverage が 100% でも、TS↔Go の実プロトコル互換や認可・エラー処理は保証しない。
- 影響: Go 本体 21k 行（認証、ゲートウェイ、制御プレーン、K8s 調停、ランタイム、データ層）にカバレッジの床が無い。テストが増えた/減った、未実行パスがあることを機械的に検出できない。README `:44` の「TypeScript ワークスペースのカバレッジ」は正直だが、検証ゲートには組み込まれていない。
- 修正:
  - `test:go` を `go test -race -count=1 -coverprofile=... ./...` にし、手書きパッケージの合計またはパッケージ別しきい値をスクリプトで検査。生成コードは除外する。`test:coverage` を検証ゲートに含める。
  - API の coverage は「generated を除外した残り 1 ファイル」ではなく、手書きクライアント層と実サーバー契約テストのカバレッジとして定義し直す。TS 側に実サーバー接続テストを追加（TQ-06）。
  - カバレッジログの取得日時・テスト数を成果物に記録し、stale なログを根拠にしない。`browserTestConfig` は実際に使うか削除する。

### TQ-04 [高] 再現可能な検証ゲートが存在せず、`mise run test` は重要な破損を見逃す

- 根拠:
  - `.github` 無し。再現手順は `mise run setup` → `mise run test` → `mise run check` のみ（`README.md:34-47`）。
  - `.config/mise.toml:54-68` の `test:check` に **`proto:check` が無い**（`:130-132` に定義だけ存在）。`buf` の format/lint と生成コード差分（`gen/go`、`packages/api/src/gen`）がドリフトしても `test` は green。
  - `test` に `build` / `build:image` が無い。`internal/webui/webui_test.go:83-105` は `dist/index.html` が無ければ 503 を期待値として成功するため、Web UI が壊れてビルドできない状態でも Go テストは pass。e2e だけが build に依存する。
  - `test:check` に `audit`（govulncheck/osv-scanner）も無い。`shellcheck` は `.config/mise.toml:13` で固定ツールなのにどこからも実行されない。
  - `.config/mise.toml:27` の setup は `pnpm exec skills experimental_install || echo ...` と失敗を握り潰す。さらに `scripts/check-skills.mjs:49-63` は `skills/` だけを走査し `.agents/skills` を見ないため、`/tmp/opencode/final-test.log` では `検証対象のスキルはありません。` と表示される（`.agents/skills` には監査スキル等が存在）。
  - クリーンクローン環境: `mise` ツールに workerd は無く、`test:go` は `CGO_ENABLED=1`（`:39-42`）だが gcc/ビルドツールは mise でも README 前提でも宣言されていない。Docker デーモン/k3d は e2e のみ必要。`inotify` への参照はコード/タスクからは見つからなかったが、workerd と gcc の未宣言は再現性の穴。
  - `README.md:39-40` の「mise run test」は全テストのように読めるが、workerd/node 依存テストは SKIP 可能、Docker/k3d/e2e/proto/coverage は対象外。`README.md:47` の e2e 説明は health/web のみと正直だが、「全テスト」との差は明記されていない。
- 再現可能ゲートの現状: ローカルの `mise run test` が唯一のゲート。ただし上記のとおり fail-open（SKIP/未ビルド/未生成差分を許容）。
- 修正:
  - `mise run verify`（または `test` 自体）を fail-closed の単一ゲートにし、`proto:check`、`test:scripts`、`gitleaks`、ライセンス、Go/TS テスト＋coverage、`build:web`、`build:go`（必要なら image スモーク）を順に実行。workerd が無い環境では明示的に失敗するか、Docker 内で Go テストを実行する。
  - 前提として gcc（race 用）を README と mise タスクで明示。CI は指示上作らないとしても、`verify` の実行ログに各チェックの実行日時・テスト数・coverage を残す。

### TQ-05 [高] k3d 検証欠陥の回帰テストは存在するが、実クラスタで再発を捕まえる層が無い

第 4 節の表に詳細。要点:

- `chmod`（DataDir 権限）: `internal/control/datadir_test.go:45-92` で chmod EPERM/EACCES/EROFS 時の writable probe を注入関数で検証、`internal/app/control_test.go` の `TestEnsureDataDir` もある。ただし実 PVC/fsGroup/uid 1000 のマウント権限での統合テストではない。
- 自己 prune: `internal/runtime/k8s/reconcile_test.go:509-635` と `internal/control/observe_test.go:17-78` が fake client で base install リソース保持を検証。実 K8s ラベル/RBAC/API 挙動は未検証。
- traefik: `internal/install/install_test.go:531-536,731-...` が `--disable=traefik@server:0` / `--disable=traefik` の引数を fake runner で検証。`e2e:k3d` は実 `mb init` を走らせるが、traefik が不在であることやポート衝突の原因を明示的に検査しない。
- URL/8080 衝突: `TestRenderManifestsControlPublicURLByRuntime`（`install_test.go:466-494`）は文字列のみ。実環境では 8080 が LISTEN 中（`ss -ltn` で `0.0.0.0:8080` / `[::]:8080` を確認）で、`README.md:55` の `--host-port 8080` クイックスタートはそのまま衝突する。`scripts/e2e-k3d.mjs:9` は既定 18080 で回避しているが、ポート空き確認・衝突エラーのテストは無く、`scripts/tests/e2e-k3d.test.mjs:6-27` は `parseHostPort` と PID 名だけをテスト。e2e の既定ポートも固定で並列実行時に衝突し得る。
- readOnly マウント/artifact コピー/status unavailable/runtime dir: 下表のとおり unit/偽 Kube ではあるが、実コンテナ内のマウント権限・一時 Dir・workerd 起動・Pod staging を一括で通すテストは無い。`TestReadOnlyDataDirWorkerdUsesRuntimeDir` はスキップされる（TQ-01）。

### TQ-06 [高] TS Connect クライアント/Web UI と実 Go サーバーのプロトコル境界が未検証

- 根拠:
  - Web UI の 234 テストは `apps/web/tests/_fake-clients.ts:80-...` の成功レスポンスを返す手書き `MotherbaseClients` を注入する（例: `app.test.tsx:13-14`）。`_fake-clients.ts` は proto schema で型だけ合わせた fake で、サーバーの JSON フィールド名・Connect エラー形式・認証クッキー・認可を再現しない。
  - `apps/web/tests/client.test.ts:10-59` は `fetch` を stub し、URL パスと `credentials: "same-origin"` だけを検証。生成コードのサービスパス/JSON が Go 側の Connect ハンドラーと一致するか、リクエストボディ形式・エラーコード・ストリーミング（WatchLogs）が一致するかは実サーバー無しでは確認できない。
  - Go 側の acceptance は Go の Connect クライアントのみで、TS クライアントやブラウザーを使わない。e2e は root HTML に "MotherBase" が含まれるかだけ。
  - OIDC コールバックは `internal/control/http.go:48` でルート登録され、単体の auth テストは `svc.HandleOIDCCallback` を直接呼ぶ（`internal/auth/oidc_test.go`）。control の実 HTTP/ゲートウェイ経由で OIDC コールバック・perimeter ヘッダー・Passkey API を通すテストが無い。acceptance は builtin password のみ（`tests/acceptance/auth_cli_test.go:122-142`、`helpers_test.go:310-...`）。
- 影響: proto の field 名変更、JSON マッピング、Connect のパス/エラーコード、UI の認証フロー・クッキー扱い・ストリーム処理の不整合が単体テストをすり抜ける。`docs/tech_stack.md:35` の `ui-sdk` 採用も実際には `apps/web/package.json` に依存が無く、テストは手書き実装をそのまま通している（仕様/スタック適合の検証無し）。
- 修正:
  - `packages/api/tests` に実 `motherbase control` バイナリ（一時 DataDir、`:0` ポート）を相手にする統合テストを追加し、`createMotherbaseClients` + `createConnectTransport`（または connect-web）で `SetupAdmin`→`CreateAPIToken`→`PushConfig`→`ListWorkloads`、`WatchLogs` ストリーム、エラーコードを検証する。
  - Playwright（既に依存にある）または Vitest browser mode で、実サーバーに対する Web UI のセットアップ/ログイン/主要画面 1 本のスモークを追加。少なくとも `browserTestConfig` を削除するか実際に使う。
  - control の実 HTTP mux を使う OIDC/perimeter/passkey 統合テスト（偽 IdP/偽 Access JWKS は既存のテストヘルパーを流用し、サーバー経由でコールバックを叩く）を追加。

### TQ-07 [高] インストーラーの認証情報再利用が失敗を握り潰し、テストに失敗注入が無い

- 根拠:
  - `internal/install/install.go:264-292` の `resolveCredentials`: `kubectl get secret` が **どのようなエラー**でも `outputErr == nil` でなければ新規生成認証情報をそのまま使い、JSON 不正・base64 不正・キー欠落でも `reuseSecretValue` が新規値に fallback する。既存クラスタで一時的な API 障害や RBAC エラーが起きると、既存の `master-key`（暗号化シークレット復号鍵）を捨てて新規の値を `apply` し直し、既存データ/トークンを壊す危険がある。
  - `internal/install/install.go:155-169` の `runK3d` は `k3d cluster get` の任意のエラーを「クラスタ不在」とみなして `cluster create` に進む。認証エラーや Docker 障害でも新規クラスタ作成を試みる。
  - `internal/install/install_test.go:496-574,576-655,657-684` は fresh / existing（正常 JSON）/ skip image import / missing binary の成功系だけで、`outputHook` にエラーを返す失敗注入、不正 JSON/base64、部分キー欠落、apply/rollout 失敗時の tmp kubeconfig 削除は未検証。
- 修正:
  - `kubectl get secret` は「NotFound のみ新規生成」、それ以外のエラーは失敗として返す。JSON decode/base64 decode 失敗や必須キー欠落も fail-closed にする（未知の旧形式は明示エラー）。
  - fakeRunner の error injection テストを追加: transient error、invalid JSON、invalid base64、partial keys、apply failure、rollout failure、context cancel。実 k3d で `mb init` を 2 回実行し認証情報・DB が保持されることを検証（TQ-14）。

## 3. カバレッジとゲートの詳細（不足面の整理）

### 3.1 設定の実態

| 対象 | 設定 | 実効性 |
| --- | --- | --- |
| Go 本体 | `.config/mise.toml:39-42` | `-race` のみ。`-cover` もしきい値も無し。全パッケージ green は未実行コードを一切示さない。 |
| Go テスト除外/弱体化 | `.golangci.yml:31-38` | `_test.go` で bodyclose/errcheck/gosec/unparam を除外。テスト内の 246 箇所の `_ =`/ignore パターン（例: `tests/acceptance/helpers_test.go:96-104` の `body, _ := io.ReadAll`、`_ = w.Write`）を静的に検出しない。 |
| TS Web | `apps/web/.config/vite.config.ts:10-17` | coverage include は `src/**/*.ts,tsx`、`src/index.tsx` 除外。しきい値 85%（`.config/vite.pkg.configs.ts:12-17`）だが `test:coverage` 手動時のみ。テストは happy-dom で、実ブラウザー無し。 |
| TS API | `packages/api/.config/vite.node.config.ts:9-13` | `src/index.ts` と `src/gen/**` 除外。事実上 `_clients.ts` 1 ファイルのみ。stale ログは 100% 1/1 statements。 |
| カバレッジログ | `/tmp/opencode/test-coverage.log` | 16:37 時点（API 4 tests / web 3 tests）。現在の 11 / 234 と不一致の stale 証拠。 |
| e2e | `.config/mise.toml:138-141`、`scripts/e2e-k3d.mjs` | `test` に含まれず、healthz と root HTML のみ。実ワークロード/認証/DB/rollout 無し。 |
| proto | `.config/mise.toml:130-132` | `proto:check` は存在するが `test:check`/`test` に未接続。 |

### 3.2 重要な未検証パス（クリティカルパス・マトリクス）

| パス | 現状の証拠 | 不足/リスク | 追加すべき検証 |
| --- | --- | --- | --- |
| 前段認証 JWT（Cloudflare Access） | `internal/auth/perimeter_test.go:60-230` が偽 JWKS、期限/aud/iss/署名改ざん/欠落を検証 | 実 IdP 無しは妥当だが、control HTTP/ゲートウェイ経由の実リクエスト無し。JWKS ローテーション/取得失敗の挙動も未確認 | 実 control バイナリ + 偽 JWKS HTTP サーバーでヘッダー認証を黒箱テスト。`kid` 切替/キャッシュ期限のテスト追加 |
| Tailscale perimeter | `perimeter_test.go:190-280` が CIDR/信頼プロキシ/XFF を検証 | 実 Tailscale ヘッダー/ローカルプロキシ無し。負例は充実 | 実 HTTP サーバー経由で trusted/untrusted を確認（既存の表を流用） |
| OIDC | `internal/auth/oidc_test.go` が偽 OP、PKCE/nonce/state/replay/email_verified/allowlist を検証 | `svc.HandleOIDCCallback` 直接呼び出しで mux を通らない。実 control の `/auth/oidc/callback` ルート、リダイレクト検証、同時コールバックのテスト無し。実 OP 無し | `httptest` 上の control mux で full flow、state 競合/並行コールバック、secret resolver エラー |
| Passkey | `internal/auth/passkey_test.go` が偽 authenticator の CBOR/署名検証・登録/ログイン/拒否を検証 | 実ブラウザー WebAuthn 無し（オフラインではやむなし）。control 実 HTTP 経由のルート無し。UI は `navigator.credentials` を stub した unit のみ | browser mode で CDP virtual authenticator を使うか、少なくとも control 実サーバー + 偽 authenticator の HTTP 統合 |
| ACME | `internal/gateway/tls_test.go:343-440` は設定検証・キャンセル・certmagic 構造体の検査のみ | 実際の証明書発行/HTTP-01/TLS-ALPN チャレンジ、更新、失敗リトライが未検証 | Pebble 等のテスト ACME サーバー（または `certmagic` のテスト issuer）で HTTP-01/TLS-ALPN を 1 本通す |
| GPU | `internal/runtime/k8s/render_test.go:116-...`（gpu: true で limit）と `TestRenderOCIPod:439` の manifest 検証のみ | 実 GPU リソース名/デバイスパススルー/スケジュール可能かは未検証。manifest がそのまま通るとは限らない | 実 apiserver（envtest/kind）で ResourceQuota/limit 受理確認、GPU 無しクラスタでの明示的エラー/ステータス条件 |
| OCI workload 実実行 | `internal/runtime/k8s/render_test.go:373-449` の Deployment/NetworkPolicy レンダーのみ。`internal/runtime/pod/run_test.go:242-...` は `oci-pod` を pod-wrapper で拒否 | OCI コンテナが実際に起動・HTTP 応答すること、ボリューム/セキュリティコンテキストの実動作が未検証 | e2e-k3d に busybox 等の OCI workload を追加し到達性/ログ/ロールバックを確認 |
| k3s install | `internal/install/install_test.go:707-840` が fakeRunner で引数検証 | 実 k3s へのインストール、`--install-k3s`、kubeconfig 環境変数、RBAC/rollout が未検証 | 実 k3s（または k3d の k3s モードに相当する検証）を任意の重い e2e として追加。少なくとも envtest で manifest apply/rollout |
| init idempotence/実クラスタ再利用 | `install_test.go:576-655` が既存 Secret JSON の正常再利用のみ | 実 k3d で 2 回 `init` して master key/token/DB が保持されること、既存クラスタの image import/再 apply が未検証。失敗時の挙動は TQ-07 | e2e-k3d で同じクラスタに 2 回 init、認証情報と既存データの保持、apply の冪等性を検証 |
| e2e 実ワークロード | `scripts/e2e-k3d.mjs:232-243` は healthz/web のみ。詳細検証は `/tmp/opencode/verify*` の一回限りスクリプトに存在しリポジトリ外 | リポジトリのテストが実ワークロード、gateway、認証、rollback、ログ、PVC を検証しない | e2e-k3d をシナリオ化（js-isolate/go-pod/oci-pod、push→deployed→gateway invoke→rollback→logs/watch） |
| Connect JSON/UI と実サーバー | Go acceptance は Go client、TS は fake/mock（TQ-06） | クロスランゲージ契約とブラウザー動作が未検証 | TS integration + Playwright smoke |
| 否定セキュリティ | 単体は強い: perimeter の期限/署名/iss/aud、OIDC の replay/nonce/未検証 email/allowlist、passkey disabled/authz、gateway の認証情報剥離/CORS/rate limit、S3 署名改ざん、SQLite read-only | 実バイナリ/実ゲートウェイ経由の否定テストが乏しい。Workerd/v8 isolate 境界、実 K8s NetworkPolicy は未検証 | 黒箱 control での 401/403 行列、e2e で gateway 外部公開/内部可視性/認可を確認 |
| CLI 出力/解析 | `tests/acceptance/auth_cli_test.go` が実 CLI で schema/push/pull/diff/status/artifacts/rollback。`internal/cli/cli_test.go` は fakeBackend で secret/token/status --json 等 | `mb secret set/list/remove`、`mb token create/list/revoke`、`status --json`、エラー終了コード、stdout/stderr 分離が実サーバーで未検証。`TestRunStatusTableAndJSON` は fake fixture の self-consistency | 実 control に対する CLI 全コマンドのゴールデン/終了コードテスト。`runCLI` の環境変数継承も隔離 |
| Dockerfile/migration/healthcheck | `Dockerfile:18-37` に HEALTHCHECK 無し。`internal/store/store_test.go:65-94` は同一最新スキーマで 2 回 Open するだけ。e2e は新規 DB で healthz | 非 root uid/gid、0700/read-only マウント、`workerd` 同梱、イメージからのマイグレーション（旧スキーマ→新）、既存 DB 再起動、health エンドポイントが未検証 | イメージビルド＋`docker run` スモーク（`workerd --version`、uid 1000、healthz、web、read-only volume）、旧スキーマ fixture のマイグレーションテスト |
| apply/reconcile 状態条件 | `internal/runtime/k8s/reconcile_test.go` は fake client で idempotence/rollout/unavailable/条件/ prune を網羅。`TestWorkloadStatusRefreshOnRead` も fake | fake client は API 検証を行わず、`TestReconcileErrors:435-462` は nil client/spec/token のみ。API エラー（Get/Create/Patch/Delete）や部分失敗・キャンセルの注入無し。実 controller は無し | fake client に PrependReactor で API 失敗注入、部分適用後の再調停、context cancel、envtest/実 apiserver での schema/不変フィールド検証（TQ-14） |
| 失敗注入/キャンセル/race | `go test -race`、wasm timeout/OOM、isolate close drain、pod SIGTERM/SIGKILL、gateway timeout/panic は良好 | install/k8s API/HTTP client/DB 障害の注入が弱い。accepted ハーネスの goroutine/タイムアウトは限定的 | 上記の API/install 失敗注入、ctx cancel を各層に追加；`goleak` 等で acceptance/isolate の goroutine 残留検査 |

### 3.3 トリガー・仕様機能のカバレッジ（acceptance は実装の一部をなぞるだけ）

- `internal/configspec` は `cron` / `once` / `queue` / `topic` / `crdt` トリガーをバリデーション・スキーマで扱うが、`internal/` の検索範囲ではそれらの実行スケジューラ/イベント実行層の実装・結合テストは見当たらず、acceptance/e2e も HTTP トリガーのみを検証している（`configspec/validate.go:411-471`、テストは parse/validate/schema 中心）。
- `docs/features.md` が掲げる CRDT/イベントキュー/DLQ/メール抽象化/トポロジー図/OpenAPI ビューア/画像最適化/カスタムドメイン ACME 等の広範な機能に対する「機能→テスト所有者」のトレーサビリティが無い。テストが green でも「実装済み仕様」の証明にはならない。
- `docs/tech_stack.md:35` の `ui-sdk` は `apps/web/package.json` の依存に存在せず、テストもスタック適合を検査しない。`wazero` / `go-webauthn` / `certmagic` 等は依存にあるが、`ui-sdk`/TanStack 群/Spectrum 2 等は未導入のまま UI テストが通る。仕様書と実装の乖離を検出するチェック（依存存在チェック or ドキュメント更新）が必要。

## 4. k3d 検証で判明した欠陥ごとの回帰テスト評価

| 欠陥 | 既存の回帰テスト | 層 | 再発を捕まえられるか / ギャップ | 追加案 |
| --- | --- | --- | --- | --- |
| chmod（DataDir 権限） | `internal/control/datadir_test.go:14-162`（chmod EPERM 等で probe）、`internal/app/control_test.go` `TestEnsureDataDir`、`internal/app/control_test.go:24-94`（再起動時 0600 に修正・再利用） | unit（注入 chmod/probe） | ロジックは強いが実 PVC/fsGroup/uid 1000 の権限での動作は未検証。`probeDataDirWritable` は実ファイル作成を確認 | 実コンテナ `/var/lib/motherbase` を 0755 root:1000 / 0555 で起動するスモーク、e2e の PVC 再起動 |
| 自己 prune（install リソース削除） | `internal/runtime/k8s/reconcile_test.go:509-635`、`internal/control/observe_test.go:17-78` | control + fake Kube | fake client のラベル/名前前提。実 apiserver のラベル/オーナー/削除動作や control reconcile が実クラスタで走る e2e は無い | envtest/実 k3d で config push 前後で control Deployment/Service/Secret/PVC が残ることを確認 |
| traefik 無効化 | `internal/install/install_test.go:531-536,731-...`（引数に `--disable=traefik`）、`scripts/e2e-k3d.mjs` は実 init | fake runner / e2e スモーク | 引数レベルは強い。実 k3d で traefik リソース不在・ポート 80 競合が無いことは検査していない | e2e で `kubectl get deploy -A` に traefik が無いこと、ホストポート到達性を検証 |
| URL / ポート 8080 衝突 | `internal/install/install_test.go:466-494`（URL 文字列）、`scripts/tests/e2e-k3d.test.mjs:6-27`（parse のみ） | unit | 実環境 8080 は使用中で README `:55` のコマンドは衝突する。e2e は 18080 固定で回避。衝突エラー/空きポート選択/README 統一のテスト無し | e2e で空きポートを自動選択し環境変数で渡す、ポート占有時の明確なエラーを実テスト。README の既定値を更新して同じ手順を e2e が使う |
| readOnly マウント | `internal/install/install_test.go:380-...`（isolate readOnly + emptyDir）、`internal/runtime/pod/run_test.go:603-706`（0555 DataDir から staged copy）、`internal/runtime/isolate/runtime_dir_test.go:57-112`（wasm は実 chmod で検証） | unit / 一部実 wasm | pod/isolate wasm は良いが、workerd 版 `runtime_dir_test.go:114` は SKIP。実 K8s の readOnly PVC マウント/fsGroup は未検証 | workerd を必須化して read-only テストを常時実行。e2e で js-isolate + go-pod を readOnly マウントのまま実行 |
| artifact コピー | `internal/runtime/pod/run_test.go:603-734`（staging dir 0700/artifact 0700、元 0444 不変、digest mismatch で cleanup） | unit（実ファイル） | 良質だが実コンテナ/PVC 経由のコピーではない。e2e は artifact を実行しない | 実イメージ内で go-pod/js-isolate を起動し artifact digest/実行/ログを検証 |
| status unavailable | `internal/runtime/k8s/reconcile_test.go:921-985`、`internal/control/observe_test.go:79-199`（rollout 観測、fake Kube を手動更新） | fake Kube | ロジックは強いが、実 Deployment/Pod の UnavailableReplicas 生成や `/status` への反映は未検証。acceptance は go-pod が常に pending | envtest/kind で実 Deployment の ready/unavailable を発生させ API の WorkloadStatus を確認 |
| runtime dir | `internal/runtime/isolate/runtime_dir_test.go:27-112`（default `.runtime` 0700、外部署 RuntimeDir）、`install_test.go` の env/volume 検証 | unit（workerd 部分は SKIP） | wasm は検証、workerd はローカルゲートで一切実行されない。実コンテナの `/var/lib/motherbase-runtime` emptyDir 書込も未検証 | workerd 必須ゲート、e2e で実 workerd 起動・停止・再起動 |
| その他（ui-sdk 不在） | テスト無し | - | `docs/tech_stack.md:35` と `apps/web/package.json` の不整合を検出するテスト/チェックが無い | 依存/スタック適合チェックまたは設計ドキュメント更新 |

## 5. テストの意味性・実装結合・テスト専用 seam（中/低）

### TQ-08 [中] 実装結合・自明・自己参照テスト

- `packages/api/tests/clients.test.ts:19-108` の `service descriptors` テストは、生成コードから得られる service 名とメソッド名一覧をテスト側にコピーして比較する「在庫コピー」。生成コードを import している以上、生成物の変更をほぼそのまま二重化するだけで独立契約（実サーバーの Connect パス/JSON/エラー）を守らない。`:121-149` の `createMotherbaseClients` も `Object.keys` と `typeof === "function"` を並べるだけで、実際に呼ぶのは `auth.whoAmI` の 1 メソッド。テスト-audit の junk pattern（copied inventories, implementation/call-shape assertions）に該当。
  - 修正: descriptor 一覧テストは削除（生成物の単一性は `proto:check` に任せる）。代わりに実サーバーに対する transport 統合テスト（TQ-06）で各サービスの代表 RPC を呼ぶ。
- `internal/app/isolate_test.go:146-151` は定数 `isolateShutdownTimeout == 15*time.Second` を直接比較するだけ。実装定数のコピーで、振る舞い（Close の drain 期限）を検証しない。修正: 振る舞いテストに置換するか削除。
- `internal/control/unit_test.go:17-36` は `WorkloadBootstrapToken` の HMAC-SHA256 とドメイン文字列 `motherbase-workload:` をテスト内で再計算して比較。実装アルゴリズムを固定する結合テストで、独立仕様（例: 固定の既知ベクター、または「同一 secret+workload で決定的、別 workload/secret で別値」の契約）になっていない。acceptance 側も `control.WorkloadBootstrapToken` を期待値計算に使っている（`tests/acceptance/auth_cli_test.go:256-...`、`secrets_runtime_test.go`）。修正: 既知の固定ベクターを 1 つ持ち、それ以外は契約テストに。
- `tests/acceptance/auth_cli_test.go:302-328` は push 元 YAML と pull 結果を `configspec.Parse` → `configspec.EncodeYAML` した結果同士で比較しており、同じ parser/encoder の対称バグがあれば通る（subject-generated expected value）。修正: 期待する正規化 YAML の独立ゴールデン（または別 YAML パーサーでのフィールド検証）と比較。
- `apps/web/tests/routing.test.ts:14-23` は `ROUTES` をループして `routeToHash`/`routeMeta` が同じ `ROUTES` 由来の値を返すことを確認する自己参照に近い部分を含む。ルーティングのハッシュ→ビュー契約を外部表で検証する形に寄せる（低優先度）。
- 良いテストも多い: `internal/auth/perimeter_test.go`/`oidc_test.go`/`passkey_test.go` の否定系、`internal/gateway/visibility_test.go`/`proxy_test.go`/`security_test.go` のヘッダー剥離・CORS・rate limit、`internal/runtime/k8s/reconcile_test.go` の不変フィールド保持/ステータス条件、`internal/runtime/pod/run_test.go:603-734` の read-only staging/cleanup、`internal/data/sqlitedb` の FTS5/vec、`internal/data/s3` の署名改ざん、`internal/cli/cli_test.go` の secret 値非出力などは残す価値が高い。

### TQ-09 [中] 重複・広すぎる fake authorizer

- `internal/data/kv/kv_test.go:51-73`、`internal/data/s3/s3_test.go:66-88`、`internal/data/sqlitedb/sqlitedb_test.go:58-78` はほぼ同一の human role / capability 行列 authorizer を 3 パッケージに手書きコピーしている。本体の `mesh.Authorizer` は別のテスト（`internal/mesh/authorizer_test.go`）と control acceptance が所有するため、3 重複は保守負債であり、実装とずれても検出されない（例: role 追加時に 3 箇所を直し忘れる）。
- `internal/gateway/helpers_test.go:50-67` の `testAuthorizer` は任意コールバックで、`internal/gateway/invoke_test.go:72-76` の許可ケースは `canInvoke` が常に `true` を返す。gateway の転送・ヘッダー剥離テストとしては妥当だが、認可テストと読み違えない命名・コメントが必要。
- 修正: サービス層のテストは「Authz に正しい resource/action が渡されたか」を記録する single fake にし、実 `mesh.Authorizer` のポリシー行列は 1 箇所（mesh または control integration）で所有する。可能なら `internal/testutil` で role/authorizer テーブルを共有し、control acceptance の実ポリシーとも整合させる。

### TQ-10 [中] テスト専用 production seam と内部構造への直接介入

- `internal/cli/cli.go:28-33` に「`Options customizes RunWithOptions for tests.`」と明記された exported `Options` と `RunWithOptions`（`:161-167`）。本番の `Run` は常に `Options{}` を渡し、`cmd/mb` も `Run` のみ呼ぶ。`internal/cli/cli.go:766` の `InstallRunner` もテスト注入専用。`internal/cli/cli_test.go:810-835` の `TestRunInjectsHTTPClient` は「テスト用フックが使われること」を検証しており、production の境界（実プロセス・実 HTTP）ではなく seam 自体を守っている。acceptance が実 `cmd/mb` を叩いているので、CLI unit は実 HTTP の `httptest` サーバーと実 `http.Client` だけで足りる。
- `internal/control/observe_test.go:180-181` は `env.srv.reconciler = observeErrorReconciler{...}`、`internal/control/workload_test.go:659-660` は `env.srv.reconciler = failingReconciler{...}` と非公開フィールドを直接差し替える。観測エラー時のフォールバック挙動は価値があるが、注入点が production API に無い内部構造依存。`Options`/KubeClient の fake reactor など境界寄りにする。
- `internal/runtime/isolate/server_test.go:278-292,345-359` は `server.semMu` / `server.sems` を直接ロックして内部セマフォの長さをポーリングする（実装結合 + 5ms sleep）。外部から HTTP の同時実行・429/504 で判定できるなら内部フィールド参照を避ける。
- `internal/control/control.go:136` と `internal/app/control.go:365` の `ensure*With` 注入関数はテスト都合の分割に見えるが、production も既定 ops を渡して使っているため実質ファサード。問題は小さい。

### TQ-11 [中] 実時間 sleep/固定ポート/環境依存/暗黙 SKIP/エラー握り潰し

- `tests/acceptance/data_plane_test.go:261-273` は TTL 2 秒を実時間で 50ms ポーリング（最大 6 秒）。`:402-419` は CPU 使用率を上げるため 150ms ビジーループを回し、`GetHostMetrics` の `CpuPercent > 0` をホスト依存で期待する。CI が高負荷/CPU クォータ/仮想化で不安定になり得る。KV/ホスト監視は unit で時計注入可能なため、acceptance の必須シナリオからは外すか、最小限の 1 ケースに限定する。
- `internal/data/kv/kv_test.go:577-582` は janitor の掃除を 1ms 間隔で 1 秒期限まで実時間ポーリング。`internal/runtime/isolate/server_test.go:291,358` も 5ms ポーリング。実時間依存の「eventually」は失敗時の診断が難しく、遅い環境でフレークし得る。チャネル通知/明示的 tick をテスト用に用意するか、CI のタイムアウトを十分取る。
- `scripts/e2e-k3d.mjs:9` の既定ポート 18080 は固定。クラスタ名は PID で一意だがポートは共有なので並列実行で衝突する。また `verifyPrerequisites` はポート空きを検査しない。`MOTHERBASE_E2E_PORT` を空きポート自動選択にし、衝突時にわかりやすいエラーを出す。8080 衝突との関連は TQ-05。
- `tests/acceptance/helpers_test.go:54-80` の `buildCLI` は `TestMain` で `go` を PATH から探し `go build`。`/tmp/opencode` を優先するハードコード、タイムアウト無し。`:450-...` の `runCLI` は `MOTHERBASE_URL`/`MOTHERBASE_TOKEN` 以外の環境変数をそのまま継承する（`MOTHERBASE_MASTER_KEY` 等のホスト設定が CLI に漏れ得る）。テスト用に最小限の env allowlist にする。
- 黙ってスキップされる箇所: workerd 2 件（TQ-01）、`internal/runtime/pod/run_test.go:504-507`（node 不在時。mise で node 固定なので通常は動くが、`go test` 単体では SKIP）、`internal/app/control_test.go:398`（ホストにサービスアカウントトークンがあると SKIP）、`internal/hostmonitor/collector_test.go:299`（`/proc/stat` 不在）、`scripts/tests/check-skills.test.mjs:87,107,132`（node_modules 無しで SKIP）。検証ゲートでは「必須テストの skip 数 = 0」を検査し、環境不足は失敗にする。
- テストコードのエラー握り潰し: `.golangci.yml:31-38` が `_test.go` の errcheck/bodyclose 等を無効化。`tests/acceptance/helpers_test.go:96-104`（`io.ReadAll` の error 無視、`_ = w.Write`）、`internal/runtime/isolate/server_test.go:296`（`req, _ := http.NewRequest`）、`internal/data/kv/kv_test.go:568-569`（戻り値無視）など。失敗注入/クリーンアップ失敗をテストが検出しない原因になる。少なくとも新規テストでは helper の `t.Fatal` 処理を統一し、`_test.go` 除外を bodyclose/errcheck について縮小する。

## 6. 検証プロセス・gitleaks・lint・README（TQ-14/TQ-15）

### TQ-14 [中] インストーラーの失敗注入・実 k3d 再実行・K8s API 失敗注入の不足

- `internal/install/install_test.go` の 10 テスト（`:496-908`）はすべて `fakeRunner` の正常系/未検出系で、`resolveCredentials` の出力エラー、apply/rollout 失敗、tmp kubeconfig の失敗時削除、context cancel を網羅しない。`TestInstallerDryRunMakesNoRunnerCalls` は dry-run のみ。
- 実クラスタでの `init` 冪等性（同じクラスタ・namespace に対する 2 回目 init、既存 Secret/DB/設定の保持、image 差し替え）を検証しない。`e2e:k3d` は PID 単位で新規クラスタを作り、終了時に削除するだけ（`scripts/e2e-k3d.mjs:232-247`）。詳細な検証は `/tmp/opencode/verify*` の一回限りスクリプトで、リポジトリのテストではない。
- `internal/runtime/k8s/reconcile_test.go:435-462` の失敗系は nil client / nil spec / missing token のみ。fake client の `PrependReactor` 等で Get/List/Create/Update/Delete 失敗を注入するテストが無い。`TestObserveStatusAndNoMutation` は stale リソース非削除を確認するが、実 API server の検証中に不完全なマニフェストが拒否されるケースは検証しない。
- 修正: 上記失敗注入テスト、`resolveCredentials` fail-closed 修正、e2e の再実行シナリオ、envtest ベースの実 apiserver 検証を追加。

### TQ-15 [低] gitleaks:allow、lint 除外、skills 検証、セットアップ

- `gitleaks:allow` は 4 箇所すべてテスト用固定定数（`tests/acceptance/helpers_test.go:35`、`internal/app/control_test.go:550`、`internal/control/helpers_test.go:86`、`internal/control/control_test.go:286`）。本番コードへの bypass は無いが、インラインの無期限 allow は同じ行に本物の秘密が追加されても見逃し得る。`.gitleaks.toml` でテストファイルパス＋既知ダミー値の regex に限定するのが安全。
- `.golangci.yml` の `_test.go` 除外（上記）は「テストは失敗を assert しない」方向の弱体化。`//nolint:gosec` は本番にも多いが理由コメント付きで妥当なものが多い（固定パス/定数ヘッダー等）。`internal/runtime/isolate/proxy_test.go:53` の golden `buildWorkerdConfig` は実装仕様を固定するが、workerd の設定形式は独立契約なので妥当（ただし実際の workerd で検証されない限り TQ-01 のリスク残る）。
- `scripts/tests/check-skills.test.mjs` は `node_modules` 不在時に CLI テストを skip（`:21-35,87,107,132`）。`.agents/skills` は `scripts/check-skills.mjs:49-63` の対象外で、`mise run test:check` の出力（`/tmp/opencode/final-test.log`）は「検証対象のスキルはありません」となり、実質 no-op。`.config/mise.toml:27` は skills 復元失敗を `|| echo` で成功扱い。skills-lock の検証をしたいなら `.agents/skills` を対象に含め、復元失敗を fail-closed にするか、このチェックを削除する。
- `mise run test:scripts` は `scripts/tests/*.test.mjs` を全て走らせるが、`e2e-k3d.test.mjs` は補助関数のみで e2e 本体の cleanup/URL/port 検証は無い（TQ-05/TQ-11）。

## 7. 推奨する具体的な高価値テスト／ゲート（優先順）

### P0（まず fail-closed な検証基盤へ）

1. **`verify` ゲートの新設（または `test` の再構成）**
   - `proto:check` を必須化。`build`（`build:api` / `build:web` / `build:go`）を実行し、`internal/webui` が実 dist を配信するテストを追加（503 を許容する `webui_test.go:83-105` は、ビルド済み前提のモードでは 200 必須にする）。
   - `test:go` に coverage を追加し、`test:coverage`（TS 85% しきい値）もゲートに含める。レポートに実行時刻・テスト数・coverage を保存。
   - `workerd` を mise/Docker のどちらかで必須化。`MOTHERBASE_REQUIRE_WORKERD=1` で未存在なら SKIP ではなく失敗。`go test -race -count=1 ./...` の `tests`/`skip` 集計を検査し、必須テストの skip を失敗にする。
   - gcc/ビルドツールを `README` 前提と mise/コンテナに明記。Docker を必須にするなら `build:image` もゲートに含める（重い場合は `verify:full` と `verify:fast` に分け、どちらが何を保証するか README に明記）。
2. **真の黒箱 acceptance harness**
   - ビルド済み `motherbase control` を一時 DataDir・実 HTTP・実 SQLite で起動するテスト（既存 `tests/acceptance` の HTTP/Connect シナリオをそのまま流用可能）。環境変数優先順位、シグナル停止、再起動永続化、noop reconcile 状態を検証。
   - `cmd/mb` の CLI 全コマンド（secret/token/status --json を含む）を実 control に対して実行。`runCLI` の env allowlist 化、port は `:0` 取得。
3. **TS↔Go Connect 契約テスト**
   - `packages/api/tests` で実 control バイナリに Connect transport で接続し、SetupAdmin→認証→Config/Workload/Artifact/Secret/KV/S3/SQLite/Logs（streaming）を代表 1 本ずつ検証。JSON フィールド名・エラーコード・URL パスを実サーバーに突き合わせる。
   - Web UI は Playwright（既存依存）または Vitest browser mode で実サーバーに対しセットアップ→ログイン→概要/設定/ワークロード画面のスモーク。`browserTestConfig` を使うか削除。
4. **e2e-k3d をシナリオ化**
   - `mb init`（空きポート自動選択、traefik 不在確認）→ SetupAdmin/API token → `mb push`（js-isolate + go-pod + できれば OCI busybox）→ WorkloadStatus `deployed` 待ち → Gateway 経由の public/protected/internal 認証・ヘッダー剥離・rate limit → logs/watch → rollback → 既存クラスタへ 2 回目 `mb init` で認証情報/DB 保持 → クラスタ削除。healthz/root HTML だけで終わらない。
5. **インストーラー fail-closed 修正 + 失敗注入**
   - `resolveCredentials` のエラー分類（NotFound のみ新規）、strict JSON/base64/キー検証。fakeRunner で transient error / invalid JSON / invalid base64 / partial keys / apply failure / rollout failure / canceled ctx を検証し、tmp kubeconfig 非残存を assert。

### P1（実クラスタ/実 API の再発防止）

6. **envtest（または kind/k3d）による調停検証**: Render した Deployment/Service/PVC/NetworkPolicy を実 apiserver に apply し、Deployment の ready/unavailable を実際に観測して WorkloadStatus の条件（deployed/pending/error, unavailable) を確認。RBAC Role が本当に control の API 呼び出しを許可するかも確認。
7. **K8s API 失敗注入**: fake client の reactor で Get/List/Create/Patch/Delete を失敗させ、部分適用/再試行/cancel 時の安全性（base install リソース非削除、エラー status、クラッシュしない）を検証。
8. **Docker イメージスモーク**: 非 root uid 1000・`/var/lib/motherbase` 0700/0555 マウント・`workerd --version`・healthz/Web UI・旧スキーマ DB fixture からのマイグレーションと再起動保持を `docker run` で確認。Dockerfile に HEALTHCHECK を入れるか、その不在理由を明記。
9. **ACME/ブラウザー認証**: Pebble 等のローカル ACME で HTTP-01/TLS-ALPN を 1 本通す。WebAuthn は可能なら CDP virtual authenticator、難しければ control 実 HTTP + 偽 authenticator まで。
10. **非 HTTP トリガー/仕様適合**: cron/once/queue/topic/CRDT の実行層が存在するなら acceptance に追加、未実装なら docs/features とテストのトレーサビリティを明示。`ui-sdk` 等 tech_stack の不整合を解消するかチェックを追加。

### P2（テスト衛生）

11. `packages/api/tests/clients.test.ts` の descriptor 在庫コピー、`internal/app/isolate_test.go:146-151` の定数テスト、`internal/control/unit_test.go` の HMAC 再計算を整理（TQ-08）。`tests/acceptance/auth_cli_test.go:302-328` は独立ゴールデンへ。
12. 3 重複の matrix authorizer を共通化し、gateway の `testAuthorizer` には「認可ポリシーではなく転送テスト用の常時許可 fake」と明示。実 `mesh.Authorizer` の行列は 1 所有者へ（TQ-09）。
13. `apps/web` の実時間 sleep/ビジーループを acceptance から外すか計測をモック可能に。`e2e-k3d.mjs` の既定ポートを空きポート化。`go test` の SKIP 集計をゲートに追加（TQ-11）。
14. gitleaks のインライン allow をパス限定 `.gitleaks.toml` に移行。`_test.go` の errcheck/bodyclose 除外を縮小し、helper の `_` 無視を減らす。skills 検証を `.agents/skills` に対応させるか削除（TQ-15）。

## 8. 結論

既存の単体・結合テストは「書かれている範囲」では比較的具体的で、否定系や境界の検証も多い。しかし **テストの重心が fake Kube / fake runner / fake Connect clients / happy-dom に閉じており、実バイナリ・実コンテナ・実 workerd・実 apiserver・実ブラウザーの境界を守るテストがほとんど無い**。また Go のカバレッジ床、proto ドリフト、Web UI ビルド、Docker イメージ、workerd の必須実行がゲートから漏れているため、`mise run test` の green は「実環境で動く」ことを保証しない。第 7 節の P0（黒箱 control + TS 契約 + workerd 必須化 + e2e シナリオ + install fail-closed）を先に入れることで、今回の k3d 検証で見つかった欠陥群をリポジトリ内で再発検出できる状態に近づく。
