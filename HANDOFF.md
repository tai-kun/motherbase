# MotherBase 作業引き継ぎ資料

最終更新: 2026-12-20  
対象読者: このリポジトリの作業を引き継ぐ別の AI エージェント／開発者  
最初に読む順番: `AGENTS.md` → 本ファイル → `docs/audits/README.md` → 担当領域の監査レポート

## 最重要事項（最初に認識すること）

- **現在の MotherBase は M1 未完了・リリース不可**です。以前の「最終リリースゲート PASS」判定は撤回済みです。
- 独立した 16 視点の敵対的監査（2026-12-20）で、Critical / High の欠陥が多数確認されました。**修正はまだ着手していません**（監査はすべて読取専用で実施）。
- 実装コードは作業ツリー上に存在しますが、**未コミット**です。`HEAD` は既存の docs コミット 2 件のみです。**`git reset --hard` / `git clean -fdx` 等で作業ツリーを破壊しないでください。**
- テストの green を完了根拠にしないでください。既存の `mise run test` は仕様逸脱・実クラスタ不具合・環境衝突・実ブラウザ不具合・ライセンス問題を検出できていません。
- 修正は **P0（停止・隔離・認証・データ整合性・環境）→ 受入基準/検証ゲート再構築 → P1（仕様適合・UI・文書・テスト）→ 独立再監査** の順を推奨します。

## 1. リポジトリと作業状態

- 作業ディレクトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- `HEAD`: `151d162 docs: 設定例を TOML から YAML に変換`（履歴は docs の 2 コミットのみ）
- 作業ツリー: 変更 3 ファイル（`.gitignore`, `README.md`, `docs/tech_stack.md`）＋大量の未追跡ファイル（非無視で約 331 ファイル）。実装のすべてが未コミットです。
- 主な実装配置:
  - `cmd/motherbase`（3 ロール: `control` / `isolate-runner` / `pod-wrapper`）、`cmd/mb`、`internal/app`
  - `internal/configspec`, `control`, `auth`, `store`, `secrets`, `artifacts`, `logging`, `hostmonitor`
  - `internal/data/{sqlitedb,kv,s3}`
  - `internal/gateway`, `mesh`, `runtime/{isolate,pod,k8s,protocol}`, `cli`, `install`, `webui`
  - `proto/motherbase/v1`, `gen/go`, `packages/api`, `apps/web`
  - `deploy/k8s/base.yaml`, `tests/acceptance`, `Dockerfile`
- ローカル成果物（gitignore 対象・未追跡）: `dist/motherbase`, `dist/mb`, Docker イメージ `motherbase:dev`（いずれも監査前のビルドであり、修正済みリリースではありません）。
- 監査資料: `docs/audits/01-*.md` 〜 `16-*.md`（全 16 レポート、合計約 6,179 行）と索引 `docs/audits/README.md`。gitleaks スキャン済みで秘密値なし。
- GitHub Actions はユーザー指示により未作成です。`.github/` はありません。
- `.agents/` は gitignore 対象で、`skills-lock.json` と `mise run setup` の `skills experimental_install` で復元する設計です。ただし現状の setup は失敗を握り潰すため要注意です（監査 10/15）。

## 2. ユーザー要求・不変条件

1. **`AGENTS.md` を厳守**: TS/CSS は kebab-case、内部 TS ファイルは `_` 接頭辞、ブラウザ専用は `.client.ts(x)`、サーバー専用は `.server.ts(x)`、Node/Bun 専用は `.node.ts(x)`/`.bun.ts(x)`。コメントは原則禁止で、許可された 5 分類（外部要因の挙動、ツール制御、公開 API ドキュメント、設計リンク、テストの AAA 構造）のみ。
2. **TypeScript 開発基盤は `tai-kun/ts-template` を参考**にした pnpm モノレポ（Vite Plus、oxlint/oxfmt、Vitest、tsconfig references、scripts、skills）。参考実装は `/home/taikun/Documents/GitHub/tai-kun/ts-template`（読取専用）。
3. **Go 開発基盤は静的正検証を強固に**し、一般的なベストプラクティスに従うこと（gofmt、go vet、golangci-lint、govulncheck、osv-scanner、race テスト）。
4. **GitHub Actions は作成しない**。
5. **すべてのコマンドは mise tasks から実行可能にする**（`.config/mise.toml`）。CLI の利用自体（`./dist/mb`）は製品操作として例外。
6. **M1 のスコープ**は `docs/roadmap.md`。M2/M3 機能を M1 の完成条件に混ぜない一方、設定スキーマが未実装機能を黙って受理・保存・「有効」表示してはいけない。
7. **`docs/tech_stack.md` の採用技術に従う**。逸脱・置換・延期が必要なら、実装担当の独断ではなく依頼主へエスカレーションして承認を得る。特に UI は `ui-sdk`（`@ui-sdk/solid`）を基盤とし、SolidJS v2、CSS Modules、Adobe Spectrum 2、TanStack Solid 群、`@connectrpc/connect-web`、CodeMirror 6、`@dschz/solid-flow` + `elkjs`、uPlot（`@dschz/solid-uplot`）が指定されている。互換性問題は薄いアダプタ層で吸収する前提。
8. **SSOT**: 独立設計記録（ADR 等）は作らない。再発防止制約・非自明な仕様判断はテストまたは最小限のコード内コメントへ定着させる。本引き継ぎ資料と監査レポートはユーザーが明示的に依頼した作業資料である。
9. **他プロジェクトを壊さない**: このホストの既存 k3d クラスタ・コンテナ・ポート・kubeconfig・sysctl を無断で変更・停止しない。検証後はクラスタ/コンテナ/一時トークンを確実に片付ける。
10. **依頼主の承認なしにコミット・push・本番反映をしない**（現状は未コミット）。変更前に必要ならユーザー承認のうえでベースラインのブランチ／コミットを作る。

## 3. 重大問題の要約（まずここから着手）

詳細・再現手順・修正案は各監査レポートにあります。重複する所見は代表参照のみ記載します。

### A. 停止・隔離・認可（P0 最優先）

- **共有 PVC の全露出**: 全 Pod / OCI ワークロードが `motherbase-data` PVC 全体を RO マウントし、`control.db`・`master.key`・全 SQLite/S3/成果物/ログ/秘密暗号文を Binding/Casbin ACL を迂回して読めます（03 F-02, 07 R-01, 08 F-01, 14 C-01）。
- **isolate-runner 無認証到達**: 呼出ヘッダのみ信頼して secrets/capability を取得・実行し、NetworkPolicy もありません。任意 Pod から Gateway の visibility/ACL を迂回可能です（07 R-02, 08 F-02, 03 F-16）。
- **同一 origin の stored XSS**: 管理 UI/API とワークロード/S3 が同一 origin で、ワークロード HTML や S3 の任意 Content-Type inline 配信が管理者セッションで管理 API を操作できます（03 F-03/F-04）。
- **内部 invoke ACL バイパス**: デコード済みパスへの `keyMatch2` 適用で `%2e%2e`/エンコードスラッシュ等による許可外到達、メタ文字・パターン不整合（08 F-04, 03 F-10）。
- **レート制限回避**: 未検証の Bearer 文字列がバケットキーになっており、偽トークンで完全回避。内部/ヘルス/S3 の扱いも不適切（03 F-06, 08 F-03, 14 C-04）。

### B. 認証・アカウント・トークン

- **OIDC 乗っ取り（Critical）**: subject/issuer を保存せず username/空 email だけで既存 admin に結合し、初期 admin を乗っ取れます。state がブラウザに束縛されずログイン CSRF も成立（03 F-01/F-18, 05 C-1/C-2, 13 A-01）。
- **OIDC/Passkey の実利用不能**: Web UI の OIDC ログインは絶対 URL を `redirect_to` に渡しサーバーは相対パスのみ許可するため必ず失敗。Passkey 登録 UI なし、セッション失効 401 の全体処理なし（04 F-02/F-08/F-09, 13 A-02）。
- **perimeter / 権限昇格**: Tailscale ヘッダー/XFF 偽装・perimeter 全員 admin、perimeter モードでも builtin 認証残存、operator の wildcard write による config 経由 admin 昇格（03 F-08/F-09/F-17）。
- **トークン導線のデッドロック**: bootstrap token はセットアップ専用で CLI Bearer に使えず、`mb token create` は Admin トークン必須、Web UI にトークン管理なし、CLI ログインなし。初回 API トークン取得が不可能。`CreateAPIToken` の未指定ロールも暗黙 admin（12 CRIT-2, 13 A-03）。
- bootstrap token の平文 INFO ログ出力、平文 HTTP 前提、dry-run 出力への secret 混入、Secure Cookie 不備（03 F-19/F-20, 11 F-04）。

### C. DoS・容量・実行ランタイム

- **未認証 DoS**: Connect body 無制限・gzip 爆弾・HTTP Read/Write timeout なし、Argon2id 64MiB の並列無制限、control の resource limit なし、S3 が署名検証前に最大 512MB をメモリ読込（03 F-05〜F-07, 14 C-02/C-03, 06 S3-4）。
- **SQLite 読み取り専用バイパス**: `PRAGMA query_only=''` 等で authorizer を迂回、`BEGIN`/`SAVEPOINT` が接続プールに残留して他利用者の書込み・stale snapshot を汚染（06 SQL-1〜SQL-3）。
- **workerd/wazero**: slot/プロセス/一時ディレクトリ/pin/semaphore の無期限蓄積、1 リクエストの cancel/timeout/oversize で共有 workerd を kill、全バッファ応答で SSE/WebSocket 不可、request body 無制限、Wasm は Binding を呼べずデータ接続不能（07 R-03〜R-06/R-13, 14 C-06〜C-08）。
- **pod-wrapper**: PID1 として孤児を reap せず、`setsid` でメモリ監視/kill を回避可能。`resources.memory` とガード不連携、CPU 制限なし、`PORT` 契約・readiness/liveness probe 不在（07 R-08/R-09/R-12/R-15/R-16, 08 F-05）。
- KV/leases/logs/artifacts/S3 の無制限蓄積、5Gi PVC 共有、KV janitor 無効、ログ 1 件 1 commit 等（06, 14 C-14〜C-17）。

### D. データ整合性・制御プレーン

- secrets の採番と暗号化が非分離で並行 `Set` により AAD 不一致の復号不能暗号文を保存可能、`Delete` ロックなし（05 C-4）。
- インストーラーが `kubectl get secret` の一時エラー/破損 JSON でも新規認証情報を生成して適用し、**既存 master key を上書き**（`internal/install/install.go:264-293`, 05 C-3, 11 F-07）。
- `PushConfig` の保存・active state・snapshot 差替えが非原子的、artifact-only push/rollback の ETag が再起動で変化、reconcile エラー握り潰し後の再 push が no-op で再試行不能、`force` が revision conflict と削除保護を兼用、`pitr: true` を黙って受理（05 C-6/C-7, 06 CFG, 08 F-09）。
- S3 の原子性/UTF-8 キー/ページング/サイズ、KV fencing token 再起動リセット、ログ欠落・ページング等（06, 05）。

### E. Kubernetes・導入・環境

- `motherbase-fast` StorageClass 未作成で fast PVC 利用不能、リソース名衝突、control Deployment が RWO PVC + RollingUpdate、readiness が `/healthz`、Reconcile の部分適用・prune 順序・エラー処理、TLS 有効化で内部 HTTP 通信が破綻、TLS 変更が push で未反映、ACME/k3s の配備不足（08, 01 H5, 13 R-04）。
- **既定ポート 8080 が別プロジェクトに占有**: 実測で `cutius-dev` の k3d LoadBalancer が `0.0.0.0:8080`/`[::]:8080` を使用。README・CLI・installer・Vite dev proxy が 8080 前提で、`mb init` に事前確認なし（02 F-01）。
- `fs.inotify.max_user_instances=128` で既存利用が逼迫し、`e2e:k3d` が事前検査なしで失敗（02 F-02）。
- `mb init` の既存クラスタ再利用が所有者/Traefik/ポート/Secret を検証せず、k3d 作成が kubeconfig の current-context を書き換え、失敗時に一時 kubeconfig が残る（02 F-03/F-04）。
- k3s はイメージ未ロード＋`IfNotPresent`、公開 URL `http://localhost` 固定、443 未公開、既存 Traefik 対応なし（12 HIGH-3/HIGH-4, 16）。
- Docker は `workerd-linux-64` 固定で arm64 ビルド不可、`.env` がビルドコンテキスト/中間 web ステージへ混入、ベース/apt/npm の固定・checksum なし（11, 16）。

### F. 再現性・開発基盤・ドキュメント

- **クリーンクローン不能**: `@motherbase/api` の `dist` が gitignore 対象なのに `apps/web` が依存し、`setup` 直後の `test`/`check`/`dev`/`build:web`/`tsc -b` が失敗（978 エラー）。README の `build:image` は `dist/mb` を作らず、直後の `./dist/mb` が存在しない（10 H-01/H-02, 12 CRIT-1, 16 S1）。
- 初回 API トークン導線欠如、README のセットアップ/CLI 例/公開 URL/TLS/S3 署名 URL/運用回復手順の誤り・不足（12）。
- アプリ開発者契約（Binding URL/env、Connect JSON パス、内部 invoke、Wasm envelope、Pod 8080、`_PREVIOUS` 等）が文書化されていない（12 HIGH-8〜HIGH-12）。
- `docs/features.md` / `README.md` / `docs/tech_stack.md` が未実装機能（CRDT、Cron/Queue/Topic、PITR、画像変換、RBAC、`mb dev/types/upgrade` 等）を現在形で記載（12 HIGH-13）。
- 設定スキーマが `cron/once/queue/topic/crdt` trigger、CRDT、Topic、PITR 等を受理・保存するが実行時に無視。Web UI が「PITR 有効」等と誤表示（01 H1/H2/M4/M7/M8, 13 K-01）。
- Go は Linux 専用実装で macOS/Windows ビルド不能、race に gcc を暗黙要求、Go カバレッジなし（10 M-07/M-08, 16）。
- Connect 2.4.1/2.4.2 の混在、Vitest project 探索漏れ、`check-skills` 実質 no-op、`setup` の skills 失敗握り潰し、Node EOL/OSV 更新スクリプト退行、AGENTS 規約の自動強制なし（10）。

### G. UI（仕様逸脱と実害）

- **指定スタック欠落**: `ui-sdk`（`@ui-sdk/solid`）が依存・ソースとも皆無。TanStack Solid 群、Adobe Spectrum 2 の実体、uPlot、solid-flow/elkjs、薄い互換アダプタも不採用。`docs/tech_stack.md:35` ほかへの違反（04 F-01/F-03〜F-06, 01 H9/M1）。
- OIDC ログイン必ず失敗（実ブラウザ再現）、Passkey 登録 UI/成果物アップロード UI なし、セッション失効未処理（04 F-02/F-07/F-08/F-09）。
- S3 バケット切替競合、設定反映中の編集上書き、SQLite DB 切替結果混在、破壊的 Exec 確認回避、ログ `FATAL` フィルタ不整合、シークレット名プレースホルダ規則違反、モバイルフォーカス/コントラスト/Modal の a11y 不備（04）。
- 234 テストは全モック/happy-dom で、実サーバー/実ブラウザ/実 API 境界を検証せず、OIDC 絶対 URL・小文字シークレット等のバグをテストが仕様として固定（09）。

### H. テスト・供給網・ライセンス

- workerd 実テストは標準 `mise run test` で常時 skip、受入テストは in-process + fake Kube/fake runner、実バイナリ/実 K8s/実コンテナ/実 UI を検証せず、`proto:check`/UI build/Docker/k3d は `test` ゲート外（09）。
- `github.com/luist18/sqlite-vec-go v0.1.0-alpha.1` に LICENSE なし、生成コードにも上流 sqlite-vec のライセンス/出典通知なし。ルート `LICENSE`・NOTICE・第三者通知・パッケージ LICENSE/README 欠落。`pnpm audit --audit-level critical` は弱く、Go ライセンス監査なし（11 F-01/F-02）。
- k3s `curl -sfL https://get.k3s.io | sh -` が無固定・無検証、buf remote plugin 未固定、ベースイメージ/apt/npm/workerd の整合性固定なし（11 F-03/F-06/F-08, 16）。

## 4. 作業開始手順（次のエージェント向け）

### Step 0: 安全確認とベースライン保護

1. `git status --short` と `git log --oneline -3` を確認。**未追跡ファイルを消さない**。必要ならユーザー承認のうえで作業ブランチ／ベースラインコミットを作成する。
2. `docs/audits/README.md` と担当領域の監査レポートを読む。レポートは修正前のスナップショットなので、着手前に現在のコードで所見を再確認する。
3. ホスト状態を確認（読取専用）:
   - `ss -ltnp`：8080 は `cutius-dev` が使用中。**8080 を前提にしない**。
   - `k3d cluster list`：`arc` と `cutius-dev` は他プロジェクト。**停止・変更しない**。
   - `kubectl config current-context`：現在 `k3d-mb-verify-1797757787`（削除済みクラスタの stale context）を指している。必要な検証では明示的な kubeconfig を使い、他コンテキストを汚さない。
   - `/proc/sys/fs/inotify/max_user_instances` は 128。変更する場合は一時的に行い、終了時に必ず元へ戻す。

### Step 1: まず検証基盤と再現性を直す（修正を安全に検証するため）

- クリーンクローン再現性: `@motherbase/api` のビルドを `setup`/`test`/`build:web`/`dev` の依存に組み込み、生成 `dist` に依存しない形にするか build を必須化。README の起動手順を実行可能なコマンド列へ修正。
- `mise run test` を実質ゲートへ: workerd 実テストを skip させない（workerd を mise/task で供給するか、未導入なら明示的に fail）、実クラスタ E2E・実ブラウザ UI・プロトコル境界・セキュリティ否定テスト・Go カバレッジ/ライセンス検査を組み込む。`proto:check` とクリーンビルドもゲートへ。
- 仕様適合ゲート（要件 ID → 実装ファイル → テスト → 根拠）を用意し、`ui-sdk`/TanStack/Spectrum 2/uPlot/solid-flow/chi 等の採用状況を機械検証できるようにする。
- ポート/クラスタ所有権/inotify/Docker の preflight を `mb init`・`e2e:k3d` に追加。既定は衝突しない動的/明示ポートへ（8080 固定を廃止し、README 例も環境に合わせる）。

### Step 2: P0 修正（優先順）

1. **テナント分離・認証境界**: 共有 PVC 全体マウント廃止（per-workload 成果物/ボリューム分離）、isolate-runner の内部認証と NetworkPolicy、管理 UI/API とワークロード/S3 の origin 分離（または厳格な隔離・Content-Disposition/Content-Type 制御）、内部 invoke のパス正規化/ACL 修正。
2. **認証・権限**: OIDC の issuer/sub 永続化と既存ユーザー結合禁止、state ブラウザ束縛、UI の `redirect_to` 相対パス修正、perimeter の信頼境界/ロール再設計、operator 権限の最小化、初回 API トークン取得フロー（UI/CLI）、bootstrap token ログ廃止、secret 競合/インストーラー master key 上書き修正。
3. **DoS・容量**: body/gzip 上限、HTTP timeout、Argon2 同時実行制限、認証前レート制限、内部 endpoint のレート制限分離、S3 の事前読込廃止とストリーミング/サイズ上限、SQLite の PRAGMA/transaction/query 制御、KV/log/artifact/S3 の上限。
4. **実行ランタイム**: workerd/wazero のプロセス/キャッシュ/セマフォのライフサイクル修正、cancel の隔離、ストリーミング対応、body 上限、PID1/reaper/setsid 対策、メモリ/CPU ガードと `resources` の連携、Pod の PORT/readiness/liveness 契約。
5. **データ整合性**: secrets の採番・暗号化原子化、PushConfig 原子化/再試行/ETag 契約、`force` の分離、削除保護、S3 原子書込み/UTF-8 キー/ページング、KV fencing/リーク、ログページング/欠落修正。
6. **K8s/導入/TLS**: health/readiness と control の再起動戦略（RWO PVC）、fast StorageClass、リソース名衝突、Reconcile 順序/エラー/リトライ/prune、TLS と内部通信・probe・k3s image ロード/公開 URL/443、ACME の扱いを明確化。
7. **供給網・法務**: `sqlite-vec` 依存のライセンスを明確化（自前ビルド/正規ライセンス版へ切替、MIT/Apache 通知・出典・LICENSE/NOTICE 整備）、k3s installer の固定/検証、Docker ベース/apt/npm/workerd の digest/checksum 固定、arm64 対応、`.dockerignore` の `.env*`/鍵除外。Go ライセンス監査・SBOM をゲート化。

### Step 3: P1（M1 仕様適合・UI・文書・UI 不具合）

- `ui-sdk`・TanStack Solid 群・Spectrum 2・uPlot・solid-flow/elkjs のいずれかを実装するか、ユーザー承認を得て `docs/tech_stack.md` を正式改訂する。**無断で独自実装に置き換えない。**
- 未実装の trigger（cron/once/queue/topic/crdt）、CRDT/Topics、PITR、extensions、egress/GPU の未対応を設定で受理しない（明示エラーまたは「未対応」表示）。あるいは M1 の範囲で実装する。
- Wasm Isolate のホスト Binding、OCI 脱出ハッチの wrapper/secrets/bindings/capability 相当を実装するか、M1 の制約として設定・UI・文書で明示し承認を得る。
- UI 不具合（OIDC、Passkey 登録、成果物アップロード、設定/SQLite/S3 競合、破壊的 SQL 確認、セッション失効、a11y）と実ブラウザテストを修正・追加。
- README/`docs/` の誤り・未実装の現在形記載を修正し、アプリ開発者契約（Binding、Connect JSON、認証、Wasm envelope、Pod 8080/`PORT`、秘密 `_PREVIOUS`、OCI 制約、egress）・運用手順・設定リファレンス・例を整備。
- テスト衛生: fake 依存の受入テストを実サーバー/実クラスタ/実ブラウザへ拡張し、モックがバグを固定しているテストを修正。Go coverage、実 workerd、実 k3d E2E（isolate/go-pod/rollback/壊れた rollout/SQLite FTS5+vec0/KV/S3/ログ/NetworkPolicy/UI）を標準ゲートへ。

### Step 4: 独立再監査（修正担当と別エージェント）

- 修正後に同じ 16 視点（またはリスクに応じた再編）で敵対的再監査を行う。実装担当の自己申告を信用しない。
- 最終報告には「要件 → 実装 → テスト → 実行証拠」の対応表、未検証事項、残存制限を明記する。**green だけをもって PASS としない。**

## 5. 禁止事項・注意事項

- `git reset --hard` / `git clean -fdx` / 未追跡ファイルの一括削除 / 監査レポートの削除をしない。
- 8080 を無条件に使わない。`cutius-dev`・`arc` の k3d クラスタ、Docker コンテナ、kubeconfig、既存プロセスを停止・変更しない。
- sysctl を永続変更しない（変えたら即復元）。k3d 検証後は cluster・一時 kubeconfig・token/secret ファイルを必ず削除する。
- テストを削除・弱体化・skip 常態化して通さない。例外を握り潰さない。`gitleaks:allow` の広い抑制を追加しない。
- 未実装機能を設定・UI・文書で「対応済み」と表示しない。UI/技術スタックの逸脱を独断で正当化しない。
- GitHub Actions を作成しない（ユーザー指示）。コミット・push はユーザー指示があるまで行わない。
- 認証情報・トークン・秘密値を、資料・ログ・チャット・コミット・テスト出力へ書かない。監査レポートの「Needs validation」は確認前に確定事実として扱わない。

## 6. 環境インベントリ（2026-12-20 監査時点）

- OS/資源: Linux x86_64、24 CPU、メモリ約 31Gi、ディスク空き約 447Gi、`/tmp` 空き約 13Gi、UID 1000 はマニフェストの `runAsUser: 1000` と一致。Docker 利用可。
- ポート: `0.0.0.0:8080` / `[::]:8080` は `cutius-dev` の k3d LoadBalancer が占有。`8082` は監査時点で空きだが保証なし。`18080`〜 は検証で使用履歴あり、使用前に `ss -ltnp` で確認。
- 既存 k3d: `arc`（servers 1/1, agents 1/1, LB true）、`cutius-dev`（servers 1/1, agents 0/0, LB true）。**他プロジェクト所有**。`k3d cluster get` 成功だけでの再利用は禁止（所有権・Traefik・ポートを確認する設計へ）。
- kubeconfig: `kubectl config current-context` が削除済み `k3d-mb-verify-1797757787` を指している可能性がある。`kubectl` を使うときは明示 kubeconfig。`/tmp/motherbase-kubeconfig-*` の残骸が過去に確認されているため、検証後は掃除する（他者所有ファイルは消さない）。
- inotify: `/proc/sys/fs/inotify/max_user_instances=128`。UID 1000 の利用が逼迫しており、k3s 起動には一時的に 1024 が必要になる場合がある（過去検証では一時変更後 128 に復元済み）。恒久変更しないこと。
- workerd: ホストの PATH/mise には常設されていない（Docker イメージ `motherbase:dev` には `/usr/local/bin/workerd` 同梱、バージョン 1.20261217.1）。実 workerd テストは `MOTHERBASE_WORKERD_BIN` 指定時のみ実行、通常は skip。ローカル検証用バイナリは `/tmp/opencode/research-workerd/...` に残っている可能性があるが、永続前提にしない。
- ローカル成果物: `dist/motherbase`, `dist/mb`, Docker イメージ `motherbase:dev` は監査前ビルド。修正後は必ず再ビルドする（`mise run build` → `mise run build:image`）。
- 監査レポート原本は `docs/audits/` に格納済み（`/tmp/opencode/audits/` からコピー、秘密情報検査済み）。`/tmp/opencode/` のスクリーンショット・ログは一時物なので、必要な証拠は必要に応じて再取得する。

## 7. 参考コマンド（現状の注意付き）

- タスク一覧: `mise tasks`
- 環境: `mise install` → `mise run setup`（ただし現状の setup は API build 順・skills 失敗握り潰し等问题あり。修正対象）
- 静的検証: `mise run test:check`
- テスト: `mise run test`（**現状は workerd 実テスト skip・実 k3d/実ブラウザ未実行のため、この成功を完了根拠にしない**）
- カバレッジ: `mise run test:coverage`（現状 TS のみ・Go カバレッジなし）
- Proto: `mise run proto:generate`（破壊的）, `mise run proto:check`（非破壊・一時生成＋diff 比較）
- 監査: `mise run audit`
- ビルド: `mise run build` → `dist/motherbase`, `dist/mb`, `internal/webui/dist`
- イメージ: `mise run build:image`（README の直後に `./dist/mb` を使う手順は `build` 未実行のため失敗する。修正対象）
- 実 k3d E2E: `mise run e2e:k3d`（`MOTHERBASE_E2E_PORT` でポート指定可、既定 18080。ただし現状 preflight/inotify 対策・実ワークロード検証は不十分）

## 8. 監査資料の読み方

- まず `docs/audits/README.md` の索引と横断的所見を読む。
- 推奨読順: `15-process-incident.md`（なぜ見逃したか）→ `01-spec-conformance.md`（要件・技術スタック適合）→ `03-security.md`（最優先リスク）→ `02-environment-ports.md`（ホスト衝突）→ `12-docs-operator-ux.md` → `09-test-quality.md` → 担当領域（04 UI / 05 Core / 06 Data / 07 Runtime / 08 Gateway-K8s / 10 Dev基盤 / 11 供給網 / 13 API / 14 信頼性 / 16 再現性）。
- レポートは 2026-12-20 時点のスナップショットです。修正後は該当箇所を現在のコード・テスト・実機で再確認し、最終報告では「修正済み／未修正／要検証」を明確に分けてください。

---

変更履歴: 2026-12-20 初版（16 視点監査完了・修正未着手時点の引き継ぎ資料として作成）
