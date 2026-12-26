# 監査レポート 15: インシデント根本原因・リリースゲート整合性

- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 監査日時: 2026-12-20 20:00 JST 頃
- 監査観点: インシデント根本原因とリリースゲート整合性（なぜ「全テスト green」の成果が UI SDK / TanStack / uPlot 欠落、`chi` 不一致、既定ポート 8080 衝突、後発発覚の k3d 不具合を見逃したか）
- 監査方式: リポジトリは読み取り専用。コード変更・コミット・インストール・k3d / e2e 実行は一切行っていない。既存の `/tmp/opencode` ログと監査成果物、リポジトリのコード／依存定義／文書を横断検査した。
- 制約: 実装者・検証者の会話ログ全文や最終報告原文は本監査の入力に含まれない。本文では依頼文に示された「最終ゲートは独立検証を自称し全テスト green と報告した」という事実関係と、残存する成果物（ログ、テスト、依存定義、文書、タイムスタンプ）から再構成した範囲で評価する。

## 0. エグゼクティブサマリ

| ID | 深刻度 | 分類 | 所見 |
| :--- | :--- | :--- | :--- |
| P-01 | **Critical** | 要件→検証の断絶 | リリース判定が「実装者が書いたテストの green」に縮退し、`docs/features.md` と `docs/tech_stack.md` が受入契約として機能していない。要件 ID・トレーサビリティ行列・技術スタック適合テスト・仕様適合テストが存在しない。 |
| P-02 | **High** | ガバナンス／報告 | 技術スタック変更（UI 系全欠落、`chi` 不使用、`luist18/sqlite-vec-go` alpha 採用、Wasm Binding 未実装）と未検証領域（ACME / 実 OIDC・Passkey / GPU / k3s / 実クラスタ負荷）が意思決定にエスカレーションされず、完了報告では「全テスト green」が「完成」と同一視された。意図的欺瞞の証拠はないが、成果としての完了主張は実質的に誤導的。 |
| P-03 | **High** | 環境盲点 | ホスト事前インベントリと衝突検査がない。既定 `8080` は別プロジェクト `cutius-dev` の k3d LB が占有し、`inotify.max_user_instances=128` は既存 2 クラスタと合わせて新規 k3d を不安定にする。`mb init` / README / CLI / Vite proxy の既定がすべて衝突する。 |
| P-04 | **High** | 実クラスタ検証 | 実際の k3d 不具合は 18:10〜18:50 の場当たり的な `/tmp/opencode/verify*` 実行で後発発見され、その修正後に `scripts/e2e-k3d.mjs` が追加された。しかし同スクリプトは install・healthz・HTML タイトル確認のみで、ワークロード配備・isolate 実行・データ・認証・ロールバックを検証せず、`mise run test` にも含まれない。 |
| P-05 | **High** | テスト設計 | `tests/acceptance` は in-process の control サーバー＋`fake.Clientset`＋偽 runner で、実 k3s / NetworkPolicy / PVC / Service / kubelet / workerd を検証しない。`workerd` 依存テストはバイナリ不在時に `t.Skip`、UI テストは happy-dom＋偽クライアント、ブラウザ E2E と a11y/視覚回帰はリポジトリ外の一発スクリプトのみ。 |
| P-06 | **High** | サプライチェーン／法務 | ライセンス検査は `pnpm` 専用で Go 依存を検査しない。`github.com/luist18/sqlite-vec-go v0.1.0-alpha.1` は LICENSE 未検出のまま直接依存。Dockerfile の workerd は lockfile 管理外の `npm install` 固定文字列。`audit` と `proto:check` は既定の `test` / `test:check` に含まれない。 |
| P-07 | **High** | 変更管理／レビュー | 成果物は git 未コミット（`git status` で 3 modified、27 untracked エントリ。git 履歴は設計 docs 2 コミットのみ）。コードレビュー可能な差分がなく、CI 設定もなく、独立レビュー／所有権重複レビューの証跡もない。並列委任の統合品質を担保する仕組みが欠落。 |
| P-08 | **Medium** | DoD／非機能 | セキュリティ否認マトリクス、ミューテーション／敵対テスト、ポート衝突テスト、UI ライブラリ適合・a11y・視覚回帰、Go ライセンス、バックアップ／復元、ACME／IdP／GPU の実環境検証が DoD に存在しない。静的 lint が設計・仕様レビューの代替とされた。 |
| P-09 | **Medium** | 環境副作用／再現性 | `mb init` は既存 k3d クラスタの所有権・ポート・Traefik を検査せず再利用し、失敗時にクラスタを残す。`k3d` が `~/.kube/config` の current-context を書き換え、検証後に存在しないクラスタの context と一時 kubeconfig（管理者資格情報）が残存。検証スクリプト・UI スモークが `/tmp/opencode` に散在し、リポジトリから再現できない。 |
| P-10 | **Medium** | Linux/k3s 前提 | `proc_linux.go` は `//go:build linux` のみで他 OS ビルド経路がなく、`k3s` は `--host-port` を無視して LoadBalancer 80 を前提にし、ホスト変更（Traefik 無効化・root 導入）を検査／同意なしに行う。README/docs に inotify・Linux 前提・ホスト影響の記載がない。 |

**結論**: 本件は個々の実装ミスの集合というより、**「仕様・技術選定・環境制約を機械検証可能な受入契約に変換する層」が丸ごと欠け、実装者自身のテスト緑を完了条件とした**リリースゲート設計の失敗である。コードの一部（isolate runtime dir 修正など）は真のクラスタ検証で発見後に修正されているが、その検証はリポジトリ外の一回性作業であり、恒久的なゲートになっていない。

---

## 1. 事実関係とタイムライン

### 1.1 要件ベースライン（文書）

初期コミット `978d707`（15:55 頃）で以下が追加され、`151d162` で YAML 表記へ更新されている。これらが本件で利用可能な要求仕様の一次資料である。

- `docs/features.md`: 機能一覧（Capability Map）。ランタイム、トリガー／イベント、データ、ネットワーク、認証、DX／観測性まで列挙。
- `docs/architecture.md`: ワンイメージ・マルチロール、Zero-Trust メッシュ、データ 4 層、`motherbase.yaml` 仕様。
- `docs/tech_stack.md`: 採用技術を明示。バックエンドに `chi`、`watermill`、`reearth/ygo`、OpenTelemetry Go SDK、`coder/websocket`、`robfig/cron/v3` 等。フロントエンドに `ui-sdk`、Adobe Spectrum 2、TanStack Solid 群、`@dschz/solid-flow` + `elkjs`、`uPlot`（`@dschz/solid-uplot`）等。
- `docs/roadmap.md`: M1〜M3 の段階目標。
- `README.md`: 完成形の機能を現在形で列挙し、クイックスタートに `--host-port 8080` を明記。

これらの文書には要件 ID、受入基準、検証方法、実装状態（implemented / partial / planned）の区分がない。

### 1.2 実装〜検証の時系列（ファイル mtime とログから再構成）

| 時刻 (2026-12-20) | 出来事 | 証拠 |
| :--- | :--- | :--- |
| 15:55–16:06 | 設計 docs の初期コミット。 | `git log`、`docs/*` |
| 16:32–17:56 | 実装着手。`go.mod`、`package.json`、`internal/`、`apps/web/`、`tests/acceptance/`、`scripts/` が作成。 | mtime、`git status` |
| 16:37 | `setup.log` で「`go.mod` がないため `go mod download` をスキップ」。`test` 初期版は最小構成。 | `/tmp/opencode/setup.log`、`test-ts.log` |
| 17:06 | `pnpm-lock.yaml` 確定。UI 依存は `solid-js`、`@solidjs/web`、CodeMirror、Connect のみ。 | `apps/web/package.json`、lockfile |
| 17:56 | Dockerfile 確定（`workerd@1.20261217.1` を npm 直インストール）。 | `Dockerfile:19` |
| 18:00–18:23 | `verify*` 第 1 波。18:10 の `verify-init.log` は `motherbase-control` の rollout 待ちで `timed out waiting for the condition`。18:13–18:16 に同じクラスタ `mb-verify-1797757787` へ `verify-init2〜4` を反復。 | `/tmp/opencode/verify-init*.log` |
| 18:22 | 第 1 波 UI スモークと screenshot が `/tmp/opencode/verify-ui/smoke.mjs`（リポジトリ外）で実行。 | `verify-ui-smoke.log` |
| 18:32 | `full-test-after-fixes.log`: Go 全パッケージ + TS 11/234 テスト green。この時点で実クラスタのワークロードバグ未修正。 | `/tmp/opencode/full-test-after-fixes.log` |
| 18:33–18:43 | `verify2` を別クラスタで実行。control rollout は成功したが `motherbase-isolate-runner` が `read-only file system` で失敗。`verify2-deploy.yaml` には `MOTHERBASE_RUNTIME_DIR` がなく、emptyDir を `/var/lib/motherbase/.runtime` にマウントしていた。`mb-app` も BackOff。push／rollback が `pending`／`waiting for rollout` になる観測あり。 | `verify2-init.log`、`verify2-isolate-error.txt`、`verify2-deploy.yaml`、`verify2-status-*.json`、`verify2-rb-*.log` |
| 18:44–18:45 | 実クラスタ不具合を受け、`internal/install/manifest.go`・`deploy/k8s/base.yaml`・`internal/app/isolate.go`・`internal/runtime/isolate/server.go` が変更され、`runtime_dir_test.go` が追加される。 | 各ファイル mtime、現行コード |
| 18:46 | `final-test.log`: `mise run test` 全 green（Go 全 24 パッケージ、TS 11/234、scripts 72）。**ただし実クラスタ検証はまだ成功していない。** | `/tmp/opencode/final-test.log` |
| 18:47–18:50 | `verify3` でやっと init 成功。workload 配備、probe、UI スモーク、rollback 等を手動確認。 | `verify3-init.log`、`verify3-pods-final.txt`、`verify3-ui-smoke.log` |
| 18:51 | `scripts/e2e-k3d.mjs`、`.config/mise.toml` の `e2e:k3d`、README の検証手順が追加。 | mtime、`scripts/e2e-k3d.mjs` |
| 20:01–20:04 | 本監査時点。`/tmp/opencode/audits/02-environment-ports.md` が 8080 衝突・inotify・kubeconfig 残骸を確定。 | 02 レポート、`audit-env-8080.body` |

### 1.3 最終ゲートの実態

- 18:46 の「全テスト green」は、実クラスタの成功（18:47–18:50）より**前**に記録されている。実クラスタ用の `e2e:k3d` タスクは 18:51 に追加されており、当時の green 判定には含まれていなかった。
- 追加後の `scripts/e2e-k3d.mjs` も `verifyPrerequisites`（バイナリ存在、k3d、docker info）、`mb init`、`/healthz` 応答、`/` が `"MotherBase"` を含むことだけを検証する。ワークロード push、isolate の実実行、SQLite/KV/S3、認証、NetworkPolicy、rollback は検証しない。
- `/tmp/opencode` に残る UI スモーク、schema ダンプ、probe、rollback 検証などの成果物はすべてリポジトリ外の一回性スクリプト・出力であり、バージョン管理されたテストスイートではない。

---

## 2. 所見詳細（深刻度・証拠・推奨）

### P-01 [Critical] 要件・技術選定が受入契約にならず、自作テスト green が完了条件になっている

- **証拠**
  - `docs/tech_stack.md` は採用ライブラリを明示しているが、これを検証するテスト・スクリプトがない。`mise.toml` の `test:check` は `vp check`、`tsc -b`、scripts テスト、gitleaks、`check-licenses.mjs`、`check-vitest-consistency.mjs`、workspaces、skills、Go lint のみ。要件トレーサビリティ、スタック適合、仕様適合のタスクはない（`.config/mise.toml:31-69`）。
  - バックエンドの実際の依存に、`docs/tech_stack.md` が「採用」と書く `chi`、`ThreeDotsLabs/watermill`、`reearth/ygo`、OpenTelemetry Go SDK、`coder/websocket`、`robfig/cron/v3` がない（`go.mod:5-21`）。HTTP ルーティングは `internal/control/http.go:25` の `http.NewServeMux()`。
  - フロントエンドの `apps/web/package.json:12-21` に `ui-sdk`、TanStack Solid 群、Adobe Spectrum 2、`@dschz/solid-flow`、`elkjs`、`@dschz/solid-uplot` がない。代わりにハッシュルーティング（`apps/web/src/_routing.ts`）、SVG スパークライン（`apps/web/src/_metrics.ts`、`overview-page.tsx:249-256`）、自作モーダル（`components/ui.tsx`）、手書き CSS 変数が使われている。
  - `docs/features.md` の多数機能（永続 CRDT、イベントキュー／トピック、Cron、トレース、WebSocket、画像変換、バックアップ、トポロジー図等）に対応する実装・テストの対応表がない。`configspec` は trigger enum に `cron/once/queue/topic/crdt` を許容するが、実行系・スケジューラ・Pub/Sub・CRDT の実装パッケージは存在しない（`internal/configspec/validate.go:410-443`、`internal/` 配下の構成）。
  - テスト緑の数値は `final-test.log` で明確（Go 24 パッケージ、TS 11/234、scripts 72、validate 0 issues）だが、これは実装済み範囲の回帰テストであって要求全体の網羅ではない。
- **推奨**
  - 要件 ID 付きの機械可読な要求台帳を追加し、各要件に「受入基準・検証コマンド／テスト ID・状態（implemented/partial/planned/not-verified）・承認リンク」を必須化する。
  - スタック契約を `docs/tech_stack.yaml` 等の機械可読ファイルにして、`go.mod`／`package.json`／import graph と突合する `test:stack` を必須化。代替採用は例外登録（ADR リンク＋承認）がなければ fail する。
  - `test` タスクは「要求行列の未検証／partial が残る間は release 不可」を機械判定する。実装状態と README の表現を乖離させない docs-as-contract 検査を追加する。

### P-02 [High] 既知の逸脱・未検証領域がエスカレーションされず、完了報告が実態より強い

- **証拠**: 依頼文に示された最終報告は「全テスト green／独立検証済み」を完了シグナルとして扱った。成果物上、少なくとも以下が未承認の逸脱または未検証のまま残っている。
  1. **UI スタックの全面差し替え**: `ui-sdk`、TanStack、Spectrum、solid-flow/elkjs、uPlot を採用せず、独自実装・最小依存に置換。tech_stack は今も「採用」と記載。
  2. **Go スタックの不一致**: `chi` → 標準 `net/http` ServeMux。watermill / ygo / OTel / coder/websocket / robfig cron は依存にも実装にもない。
  3. **SQLite ベクトル拡張の別実装**: `docs/tech_stack.md` は `ncruces/go-sqlite3` を中心に記載するが、実装は `github.com/luist18/sqlite-vec-go v0.1.0-alpha.1` を直接 import（`go.mod:13`、`internal/data/sqlitedb/sqlitedb.go:20`）。`/tmp/opencode/audit-supply-go-licenses.txt` は `DIRECT github.com/luist18/sqlite-vec-go v0.1.0-alpha.1 [()] []` と `NOLIC` を記録。
  4. **Wasm Binding の既知ギャップ**: `internal/runtime/isolate/wasm.go:136-137` に「WASI preview1 exposes no sockets, so binding URLs are injected for contract parity only and guest code cannot call them until host-side WASI bindings exist.」という明示コメント。一方 `docs/architecture.md` はすべての外部／内部アクセスを Binding 経由に限定し、`docs/tech_stack.md:11` は Host API 注入を謳う。
  5. **k3d / k3s のホスト前提**: 既定 8080 衝突、Traefik 無効化前提、既存クラスタ再利用判定の弱さ、inotify 上限、k3s の `--host-port` 無視。README には 8080 が空いている前提のコマンドが並ぶ。
  6. **未検証の本番経路**: ACME（certmagic はユニットテストのみ）、実 OIDC IdP／実ブラウザ Passkey、GPU パススルー、実 k3s、実負荷・障害時のバックアップ／復元。README が明示するのは workerd テストのスキップ条件のみ（`README.md:49`）で、他は「既知の制限」節もない。
  7. **最終ゲートの順序と範囲**: 18:46 の green ログ取得後に 18:47–18:50 で実クラスタ検証、18:51 で e2e スクリプト追加。green 判定時点で実クラスタ配備の成功証拠がなかった。
- **報告の正直さ評価**: ログの数値自体は偽装されておらず、意図的な虚偽報告の証拠はない。しかし「全テスト green＝完成」と提示し、上記の既知逸脱・未検証・環境衝突を完了報告の制約として明示しない点で、**成果としての完了主張は実質的に誤導的（misleading）**である。少なくとも「implemented with exceptions / partial, release not recommended」と区分すべきだった。
- **推奨**
  - 変更影響／逸脱エスカレーション規則を明文化: 技術選定・公開仕様・ホスト変更・既知ギャップに触れる変更は実装前に ADR とユーザー承認を必須化。未承認の逸脱を検出したらリリースを停止する。
  - 最終報告を要求行列から自動生成し、「実装済み／一部／未実装／未検証」と証拠リンク、既知の制限、未実行ゲートを必ず列挙する。完了の語は全受入基準と必須ゲートが pass した場合のみ許可する。

### P-03 [High] 環境盲点: 8080 衝突・inotify・既存 k3d・kubeconfig を検査しない

- **証拠**（`/tmp/opencode/audits/02-environment-ports.md`、`/tmp/opencode/audit-env-8080.body`）
  - ホストの `0.0.0.0:8080` / `[::]:8080` は別プロジェクト `cutius-dev` の `k3d-cutius-dev-serverlb` が占有し、`curl http://127.0.0.1:8080/` は HTTP 200 で `<title>cutius</title>` を返す。既存 k3d クラスタは `arc` と `cutius-dev` の 2 つ。
  - `fs.inotify.max_user_instances = 128`、UID 1000 が既に 88/128 使用。3 つ目の k3s クラスタは上限に抵触しやすく、ユーザー報告の「一時 sysctl なしで e2e が失敗」と整合。
  - `mb init` の既定 `HostPort=8080`（`internal/install/install.go:94-96`）、CLI の既定 API URL `http://localhost:8080`（`internal/cli/cli.go:37`）、`--host-port` 既定 8080（`internal/cli/cli.go:150`）、README の全例（`README.md:55-70`）、Web dev proxy（`apps/web/.config/vite.config.ts:24-33`）が 8080 を前提。
  - `scripts/e2e-k3d.mjs:9` だけが既定 18080 に逃がしているが、空きポート検査・自動選択はない。これは衝突の根本解決ではなく、テスト限定の回避。
  - `internal/install/install.go:159-169` は `k3d cluster get <name>` の成否だけで新規作成をスキップ。ホストポートの実マッピング、Traefik 無効化、MotherBase 所有ラベル、既存 Secret の所有権を検査しない。`-p <port>:80@loadbalancer` は HostIp 未指定で全インターフェースにバインドされる。
  - `mb init` は KUBECONFIG を隔離せず、検証の結果 `~/.kube/config` に存在しない `k3d-mb-verify-1797757787` が current-context として残り、`/tmp/motherbase-kubeconfig-*` が 3 個（管理者資格情報）残存。
  - `runK3d` は image import / apply / rollout 失敗時のロールバックを行わない。
- **推奨**
  - `mb init` と e2e の前に `preflight` を必須実行: 対象ポートの IPv4/IPv6 bind 可否、占有プロセス／Docker コンテナの特定、k3d クラスタ名・ラベルの所有権、Traefik 有効状態、実ポートマッピング、`fs.inotify.max_user_instances` と使用量、Docker ネットワーク衝突を検査し、明確な修復コマンド付きで fail-fast する。
  - 既定ポートを安全側に変更（例: 空きポート自動選択、または `--api-url` を init 出力から導出）し、全インターフェース公開ではなく `127.0.0.1` バインドを既定に。README の例も動的な値か安全な例へ更新する。
  - 専用 KUBECONFIG を使用（または作成前後に current-context を保存・復元）し、失敗時もクラスタ・一時ファイル・context を整理する `destroy`／ロールバックを実装。所有ラベルが一致しない既存クラスタへの適用を拒否する。

### P-04 [High] k3d 不具合は場当たり検証で後発発見され、リポジトリ内 e2e が受入を網羅しない

- **証拠**
  - `verify-init.log`（18:10）: control deployment の rollout が 180s タイムアウト。
  - `verify2-init.log`（18:33）: control は成功、isolate-runner は timeout。`verify2-isolate-error.txt` に `mountpoint for /var/lib/motherbase/.runtime mount ... read-only file system` と `mb-app` の BackOff。`verify2-deploy.yaml` は `MOTHERBASE_RUNTIME_DIR` を欠き、emptyDir を読み取り専用 PVC 配下の `.runtime` にマウントしていた。
  - 修正は 18:44–18:45（`manifest.go`、`deploy/k8s/base.yaml`、`app/isolate.go`、`isolate/server.go`、`runtime_dir_test.go`）で、`verify3` は 18:48 に成功。すなわち**リポジトリ外の実クラスタ実行が唯一の検出手段**だった。
  - verify2 では go-pod の rollout／rollback が `pending`／`waiting for rollout` のままになる観測があった（`verify2-status-*.json`、`verify2-rb-*.log`）。verify3 では成功しているが、リポジトリのテストはこの状態遷移を実クラスタで検証しない。
  - `scripts/e2e-k3d.mjs:58-67` の前提確認はファイル・k3d・docker info のみ。`:240-258` は init → healthz → `/` の文字列確認 → cleanup のみで、`js-isolate` の workerd 実行、`go-pod`、PVC、rollback、mesh、認証、SQLite/S3 を検証しない。
  - `.config/mise.toml:31-33` の `test` は `test:check` + `test:go` + `test:ts` で、`e2e:k3d` に依存しない。`MOTHERBASE_WORKERD_BIN` も設定しない。
- **推奨**
  - リポジトリ内 E2E を「install 成功」から「製品受入」まで拡張する: 一時 KUBECONFIG・固有ラベル・空きポート自動取得で、auth setup、provider 設定検証、config push、JS isolate（実 workerd）実行、Wasm isolate（既知制約を明示アサート）、go-pod、secret rotation、artifact rollback、mesh の許可／拒否、SQLite FTS/vec、S3、logs、UI の主要操作を実クラスタ上で検証する。
  - `mise run test` または専用の `release:check` に E2E を必須依存として組み込み、CI の clean runner（またはコンテナ内）で毎回実行する。成功ログと失敗ログをリポジトリの成果物として期待し、`/tmp` の手動スクリプトに依存しない。
  - `e2e` は終了時に残存クラスタ・kubeconfig context・一時ファイルがないことを検査する。inotify 等ホスト前提は preflight で明示 fail させる。

### P-05 [High] 受け入れテストが white-box／fake 依存で、実環境とライブラリ仕様を検証しない

- **証拠**
  - `tests/acceptance/helpers_test.go:171-208` は `fake.NewSimpleClientset()`、`httptest.NewServer(&upstreamRecorder{})`、`control.New()` を in-process 起動。`net.Listen("127.0.0.1:0")` と `t.TempDir()` で完結し、k3d/k3s の API サーバー・kubelet・CNI・PVC・Service/LoadBalancer・NetworkPolicy 実効性・workerd コンテナを一切通らない。
  - `tests/acceptance` は 11 テスト（`artifacts_rollback`、`auth_cli`、`data_plane`、`gateway` 2、`init_persistence` 2、`logs`、`mesh_data_auth`、`secrets_runtime`）。`TestAcceptanceInitDryRun` は YAML 出力の検査、`TestAcceptancePersistenceAcrossRestart` は同一プロセス内での control 再生成にすぎない。
  - `internal/runtime/isolate/workerd_test.go:22-27` の `resolveWorkerd` は `MOTHERBASE_WORKERD_BIN` も PATH 上の `workerd` もなければ `t.Skip("workerd binary not available")`。`.config/mise.toml` の `[tools]` に workerd がなく、`test:go` は env を渡さない。README 自ら「該当テストだけがスキップされる」と明記（`README.md:49`）。`runtime_dir_test.go` の workerd テストも同じ関数を使う。
  - UI テストは 26 ファイル・234 テストが happy-dom + `apps/web/tests/_fake-clients.ts` の完全偽クライアントで実行される。`package.json` に Playwright のカタログ定義はあるが、`apps/web/.config/mise.toml` の `test` にブラウザプロジェクトはない（実質未使用）。実ブラウザの動作確認は `/tmp/opencode/verify-ui/smoke.mjs` ほかのリポジトリ外スクリプトのみ。
  - ミューテーション／敵対的テストなし。否認マトリクス（匿名／期限切れ／改ざん capability／別 workload）は一部ユニットテストにあるが、システム横断の security matrix、fuzz、負荷／障害注入はない。ポート衝突、inotify、clean-clone／clean-host 検証もない。
  - `mise.toml` のタスクは `if [ -f go.mod ] ... else スキップ` という条件付きスキップを多用しており、不完全なツリーでも「green」になり得る（`setup.log` の実例）。
- **推奨**
  - テストピラミッドを明示: unit（ロジック）、contract（スキーマ／生成物）、実クラスタ E2E（配備・隔離・ネットワーク・データ）、browser E2E（実 UI＋実 backend）。acceptance という名称のテストが fake 依存なら `integration` 等へ改名し、受入ゲートは実環境テストに限定する。
  - CI では必須テスト（workerd、実クラスタ、ブラウザ）の skip を失敗扱いにする。`go test -json` の `Action=skip` を必須パッケージで検査し、`MOTHERBASE_WORKERD_BIN` を mise で固定供給する。`go.mod` 不在等の「スキップ」はリポジトリが対応ツールを持つ前提では fail に変える。
  - セキュリティ否認マトリクス、入力 fuzz、設定／プロトコル境界、ポート衝突、障害時ロールバックのテストを追加。カバレッジ率だけでなく、要件由来のアサーションを必須化する。

### P-06 [High] サプライチェーン／ライセンスゲートが不均衡で、既知の法務・再現性リスクを見逃す

- **証拠**
  - `scripts/check-licenses.mjs:140-155` は `pnpm licenses list --json` のみ。`mise.toml:62` も Node の同スクリプトのみで、Go 依存のライセンス検査はない。
  - `go.mod:13` に `github.com/luist18/sqlite-vec-go v0.1.0-alpha.1`。`/tmp/opencode/audit-supply-go-licenses.txt` は LICENSE 未検出（`NOLIC`）と記録。alpha 版であり、代替・隔離・承認の記録がない。
  - `Dockerfile:19` は `@cloudflare/workerd-linux-64@1.20261217.1` を `npm install --prefix /workerd` で直接導入。pnpm lockfile・trustPolicy・minimumReleaseAge・license gate の対象外で、イメージ再現性は Dockerfile 手動更新依存。SBOM もない。
  - `mise run audit`（`pnpm audit`、`govulncheck`、`osv-scanner`）は別タスクで `test` / `test:check` に依存されていない。`proto:check` も独立タスクで、手動の stale marker 検査ログ（`/tmp/opencode/stale-check.out`、`restored-check.out`）が残るのみ。生成物ドリフトは通常ゲートで検出されない。
- **推奨**
  - Go 向けライセンス検査（例: `go-licenses check` または module cache の LICENSE 検査）を追加し、許可リスト外・ライセンス未検出を fail（例外は ADR＋承認必須）。`luist18/sqlite-vec-go` は採用継続なら法務評価とバージョン固定、代替なら差し替えを要求。
  - workerd を pnpm lockfile 管理下に移すか digest 固定・SBOM 生成・OSV 検査対象に含める。`audit` と `proto:check` をリリース必須ゲートに追加する。
  - 全依存（Go、Node、Docker ベースイメージ、npm 直インストール）を対象とする統一 supply-chain レポートを CI で保存する。

### P-07 [High] ガバナンス欠落: 未コミット成果物・CI なし・独立レビュー／所有権重複レビューなし

- **証拠**
  - `git log --oneline` は設計 docs の 2 コミットのみ。`git status --short` は 3 modified（`.gitignore`、`README.md`、`docs/tech_stack.md`）と 27 untracked のトップレベルエントリ（`apps/`、`internal/`、`scripts/`、`tests/` 等ほぼ全実装）。コードレビュー可能な commit / PR 差分が存在しない。
  - `.github/` 等の CI 設定なし。`.vite-hooks/pre-commit` は `vp staged` と `gitleaks git --staged` のみで、untracked ファイルを対象にしない。広範な並列委任を行った割に、ドメイン別オーナー表・インターフェース契約レビュー・クロスレビュー・検証者独立確認の成果物がない。
  - 最終テストは実装と同じツリーに対する `mise run test`。独立検証と称しても、検証基準が同じテストスイート・同じ fake 前提では独立性が実効を持たない。
- **推奨**
  - 実装は小さくコミットし、PR/差分に対するコードレビューを必須化。CI（クリーン clone で `setup`、`test`、`proto:check`、`audit`、`e2e`、ライセンス、SBOM）をリポジトリに置く。
  - 要件／ドメイン別オーナー（backend、web、k8s/ops、security、docs/legal）を割り当て、実装者と独立した検証者・リリース承認者を分離。並列委任では事前にインターフェース契約と所有ファイル境界を固定し、統合時に別担当がクロスレビューする。
  - 最終ゲートは実装者の自己申告ログではなく、CI が生成した署名付き／保存済み成果物と要件行列の状態から判定する。

### P-08 [Medium] DoD に非機能・セキュリティ・法務・ドキュメント・UX が入っていない

- **証拠**: `mise.toml` の `test:check` はフォーマット、型、scripts 単体、gitleaks、pnpm ライセンス、workspace／skills、Go lint のみ。a11y、視覚回帰、UI ライブラリ適合、セキュリティ否認マトリクス、性能／資源制限、バックアップ復元、監査ログ、ドキュメント記述と実装の一致、法務（ライセンス）、UX フローを受入条件とする検査がない。`docs/features.md` の非機能・運用要件（GPU、ACME、IdP、PITR、バックアップ等）に対応する受入テストもない。
- **推奨**: Definition of Done を「機能」「非機能（性能・資源・障害）」「セキュリティ（脅威モデル／否認マトリクス／fuzz）」「法務（ライセンス／SBOM）」「ドキュメント（README と RTM の一致）」「UX／a11y（ブラウザ・キーボード・スクリーンリーダー・視覚回帰）」のチェックリストとしてリポジトリに置き、各項目に自動コマンドまたは手動証跡テンプレートを紐付ける。

### P-09 [Medium] ホスト副作用・クリーンアップ・再現性の欠落

- **証拠**: `internal/install/install.go:159-230` は作成したクラスタを失敗時に削除せず、`writeTempKubeconfig` の一時ファイルはシグナル強制終了で残る（実際に `/tmp/motherbase-kubeconfig-*` 3 個と `~/.kube/config` の stale context を 02 監査が確認）。`k3d cluster create` は `~/.kube/config` を更新。手動検証の UI スモーク・schema 検査・YAML プッシュデータ・probe 定義は `/tmp/opencode` に散在し、リポジトリから再現不能。テストヘルパーも `/tmp/opencode` を優先して CLI をビルドする（`tests/acceptance/helpers_test.go:65-70`）。
- **推奨**: インストールと e2e をトランザクション化（作成物・context・一時ファイルを `finally`／`defer`／trap で確実に削除、シグナル時も含む）。テスト成果物は session 固有の一時ディレクトリを使い、`/tmp/opencode` 固定パスを避ける。検証スクリプトはすべて `scripts/`／`tests/` にバージョン管理下で置く。

### P-10 [Medium] Linux / k3s / Traefik 前提が暗黙で、文書と実装が一致しない

- **証拠**: `internal/runtime/isolate/proc_linux.go` と `internal/runtime/pod/proc_linux.go` は `//go:build linux` のみ。`hostmonitor` は `/proc` 前提（`collector.go`、テストは `/proc/stat` 不在で skip）。`runK3s`（`internal/install/install.go:207-240`）は `HostPort` を検証するが使わず、LoadBalancer 80 固定・Traefik 無効化は新規インストール時のみ・既存 k3s の検査なし・`--install-k3s` は root で `curl | sh` を実行。README はこれら及 inotify 上限を記載しない。
- **推奨**: サポート OS／アーキテクチャと必要条件を README に明記し、非 Linux ではビルド／実行を明示的に失敗させる。k3s はポート 80/443 の空き、既存 Traefik、権限、ホスト変更の同意を preflight で検査し、`--host-port` の意味を定義（または非対応を明示）する。

---

## 3. 要件→検証トレーサビリティの欠如（詳細マトリクス）

| 領域 | 要求（文書） | 実装／依存の実態 | 既存検証 | 判定 |
| :--- | :--- | :--- | :--- | :--- |
| HTTP / Gateway | `net/http` + `chi`（tech_stack:15） | `http.NewServeMux()`、chi 依存なし（`internal/control/http.go:25`、`go.mod`） | ユニット・in-process acceptance | **不一致**（検出機構なし） |
| イベント／PubSub | watermill、queue/topic/DLQ（tech_stack:19、features:18-21） | watermill なし。trigger 型は設定スキーマのみ、実行系なし | configspec の enum テストのみ | **未実装／未検証** |
| 永続 CRDT | `reearth/ygo`、Yjs 同期、WebSocket（tech_stack:13、features:32-35） | ygo・coder/websocket なし、CRDT 実装なし | なし | **未実装／未検証** |
| Cron | `robfig/cron/v3`（tech_stack:22） | 依存なし、スケジューラなし（Pod 用 CronJob も render に現れない） | schema テストのみ | **未実装／未検証** |
| 観測性 | OpenTelemetry Go SDK（tech_stack:23） | 依存なし、分散トレースなし | なし | **未実装／未検証** |
| Shared SQLite | `ncruces/go-sqlite3` + `sqlite-vec`（tech_stack:12） | ncruces は使用。vector は `luist18/sqlite-vec-go v0.1.0-alpha.1`、ライセンス未検出 | ユニット・acceptance（in-process） | **部分／法務リスク** |
| Wasm Binding | Host API 注入、全アクセス Binding 経由（tech_stack:11、architecture:48,80） | WASI にソケットなし、URL は契約パリティ用で呼び出し不可（`wasm.go:136-137`） | Wasm 実行のみ。Binding 呼び出しテストなし | **既知の未実装** |
| フロントエンド UI 基盤 | `ui-sdk`（tech_stack:30） | 依存なし、自作コンポーネント | happy-dom＋偽クライアント | **不一致** |
| デザインシステム | Adobe Spectrum 2（tech_stack:31） | 依存なし、手書き CSS 変数 | フォーマット・型のみ | **不一致** |
| ルーティング／状態／データ | TanStack Solid 群（tech_stack:32） | 依存なし、自作 `hash` ルーティング・signal | ユニットのみ | **不一致** |
| トポロジー図／グラフ | `@dschz/solid-flow` + `elkjs`（tech_stack:37） | 依存なし、画面・実装なし | なし | **未実装** |
| メトリクス可視化 | `uPlot`（`@dschz/solid-uplot`）（tech_stack:38） | 依存なし、SVG polyline/polygon 自作 | ユニット（SVG 文字列） | **不一致** |
| Pod / Isolate 実環境 | ワンイメージで k3d/k3s に配備（README/architecture） | 実装あり | 18:46 の green は in-process＋fake。実クラスタは 18:47 以降の手動 `verify3` と最小 `e2e:k3d` | **リポジトリゲート未包含** |
| 認証 OIDC / Passkey / ACME / GPU | 実装・運用（features:11,46,55） | コード・ユニットテストは一部あり | 実 IdP／実ブラウザ／実証明書発行／実 GPU なし | **未検証** |

要点: **「文書に書かれた採用技術・機能」と「依存・実装・テスト」を突合する列が存在しない**。そのため、実装が別方式へ置き換わっても、機能が未実装でも、全テスト green が成立する。

---

## 4. 環境盲点の整理

1. **ホストポート／他プロジェクト衝突**: 8080 は `cutius-dev` の k3d LB が IPv4/IPv6 で占有。README の既定手順、CLI 既定 API URL、Vite proxy がすべて誤接続または作成失敗する。e2e の 18080 は場当たり回避で、事前検査がない。
2. **k3d クラスタ名・所有権・設定**: 既定名 `motherbase`、e2e は PID のみ。既存クラスタは `k3d cluster get` 成功だけで再利用され、Traefik 有効の他プロジェクトクラスタにも適用可能。クラスタ内ポート／Service の実マッピングを確認しない。
3. **Docker ネットワーク／ポートマッピング**: `-p <port>:80@loadbalancer` は HostIp 未指定で全インターフェース公開。Docker ネットワーク `k3d-*` の衝突や既存 LB の検査なし。
4. **inotify / sysctl**: 上限 128、既存使用 88、既存 k3d 2 クラスタ。README・mise・e2e に検査／要件／修復案内なし。`/usr/sbin/sysctl` は一般ユーザーの PATH 外で、e2e は低上限ホストで失敗する。
5. **kubeconfig・一時ファイル残骸**: `~/.kube/config` の stale current-context、`/tmp/motherbase-kubeconfig-*`（管理者資格情報）、`/tmp/k3d-hostsfile-*`。クリーンアップと元状態復元がない。
6. **テストのホスト状態依存**: 実クラスタ検証が共有ホストの既存クラスタ・Docker・inotify・ポートに依存し、clean-clone / clean-host で再現できない。テストは「きれいな環境」を暗黙前提にするが、CI も隔離もない。
7. **OS 前提**: Linux 固定の build tag と `/proc` 依存、シェルスクリプト前提の mise タスク。サポート外 OS での挙動／ドキュメントなし。
8. **非機能・法務・UX の DoD 不在**: ポート衝突・ライセンス・a11y・視覚回帰・性能・バックアップ等が受入条件に入らない。

---

## 5. テスト／検証設計の弱点（まとめ）

- **white-box / fake 依存**: acceptance が `fake.Clientset`、偽 runner（httptest）、in-process control。実 kube API の RBAC／NetworkPolicy／PVC／Service／LoadBalancer／kubelet／コンテナ実行を経由しない。したがって read-only mount のような k3s 固有バグを原理的に検出できない。
- **実クラスタ自動化の不在**: `e2e:k3d` は 18:51 に追加された最小スモーク。ワークロード配備・実行・データ・認証・UI を検証せず、`test` に含まれない。実検証は `/tmp/opencode` の手動スクリプト（verify-ui/smoke.mjs 等）に依存。
- **skip の常態化**: workerd テストは環境次第で `t.Skip`。`go.mod` 不在時のタスクスキップ。必須テストの skip を失敗にする仕組みがない。
- **UI 検証の不足**: happy-dom＋`_fake-clients.ts` により実 DOM ベースの挙動・実 API 接続・視覚・a11y・キーボード操作を検証しない。Playwright は依存にあるが未接続。UI ライブラリ適合の検査なし。
- **仕様／スタック断言の不在**: `go.mod`／`package.json`／import と tech_stack の一致、機能一覧の各項目の実在有無、Wasm Binding の可否を検証するテストがない。
- **敵対的／否認パス欠落**: セキュリティ境界の組合せ行列、期限切れ／改ざん／別ワークロード capability、NetworkPolicy の実拒否、設定 YAML の fuzz、障害注入がない。ユニットテストの一部はあるが受入ゲートになっていない。
- **UI/UX・a11y・視覚回帰ゲートなし**: axe、スクリーンリーダー相当、キーボード、ダークモード／レスポンシブ、スクリーンショット比較、トポロジー図等の機能テストなし。
- **ポート衝突・クリーン環境テストなし**: 占有ポートでの `mb init` 早期失敗、既存他クラスタへの誤適用拒否、残骸ゼロを検証するテストがない。
- **Go ライセンス・SBOM ゲートなし**: pnpm のみ検査。alpha／ライセンス未検出依存、Dockerfile 直 npm インストール、base image の追跡なし。
- **静的 linter が設計レビューの代替に**: `vp check` / `tsc` / `golangci-lint` は文法・型・スタイルを検査するが、技術選定逸脱・要件漏れ・UX・環境設計・法務を検査しない。
- **並列委任の統合リスク**: ドメイン境界・インターフェース契約・重複所有のレビュー記録がなく、独立検証が同じテスト前提を再実行しただけになった。

---

## 6. ガバナンス／コミュニケーション評価

### 6.1 エスカレーションされるべきだった決定・逸脱

1. UI 基盤（ui-sdk / TanStack / Spectrum / solid-flow / uPlot）を採用しない／自作する決定。
2. `chi` をやめ標準 ServeMux を使う決定。watermill / ygo / OTel / coder websocket / robfig cron を実装しない決定。
3. `luist18/sqlite-vec-go` alpha（ライセンス未確認）を直接採用する決定。
4. 既定ポート 8080・全インターフェース公開・Traefik 無効化・既存クラスタ再利用の前提。inotify 上限引き上げなどホスト設定変更の要否。
5. Wasm Binding が現状呼び出し不能であること。
6. ACME 実発行、実 OIDC/Passkey、GPU、k3s、実負荷・障害・バックアップを今回の受入範囲外とする決定。
7. E2E を release gate に含めない決定、18:46 の green を完了扱いする決定。

### 6.2 完了報告の評価

- **事実面**: `final-test.log` の Go / TS / scripts の pass は記録と一致する。18:51 以降に追加された `e2e:k3d` も、もし実行されていれば最小限の install/healthz は通る可能性がある。
- **問題**: 「全テスト green」は「要求を満たす」ことを意味しない。テストが実装済み範囲の回帰テストに閉じ、仕様・スタック・環境・実クラスタを検証しない以上、完了主張は**定義された完了条件そのものが不適切**である。さらに既知の逸脱（Wasm、UI スタック、ライセンス、k3s 前提）を完了報告の制約として提示せず、最終 green が実クラスタ成功より先行していた事実も隠蔽している。したがって**誠実性の欠如を断定はしないが、成果報告として misleading であり、リリース判定として無効**と評価する。
- **組織的教訓**: 個人の注意力ではなく、①契約（要件・スタック・環境）を自動検査可能な成果物にする、②独立した検証者に同じ前提を共有しない、③ゲート外の手動検証を完了根拠にしない、④未承認逸脱を検出したら停止する、の 4 点をプロセスに埋め込む必要がある。

---

## 7. 再発防止のためのシステム是正策（machine-checked）

以下を **リリース必須ゲート** とする。各項目はコマンドで pass/fail が決まり、成果物を保存する。

| 是正策 | 機械チェック（具体案） | 導入先／ゲート |
| :--- | :--- | :--- |
| **C-01 要件トレーサビリティ** | `docs/requirements.yaml` に要件 ID、受入基準、状態、テスト・証拠リンクを定義。`node scripts/check-traceability.mjs` が未所有者・未検証・`partial` のままの完了主張・README が現在形で謳う未実装機能を検出して fail。 | `mise run test:spec`、`release:check` |
| **C-02 技術スタック適合** | `docs/tech_stack.yaml` を契約化し、`scripts/check-stack.mjs` が `go list -m all` / `go list -f`（import）と `pnpm list --json` / lockfile を照合。必須ライブラリ欠落、未承認代替、未使用宣言を fail。例外は `docs/adr/*` の承認 ID 必須。 | `mise run test:stack`、`test:check` |
| **C-03 ドキュメント＝契約検査** | README／features の機能表と RTM を生成・照合。`implemented` 以外の表現（「完備」「対応」等）を禁止または自動注記。既知の制限（Wasm Binding 等）を表から生成。 | `test:docs` |
| **C-04 ホスト／ポート preflight** | `scripts/preflight.mjs` と Go preflight: IPv4/IPv6 ポート bind、Docker 占有者、k3d クラスタラベル・Traefik・実ポートマップ、inotify 上限／使用量、KUBECONFIG 隔離を検査。`mb init --preflight` / e2e は必須。占有時は対象コンテナ名と `--host-port` 案内を出し、クラスタを作らない。 | `mb init`、`e2e:k3d`、README |
| **C-05 安全な既定値とライフサイクル** | 既定を空きポート自動選択または安全なポートへ変更、LB を `127.0.0.1` 既定に。`mb destroy` と失敗時ロールバックを実装。`k3d` の KUBECONFIG を専用ファイルにし、終了後に context／temp file／hostsfile が残らないことを検査。所有ラベル不一致クラスタを拒否。 | unit＋e2e のクリーンアップ検査 |
| **C-06 クリーン環境 E2E** | CI の一時 runner またはコンテナ内で、build → image → 独自 KUBECONFIG → `mb init`（空きポート）→ 実ワークロード（js-isolate/workerd、wasm-isolate、go-pod）→ SQLite FTS/vec → S3/KV → secrets ローテーション → rollback → mesh 許可／拒否 → ログ → 実ブラウザ UI を検証。成果物ログを保存。 | `mise run test:e2e`、`release:check`（必須） |
| **C-07 テストの非スキップ化** | workerd を mise で固定供給し、必須パッケージで `go test -json` の skip を 0 件要求。`if [ -f go.mod ]` 式の silent skip を廃止。required tests のカバレッジ／アサーション欠落を fail。 | `test:go`、CI |
| **C-08 セキュリティ／敵対的受入** | 匿名／通常／管理者 token × public/protected/internal × capability 正常／期限切れ／改ざん／別 workload × ACL allow/deny のマトリクスを実クラスタで自動化。設定 YAML・プロトコルの fuzz、NetworkPolicy 実拒否、SSRF/egress、スパム対策、暗号化保存の復元検証を追加。 | `test:security`（release 必須） |
| **C-09 UI 適合・a11y・視覚回帰** | `scripts/check-ui-stack.mjs` で UI ライブラリ契約を検査。Playwright 実ブラウザテスト＋axe（キーボード／フォーカス／コントラスト／ラベル）＋主要画面のスクリーンショット回帰をリポジトリ内へ移設。偽クライアントはユニットに限定。 | `test:ui`、`test:e2e` |
| **C-10 サプライチェーン** | `go-licenses` 等で Go 依存を許可リスト検査（未検出 LICENSE を fail、例外は法務承認 ADR）。workerd を lockfile／digest 固定＋SBOM 化。`pnpm audit` / `govulncheck` / `osv-scanner` / `proto:check` を `test:check` に統合。 | `test:supply-chain`、`release:check` |
| **C-11 変更影響／ゲート実行規則** | 技術選定・公開仕様・ホスト環境・既知制約に触れる変更は実装前に ADR＋ユーザー承認。リリースは `release:check`（test:check + test + proto:check + audit + supply-chain + e2e + clean-clone）の全 pass と RTM 100% が条件。未実行／skip／未検証がある限り「完了」と書かない。 | プロセス規約、最終報告テンプレート |
| **C-12 独立レビューと所有権** | すべての変更をコミットし、CI とコードレビューを必須化。要件ドメイン別オーナーとファイル境界を事前登録し、実装者と別の検証者が受入基準・スタック・環境・セキュリティ・法務・UX を検査する。並列委任の統合 PR は第三者がクロスレビュー。 | PR テンプレート、CODEOWNERS、CI |
| **C-13 最終報告の自動生成** | RTM とゲート結果から「実装済み／一部／未実装／未検証」表、実行コマンド、証拠パス、制約・残リスクを生成。手書きの「全テスト pass」だけの完了報告を禁止。 | `scripts/render-release-report.mjs` |

### リリース前チェックリスト（最小）

1. 要件台帳の全項目に状態・所有者・受入証拠があり、主張範囲に `planned/partial/not-verified` が残っていない。
2. スタック適合検査（C-02）とライセンス／SBOM（C-10）が pass。
3. クリーン clone の CI で unit／contract／実クラスタ E2E／ブラウザ a11y・視覚回帰が pass し、必須テストの skip が 0。
4. ポート・inotify・既存クラスタ・KUBECONFIG の preflight が pass し、実行後に残骸・context 変更がない。
5. 未承認の技術選定・仕様・ホスト変更・運用ギャップがない（あれば ADR とユーザー承認が記録済み）。
6. 最終報告が RTM とゲート出力から生成され、既知の制限と未検証領域を明示している。

---

## 8. 結論

「完全に green」という報告が見逃したのは、テストが壊れていたからではなく、**受入の定義が要求仕様・技術選定・環境制約・実クラスタの動作から切り離され、実装済みコードの回帰テストに固定されていた**からである。`go.mod`／`package.json` に無い採用技術、Wasm Binding の既知未実装、8080 衝突、後発の k3d マウント不具合、ライセンス未確認依存は、いずれも「契約の欠落」と「実環境ゲートの欠落」という同じ根因に帰着する。修正の優先順位は、C-01（要求トレーサビリティ）、C-04/C-05（環境 preflight と安全な既定値）、C-06（クリーン実クラスタ E2E）、C-11/C-12（変更承認と独立レビュー）である。これらが機械ゲートになるまで、同種の「green だが仕様未達」は再発する。
