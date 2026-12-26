# MotherBase クリーンクローン再現性・プラットフォーム移植性・環境前提 監査報告（#16）

- 監査日: 2026-12-20
- 対象リポジトリー: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 対象リビジョン: `HEAD = 151d162`（`docs: 設定例を TOML から YAML に変換`）および未コミット作業ツリー
- 監査観点: クリーンクローン再現性、プラットフォーム移植性、環境前提、Docker／ビルド／テスト要件
- 制約遵守: 元リポジトリーは読み取り専用のまま扱いました。コミット、修正、フォーマット修正、`k3d` クラスター作成、E2E、元リポジトリーへのインストールは行っていません。検証は `/tmp/opencode/audit-clean-*` の複製でのみ実施しました。

## 1. 判定サマリー

| ID | 重要度 | 区分 | 見出し |
| --- | --- | --- | --- |
| R1 | **S1（高）** | 確認済み失敗 | 作業ツリーの大半が未コミットで、現状の `git clone` ではビルドできない |
| R2 | **S1（高）** | 確認済み失敗 | `@motherbase/api` の `dist` が未生成のまま `mise run setup` 後に `test`／`check`／`dev`／`build:web` が失敗し、README クイックスタート順序も成立しない |
| R3 | **S1（高）** | 確認済み失敗 | README「起動と CLI」の `mise run build:image` → `./dist/mb` が `dist/mb` 未生成で失敗する |
| R4 | **S2（中）** | 確認済み失敗 | Dockerfile が `linux/arm64` 非対応（`workerd-linux-64` 固定） |
| R5 | **S2（中）** | 確認済み失敗 | クリーンコピー初回の mise 信頼設定と `GOTMPDIR=.tmp/go` の先行作成要求 |
| R6 | **S2（中）** | 確認済み失敗／前提不足 | README の前提条件にない `gcc`（race）・`git`・POSIX `sh`／coreutils・`curl`・ネットワークが必要 |
| R7 | **S2（中）** | 確認済み失敗／移植性 | Go サーバーコードが Linux 専用ビルドタグ・`/proc`・`syscall` に依存し、macOS／Windows で `go build ./...` が失敗する。`.gitattributes` もない |
| R8 | **S2（中）** | 確認済みリスク／一部失敗 | Docker ビルドコンテキストに `.env` が入る、レイヤーキャッシュが非効率、ベースイメージ／apt／npm がダイジェスト固定でない、ローカルと Docker のバイナリーが `.gitkeep` と VCS 情報で一致しない、イメージが 659 MB |
| R9 | **S2（中）** | 確認済み失敗 | `build:web` の `emptyOutDir: false` により失敗時に部分成果物が残り、成功後も古いハッシュ資産が残って Go バイナリーに埋め込まれる |
| R10 | **S2（中）** | 確認済みリスク | オフライン不可の依存と、破壊的な `proto:generate`、`test` に含まれない `proto:check`、失敗を隠すスキル復元と検証対象ゼロ |
| R11 | **S2（中）** | 確定したコード上の前提 | k3d／k3s 実行環境の前提（Docker 権限、k3s でイメージ未ロード＋`IfNotPresent`、StorageClass `local-path`／`motherbase-fast`、固定ポート、E2E の前提確認不足） |
| R12 | **S3（低）** | 確認済み前提 | 読み取り専用 rootfs での `/tmp`・`HOME` 依存、`isolate-runner` の `runtime-dir` 前提、TMPDIR 未設定 |
| R13 | **S3（低）** | リスク | 短い実時間タイムアウトに依存するテスト、`workerd` テストの既定スキップ、`gitleaks git` の非 git アーカイブ時の空振り |
| R14 | **S3（低）** | 軽微 | 実行ビット欠けのスクリプト、未使用ツール `shellcheck`、`.gitattributes` 不在、ローカルビルドの `vcs=git` 埋め込み |
| R15 | **S3（低）** | リスク | `localhost` と `127.0.0.1` の混在による IPv6 優先環境での接続先ずれの可能性 |

## 2. 検証環境と方法

### 2.1 ホスト環境

- OS: Debian GNU/Linux 13（trixie）、`Linux 6.12.121+deb13-amd64 x86_64`
- Docker: `29.10.1`（`docker info` 到達可能、Buildx `v0.39.1`、QEMU/binfmt の arm64 エミュレーションなし）
- mise: `2026.11.14 linux-x64`
- 導入済みツール（`.config/mise.toml` の固定版）: `go 1.27.5`、`node 24.24.0`、`pnpm 12.29.0`、`jq 1.8.2`、`gitleaks 8.30.1`、`golangci-lint 2.15.0`、`govulncheck 1.10.0`、`osv-scanner 2.7.1`、`shellcheck 0.12.0`、`k3d 5.9.0`、`kubectl 1.37.3`
- ホストには `gcc` が存在し、ネットワーク（npm、Go proxy、GitHub、buf.build、Docker Hub）に到達可能でした。
- 指示により `k3d` クラスター作成、`mise run e2e:k3d`、`mb init` の実インストールは実行していません。`mise run audit` も未実行です（ネットワーク性と時間の都合）。

### 2.2 クリーンコピーの作り方

`git ls-files -z --cached --others --exclude-standard` で追跡ファイルと「無視されていない未追跡ファイル」だけを列挙し、`tar` で `/tmp/opencode/audit-clean-*` に展開しました。展開ファイル数は 338 ファイル（追跡 7 ファイル＋未追跡かつ非無視 331 ファイル）です。

- `audit-clean-1`: 意図したスナップショットを `git init`／`git add -A`／`git commit` したコピー。主に no-build 失敗、ビルド後テスト、クロスコンパイル、proto:check、TZ 検証に使用。
- `audit-clean-2b`: `.git` なしのコピー。`.gitkeep` のみでの `go:embed` コンパイルと、`.tmp/go` 未作成時の Go 実行失敗の確認に使用。
- `audit-clean-3`: `.git` なしのコピー。README クイックスタートの `setup → test → check`、ビルド後成果物、`gitleaks git` の空振り確認に使用。
- `audit-clean-4`／`audit-clean-5`: 追加の mise 信頼・dev サーバー確認用。
- `audit-clean-docker`: `.git`・`node_modules`・`dist` なしのコピーに検証用のダミー `.env` を置いた Docker ビルド用コンテキスト。`docker build`（linux/amd64）および `--platform linux/arm64` 失敗確認に使用。
- pnpm はコピー先が `/tmp`（tmpfs）だったため、ホームのストアではなく `/tmp/.pnpm-store/v11` を使う警告が出ました。これはコピー先ファイルシステムの違いによるもので、リポジトリー自体の問題ではありません。

### 2.3 実行結果マトリクス

| 手順 | 結果 | 要点 |
| --- | --- | --- |
| `mise install`（クリーンコピー、グローバル mise キャッシュ共有） | 成功 | 11 ツールすべて already installed。`mise ls-remote` で全固定版が取得可能なことを確認（`govulncheck`／`osv-scanner` 含む）。完全な空 `MISE_DATA_DIR` からの実ダウンロードは未実施 |
| `mise run setup`（クリーンコピー） | 成功（初回 1 分 43 秒、2 回目 1 分 18 秒） | `go mod download`、`pnpm install --frozen-lockfile`（241 パッケージ、lockfile 整合、supply-chain policy 通過）、skills 4 件を GitHub から復元 |
| `mise run test:check`（setup 直後、ビルド前） | **失敗** | `vp check` が 978 エラー、`TS2307 Cannot find module '@motherbase/api'`。ログ: `/tmp/opencode/audit-testcheck-nobuild.log` |
| `pnpm exec tsc -b`（ビルド前） | **失敗** | `apps/web/src/*.ts` 等で `TS2307` 多数。ログ: `/tmp/opencode/audit-tscb-nobuild.log` |
| `mise run test:ts`（ビルド前） | **失敗** | `apps/web` の 17 テストファイルが `Failed to resolve import "@motherbase/api"`（9 ファイル・107 テストは成功）。ログ: `/tmp/opencode/audit-testts-nobuild.log` |
| `mise run build:web`（ビルド前） | **失敗** | Rolldown が `@motherbase/api` を解決できず。同時に部分成果物（`internal/webui/dist/index.html` と assets）を生成。ログ: `/tmp/opencode/audit-buildweb-nobuild.log` |
| `mise run check`（setup 直後、ビルド前） | **失敗** | `vp check --fix` が同じ 978 エラー。ログ: `/tmp/opencode/audit-clean3-check.log` |
| `mise run dev`（ビルド前） | 起動はするが**機能不全** | HTTP 200 の HTML は返るが、依存スキャン失敗と `@motherbase/api` 解決エラーのオーバーレイ。`/src/client.client.ts` 取得でエラー HTML |
| `mise run build`（setup 後） | **成功**（ウォーム時約 2.5 秒） | API dist → Web UI → Go バイナリの順で生成。ログ: `/tmp/opencode/audit-build.log` |
| `mise run test:check`（ビルド後） | 成功（約 6.5 秒） | `vp check`、`tsc -b`、スクリプトテスト 77 件、gitleaks、ライセンス、workspace、スキル、Go lint すべて成功 |
| `mise run test:ts`（ビルド後） | 成功（約 6 秒） | `@motherbase/api` 11 テスト、`@motherbase/web` 26 ファイル 234 テスト |
| `mise run test:go`（ビルド後、`-race`） | 成功（約 28 秒） | 全パッケージ・受け入れテスト成功。`workerd` は PATH にないため該当テストはスキップ |
| `mise run test:coverage` | 成功 | Statements 98.73%、Branches 89.06% など。ログ: `/tmp/opencode/audit-testcoverage.log` |
| `mise run proto:check` | 成功（ネットワーク必要） | buf 形式・lint・生成物 diff 一致。ログ: `/tmp/opencode/audit-protocheck.log` |
| `mise run check`（ビルド後） | 成功 | ただし本タスクは修復系（`--fix`）であり検証専用ではありません |
| `mise run build:image` 相当の `docker build`（linux/amd64、クリーンコンテキスト） | **成功** | `.git` なし、node_modules／dist なしでビルド成功。最終イメージ 659,496,843 バイト、コンテキスト 2.92 MB |
| `docker buildx build --platform linux/arm64 --target workerd` | **失敗** | `[workerd 2/2] RUN npm install ... workerd-linux-64 ...: exec /bin/sh: exec format error`（この環境に arm64 binfmt なし。加えてパッケージ自体が x64 固定） |
| `.gitkeep` のみ存在する状態の `go build ./cmd/motherbase`／`go test ./internal/webui` | **成功** | `all:dist` は隠しファイル `.gitkeep` をマッチするためコンパイル成立。Web UI 未ビルド時は 503 を返すテストも成功 |
| `GOOS=darwin`／`windows` での `go build ./...` | **失敗** | 詳細は R7。`cmd/mb` 単体は linux/amd64、linux/arm64、darwin/arm64、windows/amd64 すべて成功 |
| `TZ=Pacific/Kiritimati` での Go サブセット＋全 TS テスト | 成功 | タイムゾーン起因の失敗なし |
| `mise run build:image` 後に `./dist/mb` を直接実行する README 手順 | **失敗** | クリーンコピーの setup 後は `dist/` 自体が存在せず、`dist/mb` は実行できません |

## 3. 所見詳細（重要度・根拠ファイル行・再現・修正案）

### R1【S1・確認済み失敗】作業ツリーの大半が未コミットで、クリーンクローンが成立しない

- 根拠: `git status --porcelain=v1`、`git ls-files`。
- 事実:
  - 追跡ファイルは 7 ファイルのみ（`.gitignore`、`AGENTS.md`、`README.md`、`docs/*.md`）。
  - 未追跡かつ非無視ファイルは 331 ファイル（`.config/`、`Dockerfile`、`.dockerignore`、`apps/`、`packages/`、`cmd/`、`internal/`、`scripts/`、`proto/`、`gen/`、`tests/`、`go.mod`／`go.sum`、`pnpm-lock.yaml`、`pnpm-workspace.yaml`、`package.json` など実装のすべて）。
  - `.gitignore`、`README.md`、`docs/tech_stack.md` は変更済み（`M`）だが未コミット。
- 再現:
  ```sh
  cd /home/taikun/Documents/GitHub/tai-kun/motherbase
  git ls-files | wc -l                      # 7
  git ls-files --others --exclude-standard | wc -l  # 331
  git status --short | head
  git clone <repo> /tmp/clean-clone && ls -la /tmp/clean-clone
  ```
  `git clone` した場合、コード・設定・スクリプト・Dockerfile が一切存在しません。
- 影響: 新規開発者・CI・リリースのクリーンクローン再現性が根本的に成立しません。監査用のクリーンコピーも「追跡＋非無視未追跡」を tar で疑似スナップショット化して検証しました。
- 修正案: 実装一式と `.gitignore`／README／docs の変更をコミットしてください。`internal/webui/dist/.gitkeep` と `gen/`、`packages/api/src/gen/` は追跡対象に含め、`dist/`、`node_modules/`、`coverage/`、`.tmp/`、`.agents/`、`.agents` 配下、`*.tsbuildinfo` は除外したままにします。コミット前に `git status --short` が空であることを確認するチェックもあります。

### R2【S1・確認済み失敗】`@motherbase/api` のビルド順依存と README クイックスタートの破綻

- 根拠:
  - `packages/api/package.json:7-12`（`exports` の `types` と `default` が `./dist/index.d.ts`／`./dist/index.js` を指す）
  - `apps/web/package.json:12-22`（`"@motherbase/api": "workspace:*"` 依存）
  - `.config/mise.toml:21-28`（`setup` は Go／pnpm／skills のみで API build なし）
  - `.config/mise.toml:54-68`（`test:check` に API build なし）
  - `.config/mise.toml:110-112`（`build` は API build → web → go の順）
  - `.config/mise.toml:114-116`（`build:web` は web build のみ）
  - `.config/mise.toml:134-136`（`dev` は API build なし）
  - `README.md:36-41`（`mise install` → `mise run setup` → `mise run test` → `mise run check` の順。`build` が含まれない）
- 再現（クリーンコピーで `mise install` → `mise run setup` 後、`build` を実行せずに）:
  ```sh
  mise run test        # test:check が先に失敗し、test:go／test:ts まで到達しない
  mise run check       # 失敗
  mise run build:web   # 失敗
  mise run test:ts     # apps/web の 17 ファイル失敗
  pnpm exec tsc -b     # TS2307 多数
  mise run dev         # 起動するが @motherbase/api 未解決のエラー HTML
  ```
- 確認されたエラー（抜粋）:
  - `pnpm exec vp check`: `pass: All 142 files are correctly formatted` の後に `error: Lint or type issues found`、`x typescript(TS2307): Cannot find module '@motherbase/api' or its corresponding type declarations.`（`apps/web/src/_config-diff.ts:1` ほか、合計 978 エラー、101 ファイル）
  - `pnpm exec tsc -b`: `apps/web/src/_config-diff.ts(1,35): error TS2307: Cannot find module '@motherbase/api'...`
  - `mise run test:ts`: `FAIL tests/sqlite-page.test.tsx ... Error: Failed to resolve import "@motherbase/api" ... Does the file exist?`、`Test Files 17 failed | 9 passed (26)`
  - `mise run build:web`: `Error: [vite+]: Rolldown failed to resolve import "@motherbase/api" from ".../apps/web/src/client.client.ts".`
  - `mise run dev`: `(!) Failed to run dependency scan ... @motherbase/api (imported by .../apps/web/src/_labels.ts)`
- 補足: `mise run build` は `pnpm --filter @motherbase/api run build` を最初に実行するため成功し、その後は `test:check`／`test:ts`／`test:go`／`test:coverage`／`proto:check`／`check` がすべて成功します。
- 影響: README クイックスタートの最初の「セットアップと検証」がそのままでは完走しません。CI が `setup` 後に `test:check` だけを実行する構成でも同じ失敗になります。`tsc -b` は `noEmit` 設定のため `packages/api/dist` を生成せず、解決しません。
- 修正案（いずれかまたは併用）:
  1. `setup`、`test:check`、`build:web`、`dev` の依存に API build（`pnpm --filter @motherbase/api run build`）を追加する。
  2. README のクイックスタートに `mise run build` を `setup` の直後に入れる。
  3. 開発・テスト・型チェック時は workspace のソースを解決するよう `tsconfig` の `paths` と Vite の `resolve.alias` を追加し、配布用 `exports` は `dist` のままにする。
- 注意: `test:check` の `vp check` は `vp check --fix` ではないため、元リポジトリーでは実行していません。検証はコピーのみで行いました。

### R3【S1・確認済み失敗】README「起動と CLI」の `build:image` → `./dist/mb` が成立しない

- 根拠: `README.md:53-56`、`.config/mise.toml:122-124`、`.config/mise.toml:118-120`。
- 事実: `README.md` の起動例は `mise run build:image` の直後に `./dist/mb init ...` を実行しますが、`build:image` は `docker build -t motherbase:dev .` のみで、ローカルの `dist/mb` を生成しません。クリーンコピーで `mise install` → `mise run setup` 後に `dist/` は存在せず、`test -x dist/mb` は失敗します。`./dist/mb ...` は `No such file or directory` になります。
- 再現:
  ```sh
  # クリーンコピーで
  mise install && mise run setup
  test -e dist/mb; echo $?   # 1（存在しない）
  mise run build:image       # Docker イメージのみ生成
  ./dist/mb init --runtime k3d --host-port 8080 --image motherbase:dev
  # -> bash: ./dist/mb: No such file or directory
  ```
- 修正案: README の起動手順に `mise run build` を `mise run build:image` より前に追加するか、`build:image` の説明に「`mb` を使うには別途 `mise run build` が必要」と明記してください。あるいは `mb` をコンテナ内で実行する例（`docker run ... mb`）に変更します。

### R4【S2・確認済み失敗】Dockerfile の `linux/arm64` 非対応

- 根拠: `Dockerfile:18-19`（`FROM node:24.24.0-bookworm-slim AS workerd` の後、`npm install ... @cloudflare/workerd-linux-64@1.20261217.1`）、`Dockerfile:30`（`/workerd/node_modules/@cloudflare/workerd-linux-64/bin/workerd` を固定コピー）。
- 確認事実:
  - `npm view @cloudflare/workerd-linux-64@1.20261217.1 os cpu` は `os = 'linux'`, `cpu = 'x64'`。
  - `@cloudflare/workerd-linux-arm64@1.20261217.1` は存在し `cpu = 'arm64'`。
  - `node:24.24.0-bookworm-slim` と `golang:1.27.5-bookworm` の OCI index は linux/amd64 と linux/arm64 を含みます（`docker manifest inspect` で確認）。
  - `docker buildx build --platform linux/arm64 --target workerd .` はこの環境で `[workerd 2/2] ... exec /bin/sh: exec format error` で失敗しました（arm64 binfmt/QEMU なし）。仮に arm64 ネイティブ環境でも x64 パッケージをインストール・コピーするため、`workerd` は実行できません。
- 再現:
  ```sh
  cd /tmp/opencode/audit-clean-docker
  docker buildx build --platform linux/arm64 --target workerd -t motherbase:arm64-check .
  # -> exec /bin/sh: exec format error
  npm view @cloudflare/workerd-linux-64@1.20261217.1 os cpu
  ```
- 修正案: `ARG TARGETARCH` を使い、`amd64` なら `@cloudflare/workerd-linux-64`、`arm64` なら `@cloudflare/workerd-linux-arm64` をインストールし、コピー元も `workerd-linux-${TARGETARCH/amd64/64}` のように分岐します。ビルドステージは `FROM --platform=$BUILDPLATFORM` として `GOOS=linux GOARCH=$TARGETARCH` でクロスコンパイルし、Buildx のマルチアーキビルドと CI 検証を追加してください。

### R5【S2・確認済み失敗】クリーンコピー初回の mise 信頼設定と `GOTMPDIR` の先行作成要求

- 根拠: `.config/mise.toml:17-19`（`[env] GOTMPDIR = "{{config_root}}/.tmp/go"`、`CGO_ENABLED = "0"`）、`.config/mise.toml:21-24`（`setup` の最初のコマンドで `.tmp/go` を作成）。
- 確認事実 1（信頼設定）: 新しいパスに展開した直後、`mise tasks`／`mise env` は次のエラーで失敗しました。
  ```
  mise ERROR error parsing config file: /tmp/opencode/audit-clean-1/.config/mise.toml
  mise ERROR Config files in /tmp/opencode/audit-clean-1/.config/mise.toml are not trusted.
  ```
  `mise install` を実行すると、検証した mise 2026.11.14 では設定が自動的に trusted になり、以降の `mise run ...` が動作しました。README は `mise install` を最初に実行するため通常の手順では回避できますが、次の環境では失敗します。
  - 既にツールがグローバル導入済みで `mise install` を省略し、`mise run setup`／`mise test` を直接実行する環境
  - CI で mise の信頼状態がリセットされたコンテナー／ランナー
  - `mise ls-remote` 等ではなく `mise shims` 経由で `node`／`go`／`pnpm` を呼ぶだけのジョブ（信頼されていない設定を読もうとして失敗）
- 確認事実 2（`GOTMPDIR`）: 信頼状態を付与しても、`setup` 前に `.tmp/go` が存在しないと、mise 経由の Go コマンドはすべて失敗します。
  ```sh
  cd /tmp/opencode/audit-clean-2b
  MISE_STATE_DIR=/tmp/opencode/audit-mise-state-2 mise trust
  CGO_ENABLED=0 go build ./cmd/motherbase
  # go: creating work dir: stat /tmp/opencode/audit-clean-2b/.tmp/go: no such file or directory
  ```
  `.tmp/` は `.gitignore:262` で無視されるため、クリーンクローンには存在しません。`setup` は `.tmp/go` を作成しますが、`mise run build:go`／`go test` を直接実行する場合や、ツールが `.tmp` を掃除した後は失敗します。
- 修正案:
  - README に `mise trust` を追加するか、CI で `MISE_TRUSTED_CONFIG_PATHS`／`mise trust` を設定する。あるいは `.config/mise.toml` を使う前提を明記する。
  - `GOTMPDIR` は「必ず存在するディレクトリー」である必要があるため、`[env]` で無条件に設定せず、Go タスクの `run` 内で `mkdir -p` してから設定する（例: `env = { GOTMPDIR = ... }` を各 Go タスクに移し、`mkdir -p` を先頭に付ける）。または `setup` だけでなくすべての Go タスクが `.tmp/go` を作成するようにする。

### R6【S2・確認済み失敗／前提不足】README に書かれていない開発ツールチェーン前提

- 根拠: `README.md:29-32`（前提は mise と Docker のみ）、`.config/mise.toml:4-15`（mise 管理ツール一覧）、`.config/mise.toml:41-42`（`CGO_ENABLED=1` で `go test -race`）、`.config/mise.toml:73-75`（`gofmt`、`go vet`、`golangci-lint`）、`.config/mise.toml:47`（`jq`）、`.config/mise.toml:132`（`mktemp`、`diff`、`trap`）。
- 確認事実:
  - `go test -race` は CGO を有効化します。`CC=/nonexistent-gcc` で実行すると `# runtime/cgo` → `cgo: C compiler "/nonexistent-gcc" not found` となり、全パッケージが `[build failed]` になります。mise は `gcc` を導入しません。
  - `git` は mise 管理外で、クリーンクローン、`gitleaks git`、`.vite-hooks/pre-commit` の `gitleaks git --staged`、Go の VCS 情報埋め込みに必要です。
  - POSIX シェル（`sh`／`bash`）、`mkdir`、`rm`、`mktemp`、`diff`、`printf`、`for` ループ、`sleep` などがタスクに前提されています。Windows ネイティブ環境では動きません。
  - `curl` は `mb init --runtime k3s --install-k3s` で `sh -c 'curl -sfL https://get.k3s.io | ...'` として使われます（`internal/install/install.go:212`）が、mise にも前提条件にもありません。
  - 初回セットアップには npm レジストリ、Go モジュールプロキシー、GitHub（skills 復元）などへのネットワークが必要です。
  - `kubectl` と `k3d` は mise 管理ですが、`jq` は mise 管理です。`shellcheck` は `.config/mise.toml:13` で固定されていますが、全タスク・スクリプトを検索しても `shellcheck` を呼ぶ箇所はありませんでした。
- 再現:
  ```sh
  CC=/nonexistent-gcc mise run test:go
  # # runtime/cgo
  # cgo: C compiler "/nonexistent-gcc" not found: ...
  ```
- 修正案: README の前提条件に Linux（および必要なら macOS は CLI のみ）、`gcc`／C ツールチェーン（`-race` 用）、`git`、POSIX シェルと coreutils、`curl`（k3s インストール時）、ネットワーク要件を追記してください。`gcc` がない環境向けに `test:go` の race を任意タスクに分けるか、`gcc` を mise で管理する選択肢も検討してください。未使用の `shellcheck` 固定は削除するか、シェルスクリプト検査タスクに組み込んでください。

### R7【S2・確認済み失敗／移植性】Go サーバーが Linux 専用で macOS／Windows でビルド不能、`.gitattributes` 不在

- 根拠:
  - `internal/runtime/isolate/proc_linux.go:1`（`//go:build linux`）と `internal/runtime/isolate/workerd.go:64,169,289`（`killProcessGroup`、`Setpgid`、`processGroupRSS` を無条件参照）
  - `internal/runtime/pod/proc_linux.go:1`（`//go:build linux`）と `internal/runtime/pod/run.go:226,306,317,321,395,406`（同じく Linux 専用関数と `Setpgid` を無条件参照）
  - `internal/hostmonitor/collector.go:61,95-107,312-313`（既定 `/proc`、`syscall.Statfs_t`／`syscall.Statfs`）
  - `internal/install/install.go:207-225`（k3s インストールは `sh -c curl ...`、`kubectl`、`/etc/rancher/k3s/k3s.yaml` 前提）
  - `.editorconfig` はあるが `.gitattributes` は存在しない。
- クロスコンパイル検証結果:

| 対象 | `go build ./cmd/mb` | `go build ./...` |
| --- | --- | --- |
| linux/amd64 | 成功 | 成功 |
| linux/arm64 | 成功 | 成功 |
| darwin/arm64 | 成功 | **失敗** |
| windows/amd64 | 成功 | **失敗** |

- darwin/arm64 の失敗:
  ```
  internal/runtime/isolate/workerd.go:64:6: undefined: killProcessGroup
  internal/runtime/isolate/workerd.go:289:16: undefined: processGroupRSS
  internal/runtime/pod/run.go:306:8: undefined: killProcessGroup
  internal/runtime/pod/run.go:317:8: undefined: killProcessGroup
  internal/runtime/pod/run.go:321:9: undefined: killProcessGroup
  internal/runtime/pod/run.go:395:16: undefined: processGroupRSS
  internal/runtime/pod/run.go:406:9: undefined: killProcessGroup
  ```
- windows/amd64 の追加失敗:
  ```
  internal/hostmonitor/collector.go:312:19: undefined: syscall.Statfs_t
  internal/hostmonitor/collector.go:313:20: undefined: syscall.Statfs
  internal/runtime/pod/run.go:226:41: unknown field Setpgid in struct literal of type syscall.SysProcAttr
  internal/runtime/isolate/workerd.go:169:41: unknown field Setpgid in struct literal of type syscall.SysProcAttr
  ```
- 補足:
  - `cmd/mb` は 4 ターゲットすべてでクロスコンパイルできるため、CLI 単体の移植性は良好です。しかし `go build ./...`、`go vet ./...`、`golangci-lint run`、`go test` は macOS／Windows の開発機で失敗します。macOS 上で `k3d` を使って開発するケースでも `internal/runtime` を含むサーバー側のコンパイルが通らないため、開発ドキュメント上「Linux 専用」と明記するか、非 Linux 用のスタブを用意する必要があります。
  - `internal/hostmonitor` は darwin ではコンパイルできますが、既定の `ProcRoot` が `/proc` であり、実行時に CPU／メモリー／ロードアベレージ／アップタイムの読み取りが失敗します。Windows は `Statfs` 自体が存在しません。
  - `.gitattributes` がないため、Windows の `core.autocrlf=true` 環境では LF 前提の `vp check`、`gofmt -l .`、`.vite-hooks/pre-commit`（`sh` スクリプト）などが改行コードで壊れる可能性があります。今回のリポジトリー内テキストに CRLF／BOM は 0 件でしたが、チェックアウト時の保護がありません。
- 修正案:
  - 非 Linux では `killProcessGroup`／`processGroupRSS` の代替実装（例: `proc_unix.go` で `//go:build unix && !linux`、Windows 用スタブ）を用意するか、`cmd/motherbase` を Linux 専用であると明記し、開発者向けに `GOOS=linux` のビルド／テスト手順を提供してください。
  - `hostmonitor` を `/proc` 非依存に抽象化するか、`//go:build linux` でファイルを分け、非 Linux では明示的なエラー／スキップにしてください。
  - `.gitattributes` で `* text=auto eol=lf`、スクリプト・Go・TS の `eol=lf`、バイナリー扱いを明示してください。

### R8【S2・確認済みリスク／一部失敗】Docker クリーンビルド、秘密情報のコンテキスト混入、キャッシュ、再現性、サイズ

- 根拠: `Dockerfile:1-37`、`.dockerignore:1-20`、`mise.toml:122-124`、`.gitignore`。
- 確認事実（成功面）:
  - `.git`、`node_modules`、`internal/webui/dist`、`packages/api/dist`、`dist/` を含まないクリーンコンテキストで `docker build -t motherbase:audit-clean .` が成功しました。コンテキストは 2.92 MB（`.dockerignore` 適用後）、ビルドログは `/tmp/opencode/audit-docker-build.log`。
  - `pnpm install --frozen-lockfile --ignore-scripts` はロックファイル整合と supply-chain policy を通過し、241 パッケージを導入しました。`prepare`（`vp config --no-agent`）は `--ignore-scripts` でスキップされますが、Web ビルドには不要でした。
  - Web ステージで `@motherbase/api` → `@motherbase/web` の順にビルドし、Go ステージで `COPY --from=web /src/internal/webui/dist ./internal/webui/dist` した後、`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"` が成功しました（Go ビルド約 17.5 秒）。`.git` がなくても Go ビルドは成功しました。
  - 最終イメージは `motherbase:audit-clean` として 659,496,843 バイト、`USER 1000:1000`、`WORKDIR /var/lib/motherbase`。`docker run` で `motherbase control` が起動し、`/var/lib/motherbase` に `0600` の秘密ファイルを生成しました（4 秒タイムアウトまで稼働）。`mb init --runtime k3d --dry-run` は読み取り専用 rootfs でも成功しました。
- 確認済み問題 1: `.dockerignore` に `.env*`／`.npmrc`／秘密鍵パターンがありません。検証のためダミーの `.env`（`AUDIT_SECRET_SENTINEL=not-a-real-secret`）をコンテキストに置くと、コンテキストに含まれ、`docker build --target web` のイメージ内 `/src/.env` に読める状態で残りました（`COPY . .` による）。最終イメージには残らないものの、ビルドコンテキスト送信・中間イメージ・BuildKit キャッシュに秘密情報が入ります。再現:
  ```sh
  cd /tmp/opencode/audit-clean-docker
  printf 'AUDIT_SECRET_SENTINEL=not-a-real-secret\n' > .env
  docker build --target web -t motherbase:audit-web .
  docker run --rm --entrypoint /bin/sh motherbase:audit-web -c 'cat /src/.env'
  # -> AUDIT_SECRET_SENTINEL=not-a-real-secret
  ```
- 確認済み問題 2: レイヤーキャッシュ。Web ステージは `COPY . .`（`Dockerfile:4`）の後に `pnpm install` を実行するため、ソースを 1 文字変えるだけで pnpm インストールレイヤーが無効化されます。Go ステージも `go mod download` の後に `COPY . .`（`Dockerfile:13`）があり、ソース変更で後続が無効化されます。マニフェスト類だけ先にコピーする構成にするとキャッシュ効率が改善します。
- 確認済み問題 3: 再現性・ダイジェスト固定。
  - ベースイメージは `node:24.24.0-bookworm-slim` と `golang:1.27.5-bookworm` のタグ指定で、ダイジェスト固定ではありません。ビルドログでは `node@sha256:57701ab7...`、`golang@sha256:d5451473...` に解決されましたが、将来の再ビルドで変わり得ます。
  - `apt-get install -y --no-install-recommends ca-certificates` は Debian リポジトリーの最新版に依存し、スナップショット日時固定もありません。
  - `npm install -g pnpm@12.29.0` と `@cloudflare/workerd-linux-64@1.20261217.1` はバージョン固定のみで、リポジトリー内のロックファイルや整合性ハッシュ（`integrity`）固定がありません（ネットワーク必須）。
  - ローカルビルドと Docker の Go バイナリーは一致しませんでした。
    - クリーンコピー（`.git` なし、`.gitkeep` あり）の `mise run build:go` の SHA-256: `db7b86756a02ed70d5c6a76b8699e9254a996ad4d7ede742daef19865ef3e903`（67,469,472 バイト）
    - Docker イメージ内 `/usr/local/bin/motherbase` の SHA-256: `ad5308f45944dcea6045b318ad19095e6a9bb8708b3e06391a04d647c8c15e8e`（同じ 67,469,472 バイト）
    - コピー内の `internal/webui/dist/.gitkeep` を退避して `mise run build:go` を再実行すると、SHA-256 が Docker と完全一致（`ad5308...`）しました。Docker は `.dockerignore:17` の `internal/webui/dist` 除外で `.gitkeep` をコンテキストから外し、ローカルは `emptyOutDir: false` で `.gitkeep` を残し、`//go:embed all:dist` が `.gitkeep` も埋め込むためです。
    - さらに `.git` があるコピー（`audit-clean-1`）のローカルビルドは `go version -m` に `vcs=git`、`vcs.revision`、`vcs.time` が入り、Docker（`.git` 除外）には入りません。`build:go` は `-buildvcs=false` を指定していません。
- 確認済み問題 4: イメージサイズ 659 MB。内訳は node ベース 333 MB、workerd レイヤー 155 MB、`motherbase` 67.5 MB、`mb` 14.4 MB、ca-certificates 約 10.5 MB などです。node イメージの npm／yarn／corepack は実行時に必須ではなく、workerd が単体で 155 MB を占めます。単一イメージ要件としては妥当な範囲ですが、配布サイズとキャッシュ量は大きいです。
- 確認済み問題 5: マルチアーキは R4 のとおり linux/arm64 で失敗します。ビルドステージの `RUN` を QEMU で arm64 実行する前提にもなっており、クロスコンパイル向けの `--platform=$BUILDPLATFORM` 最適化もありません。
- 修正案:
  - `.dockerignore` に `.env*`、`.npmrc`、`*.pem`、`*.key`、`.pnpm-store`、`**/.pnpm-store` を追加し、テスト・ドキュメント・`deploy`・`proto` などビルド不要ファイルも除外候補にします。`COPY . .` は必要なステージに絞ります。
  - Web ステージは `package.json`、`pnpm-lock.yaml`、`pnpm-workspace.yaml`、`packages/api/package.json`、`apps/web/package.json` を先にコピーして `pnpm install` し、その後にソースと `.config` をコピーします。Go ステージも `go.mod`／`go.sum` のダウンロードを分離したうえで、ソースコピーの順序を見直します。
  - ベースイメージを `@sha256:...` で固定し、可能なら `apt` の Debian snapshot 固定、workerd パッケージをロックファイル化（または Docker 用の固定 `package.json`＋`package-lock.json` を置く）を検討します。
  - `.gitkeep` の扱いをローカルと Docker で揃える（Docker でも `.gitkeep` を生成／コピーする、またはローカルでもビルド前に `.gitkeep` を退避・再生成する、あるいは `embed` 対象を別ディレクトリーにする）か、ローカルと Docker でバイナリーハッシュ一致を要求しない方針を明記します。前者の場合は `-buildvcs=false` または `-ldflags` で VCS 情報を制御します。
  - イメージ削減は、node ベースを維持しつつ npm／yarn／corepack の削除、workerd の圧縮・別レイヤー化などを検討します（ただし Node 実行 workloads 用に node 本体は必要です）。

### R9【S2・確認済み失敗】`emptyOutDir: false` による部分成果物・古い資産の残留と Go バイナリーへの混入

- 根拠: `apps/web/.config/vite.config.ts:19-22`（`outDir: "../../internal/webui/dist"`、`emptyOutDir: false`）、`internal/webui/webui.go:12-15`（`//go:embed all:dist`）。
- 確認事実:
  - ビルド前の `mise run build:web` が `@motherbase/api` 解決エラーで失敗したにもかかわらず、`internal/webui/dist/index.html` と `assets/*` の一部（`index-CenOVxdc.js`、`config-page-C8TGJspo.js`、`sqlite-page-DfK0zFaR.js`、`code-editor-BRKLNOCC.js` など）が書き出されました。
  - その後、`mise run build` が成功しても、`emptyOutDir: false` のため古いハッシュのファイルが残り、`assets/` に新旧の JS が混在しました（`index-DKvW0KxH.js` と `index-CenOVxdc.js`、`code-editor-NXjshRc8.js` と `code-editor-BRKLNOCC.js` など）。
  - その状態で Go バイナリーをビルドすると、古い資産も `embed` されて `dist/motherbase` が 67,469,472 バイトから 68,124,832 バイトに増加しました（R8 の SHA 不一致のもう一つの原因）。古いファイルは Web UI からも配信され得ますし、ビルド履歴によってバイナリーが変わるため再現性を損ないます。
- 再現:
  ```sh
  cd /tmp/opencode/audit-clean-3
  mise run build:web        # API 未ビルドで失敗、しかし dist に部分出力
  find internal/webui/dist -type f -printf '%P %s\n' | sort
  mise run build            # 成功後も旧ハッシュの assets が残る
  find internal/webui/dist/assets -type f | sort
  ```
- 修正案: `emptyOutDir: true` にして `.gitkeep` を消さないよう、`build` 後に `.gitkeep` を再作成する、またはビルド出力先を `internal/webui/dist` としつつ `.gitkeep` を保持する専用プラグイン／スクリプトを追加してください。`internal/webui/dist` を完全に一時ディレクトリーにビルドしてから `dist` に原子的に差し替え、`.gitkeep` を再配置するのが確実です。さらに `build:web` が API ビルドに依存するようにし、失敗時に部分成果物を残さないようにします。

### R10【S2・確認済みリスク】ネットワーク依存、破壊的な Protobuf 生成、検査網羅の欠落、スキル復元の失敗隠蔽

- 根拠:
  - `.config/mise.toml:21-28`（setup の `go mod download`、`pnpm install`、`pnpm exec skills experimental_install || echo ...`）
  - `.config/mise.toml:25`、`.config/mise.toml:27`
  - `.config/mise.toml:126-128`（`proto:generate` が `rm -rf gen/go packages/api/src/gen` の後に `buf generate`）
  - `.config/mise.toml:54-68`（`test:check` に `proto:check` がない）
  - `buf.gen.yaml:3,7`（`remote: buf.build/...`）
  - `scripts/check-skills.mjs:49-54`（`root/skills` のみを探索）
  - `.gitignore:261-267`（`.agents/` が無視される）
- 確認事実:
  - 初回 setup は npm（241 パッケージ、ダウンロード 147）、Go モジュール、GitHub の skills 4 件に依存し、約 1 分 40 秒かかりました。ネットワークなしではクリーンクローンからの setup は成立しません。
  - `proto:check` は `buf.build` のリモートプラグインとローカル `protoc-gen-es` を使い、ネットワークありで成功しました（ログ: `/tmp/opencode/audit-protocheck.log`）。しかし `mise run test`／`test:check` には含まれないため、生成コードのドリフトは通常テストでは検出されません。
  - `proto:generate` は生成前に既存の `gen/go` と `packages/api/src/gen` を `rm -rf` します。`buf generate` がネットワーク障害などで失敗すると、コミット対象の生成コードが消えた状態になり、復旧には再生成が必要です。
  - setup のスキル復元は `|| echo "スキルの復元に失敗しました。ローカルコピー済みの .agents/skills を使用します。"` で失敗を握り潰し、終了コード 0 になります。しかし `.agents/` は `.gitignore` 対象でクリーンクローンには存在せず、「ローカルコピー済み」の前提は成り立ちません。
  - `check-skills.mjs` は `skills/` ディレクトリーのみを探索しますが、リポジトリーに `skills/` は存在しないため、実際には常に「検証対象のスキルはありません。」となります。復元された `.agents/skills` は検証されません。
  - `gitleaks git` は `.git` がないソースアーカイブで実行すると `fatal: not a git repository` をエラーログに出しますが、終了コード 0・0 commits scanned で終わります。tarball 配布時の `test:check` は履歴スキャンが空振りし、`gitleaks dir` のみになります。
- 修正案:
  - README に「初回 setup と proto 系・audit・e2e・k3d はネットワーク必須、いったん setup 完了後の通常 build／test はローカル実行可能」と明記し、オフライン開発者向けに pnpm ストア／Go モジュールキャッシュ／Docker ベースイメージの事前取得手順を追加してください。
  - `proto:check` を `test:check` または CI の必須ジョブに追加してください（ただしリモートプラグイン取得のネットワーク要件は明記）。`proto:generate` は一時ディレクトリーに生成して成功後に原子的に差し替えるようにし、失敗時に既存生成コードを破壊しないようにしてください。
  - skills 復元の失敗は警告に留めるか、必須にするかを明確にし、メッセージを実態に合わせます。検証対象を `skills/` ではなく `.agents/skills` にするか、`skills/` を廃止して `skills-lock.json` の検証に一本化してください。

### R11【S2・確定したコード上の前提】k3d／k3s 実行環境の前提と未検証事項

- 根拠: `scripts/e2e-k3d.mjs:9,58-67,196-258`、`internal/install/install.go:155-239`、`internal/install/manifest.go:201-213,305-320`、`internal/runtime/k8s/render.go:34-35,540-549`、`internal/control/control.go:72-73`、`deploy/k8s/base.yaml:113-126,179-180`。
- 確認した前提とリスク:
  1. **Docker 権限・rootless**: `verifyPrerequisites()` は `k3d --version` と `docker info` の成功しか確認しません（`e2e-k3d.mjs:58-67`）。k3d のノードコンテナーは cgroup、iptables／nftables、特権コンテナー相当の機能に依存します。rootless Docker や cgroup v1／制限環境での動作可否は検証されず、失敗は後段の `k3d cluster create` まで表面化しません。README の前提は「Docker が必要」のみです。
  2. **k3s ランタイムでイメージがロードされない**: `runK3d` は `k3d image import` を実行します（`install.go:170-173`）が、`runK3s` には同等の処理がありません。マニフェストは `image: motherbase:dev`、`imagePullPolicy: IfNotPresent`（`manifest.go:318-320`、`deploy/k8s/base.yaml:179-180`）です。ローカルで `docker build` しただけのイメージを `mb init --runtime k3s` で使うと、k3s の containerd にイメージが存在せず、Docker Hub 等から `motherbase:dev` を pull しようとして失敗します。`k3s ctr images import` やレジストリーミラー、または `imagePullPolicy`／イメージ指定の明確な手順が必要です。
  3. **固定ポート**: control `:8080`（`internal/app/control.go:31`）、isolate `:8082`（`internal/app/isolate.go:21`）、Service 80、k3d のホストポート既定 8080（`install.go:163`）、E2E 既定 18080（`e2e-k3d.mjs:9`）、Web dev プロキシー `http://localhost:8080`（`apps/web/.config/vite.config.ts:23-33`）。ポート衝突時の自動回避はありません（E2E のみ `MOTHERBASE_E2E_PORT` で変更可能）。また `mb init` が既存 k3d クラスター名を見つけた場合、`k3d cluster get` 成功で再利用するため、既存クラスターのポートマッピングが `--host-port` と一致していなくてもそのまま進み、URL／ヘルスチェックが失敗します。
  4. **StorageClass 前提**: コントロール用 PVC は `storageClassName` 未指定でクラスター既定に依存し（`manifest.go:201-213`、`deploy/k8s/base.yaml:113-126`）、ワークロードの `standard` は `local-path`、`fast` は `motherbase-fast` を明示します（`render.go:34-35,540-549`）。インストーラーも `deploy/k8s/base.yaml` も `motherbase-fast` を作成しません。`fast` ティアを使うと StorageClass 不在で PVC が Pending になります。`control.Options` には `StandardStorageClass`／`FastStorageClass` がありますが（`internal/control/control.go:72-73`）、`ParseControlOptions` のフラグ・環境変数には公開されておらず、クラスター側の名前を CLI から変更できません。
  5. **k3s インストールの前提**: `--install-k3s` は `sh -c 'curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC="--disable=traefik" sh -'` で root／systemd 環境を前提にします（`install.go:208-214`）。kubeconfig 既定は `/etc/rancher/k3s/k3s.yaml`（`install.go:219-225`）。Linux 以外や root なしコンテナーでは実行できません。
  6. **E2E の前提と後始末**: `e2e-k3d.mjs` は `dist/mb`／`dist/motherbase` の存在、k3d、Docker、既定ポート 18080 の空き、Docker Hub からの k3s イメージ取得、`motherbase:dev` の事前ビルド（`mise.toml:138-141` の依存で保証）を前提にします。クラスター名は `motherbase-e2e-<PID>` で、通常終了・SIGINT・SIGTERM では `finally`／シグナルハンドラーで削除します（`e2e-k3d.mjs:196-258`）が、SIGKILL やホスト異常終了では孤児クラスターが残り、次回別 PID 名で作成されるため自動掃除されません。`k3s` のサービスロードバランサー（ポート 80）や `local-path` プロビジョナーも k3s 既定機能に依存します。
  7. **inotify／sysctl／カーネル前提**: リポジトリー内に inotify 上限や `fs.inotify.*`、`vm.*`、cgroup 設定の確認・設定はありません。k3d／k3s や client-go の watch、コンテナーの多数起動はホストの inotify／cgroup／netfilter 設定に依存しますが、ドキュメント・プリフライトチェックはありません。
- 修正案:
  - README に Linux、Docker の実行方式（rootless の制約）、必要ポート、カーネル／cgroup／iptables、inotify 上限、k3s 用イメージロード手順、StorageClass 要件を追記してください。
  - `runK3s` にイメージの存在確認・インポート手順（またはレジストリー指定）を追加し、`imagePullPolicy` を用途に応じて見直してください。
  - `StandardStorageClass`／`FastStorageClass` を control のフラグ／環境変数（またはインストールオプション）で設定可能にし、`motherbase-fast` を用意するマニフェスト例または既定値のフォールバックを追加してください。
  - E2E に `docker info` だけでなく k3d 用の前提確認（例: Docker の cgroup／権限、ポート利用可否）と、古い `motherbase-e2e-*` クラスターの清掃／警告を追加してください。

### R12【S3・確認済み前提】読み取り専用 rootfs、`/tmp`、`HOME`、`runtime-dir`、TMPDIR

- 根拠: `Dockerfile:21-37`、`internal/runtime/pod/run.go:130-138`（`os.MkdirTemp("", "motherbase-artifact-*")`）、`internal/install/install.go:242-262`（`os.CreateTemp("", "motherbase-kubeconfig-*")`）、`internal/app/isolate.go:80-85`（`MOTHERBASE_RUNTIME_DIR` 既定は空）、`internal/runtime/isolate/server.go:31`（`RuntimeDir` 既定は `<DataDir>/.runtime`）。
- 確認事実:
  - 最終イメージで `docker run` すると、UID 1000 で動作し、ランタイムが `HOME=/home/node` を解決しました（Dockerfile の `ENV` には `HOME` はありません）。通常の writable rootfs では `/home/node` と `/tmp` は書き込み可能で、`motherbase control` が起動しました。
  - `docker run --read-only ...` では `/tmp` が書き込み不可（`touch /tmp/a` → `Read-only file system`）でした。非 OCI ワークロードの `pod-wrapper` は `os.MkdirTemp("", ...)` でステージング一時ディレクトリーを作るため、`readOnlyRootFilesystem: true` かつ `/tmp` の tmpfs／emptyDir なしではジョブ実行が失敗します。`mb init` の一時 kubeconfig も `/tmp` を使います。子プロセス（Node など）へは `HOME`／`TMPDIR` をホスト環境から渡すため、読み取り専用 rootfs では `HOME=/home/node` も書き込み不可です。
  - 既定の Kubernetes マニフェストは `readOnlyRootFilesystem` を設定しておらず、`renderSecurityContext` はワークロード側で明示的に `ReadOnlyRootFilesystem = false` にします（`render.go:428-429`）。そのため現状の既定構成では動作しますが、セキュリティー強化で読み取り専用 rootfs を有効にすると上記の tmpfs マウントが必要です。
  - `isolate-runner` は `MOTHERBASE_RUNTIME_DIR` が未指定だと `DataDir/.runtime` を使います。k8s マニフェストは data を `readOnly: true` でマウントし、`/var/lib/motherbase-runtime` の emptyDir を別途指定しています（`manifest.go`／`deploy/k8s/base.yaml`）。単独実行時に `--runtime-dir`／環境変数を忘れると、読み取り専用データディレクトリー上で失敗します。
- 修正案: 読み取り専用 rootfs をサポートするなら `/tmp` の emptyDir／tmpfs と `TMPDIR`、`HOME` の書き込み先（例: emptyDir を割り当てて `HOME=/tmp`）を Docker ドキュメントと K8s マニフェストに追加してください。`isolate-runner` の `runtime-dir` 要件を README に明記し、起動時に書き込み可能性を検証して分かりやすいエラーを出してください。

### R13【S3・リスク】テスト決定性・`workerd` 検証・`gitleaks git` の空振り

- 確認済みの成功:
  - `mise run test:go`（`-race -count=1`）は約 28 秒ですべて成功し、`internal/runtime/isolate` 20.5 秒、`internal/runtime/pod` 9.1 秒、`tests/acceptance` 7.4 秒でした。
  - `TZ=Pacific/Kiritimati` で `internal/configspec`、`control`、`gateway`、`hostmonitor`、`cli`、`install`、`runtime/k8s` と全 TS テスト（234＋11）が成功しました。`apps/web/tests/format.test.ts:136` と `apps/web/src/_format.ts:105-112` はローカル日時で生成・整形しており、タイムゾーン差による不整合は確認されませんでした。
  - リポジトリー内テキストに CRLF／BOM は 0 件でした。
  - `.vite-hooks/pre-commit` は 0775 で、`setup` 後に `.vite-hooks/_/pre-commit` が生成されました（git がある場合）。
- リスク:
  - 実時間依存の短いタイムアウト: `internal/runtime/isolate/server_test.go:362` は 80 ms のデッドラインで `DeadlineExceeded` を期待、`internal/runtime/pod/main_test.go:76-81` は 1 秒スリープ、`internal/data/kv/kv_test.go:579-581` は 1 秒デッドラインのポーリング、`internal/gateway/proxy_test.go:376` は 3 秒の接続デッドライン、`tests/acceptance` は 5〜60 秒のタイムアウトを使用します。今回は成功しましたが、負荷の高い CI ではフレークの余地があります。
  - `workerd` を使う `internal/runtime/isolate` の統合テストは `MOTHERBASE_WORKERD_BIN` か PATH 上の `workerd` がないとスキップされます（README 記載、`workerd_test.go`）。通常の `mise run test` では `workerd` 実行経路が検証されず、Docker イメージ内だけに同梱されます。Docker イメージのスモークテストで `workerd --version` とisolate テストを行うと安心です。
  - `gitleaks git` は `.git` のない tarball 展開先でエラーログを出すものの終了コード 0・0 commits scanned になるため、履歴スキャンが無言で空振りします（`mise run test:check` の一部）。

### R14【S3・軽微】ファイルパーミッション・生成物とコミット対象・未使用ツール

- ファイルモード（クリーンスナップショット）:
  - `.vite-hooks/pre-commit` は 0775、`scripts/check-licenses.mjs`／`check-skills.mjs`／`check-vitest-consistency.mjs`／`check-workspaces.mjs`／`sort-workspaces.mjs` は 0775。
  - `scripts/e2e-k3d.mjs` と `scripts/postprocess-generated-ts.mjs` は shebang `#!/usr/bin/env node` を持つのに 0664 で、直接実行は Permission denied になります。タスクからは `node ...` で呼ぶため実害はありませんが、README にない直接実行例では困ります。実行ビットを付けるか shebang を外すのが一貫します。
  - `.vite-hooks/_` は `.gitignore:264` で無視される生成物で、`vp config --no-agent` により生成されます。git のないコピーでは `setup` が `.git can't be found` と警告しますがインストール自体は成功しました。
- 生成物とコミット対象:
  - `gen/go/**` と `packages/api/src/gen/**` は buf 設定（リモートプラグインはバージョン固定、`buf.gen.yaml:3,7`、ローカル `protoc-gen-es` はカタログ固定）で生成されるコミット対象です。`.gitignore` には含まれず、クリーンコピーにも入りました。`proto:check` は一致を確認しました。
  - `packages/api/dist/**`、`internal/webui/dist/*`（`.gitkeep` を除く）、`dist/`、`coverage/`、`*.tsbuildinfo`、`.tmp/`、`.agents/`、`.vite-hooks/_/`、`.history/` は正しく無視されていました。`git check-ignore -v internal/webui/dist/.gitkeep` は `!internal/webui/dist/.gitkeep` にマッチし、無視されません。
  - ただし `.gitignore` の変更自体が未コミットです（R1）。
- `.gitignore` と `.dockerignore` の非対称: `.env` は `.gitignore:151` で無視されますが `.dockerignore` には含まれません（R8）。`.history/` は両方で除外、`.agents` は両方で除外されています。
- 未使用ツール: `shellcheck = "0.12.0"` は `.config/mise.toml:13` のみで、タスクやスクリプトから呼ばれていません。
- 修正案: 実行ビットを整理し、`.gitignore` 変更をコミットし、`.dockerignore` の秘密情報パターンを補強し、`shellcheck` を使うか削除してください。

### R15【S3・リスク】IPv6 優先環境での `localhost` と `127.0.0.1` の混在

- 根拠: `internal/install/install.go:201`（表示 URL は `http://localhost:<port>`）、`internal/install/manifest.go:305-314`（k3d は `http://localhost:<port>`、k3s は `http://localhost`）、`scripts/e2e-k3d.mjs:144-175`（ポーリング URL は `http://localhost:${port}`）、`internal/install/install.go:163`（k3d のポート公開 `-p "<port>:80@loadbalancer"`）。一方、内部プロキシーやテストは `127.0.0.1`／`httptest` を使います。
- リスク: `/etc/hosts` やリゾルバーで `localhost` が `::1` を優先する環境では、k3d のポート公開（IPv4 のみ）や `http://localhost` への Node の `fetch`／ブラウザー接続が `::1` に向かって失敗する可能性があります。今回の環境では確認できず、テストは `127.0.0.1` 中心のため直接の失敗はありません。
- 修正案: インストーラー／E2E のヘルスチェック URL は `127.0.0.1` を使うか、`localhost` の解決結果を確認して両スタックを扱ってください。`/etc/hosts` 依存を README に明記する方法もあります。

## 4. リポジトリー構成・ファイルモード・生成物の総括

- 追跡 7 ファイル／未追跡かつ非無視 331 ファイル／変更済み追跡 3 ファイルという状態で、実装の大半が未コミットです（R1）。このため「クリーンクローン」検証は追跡＋非無視未追跡をすべて含む疑似スナップショット（338 ファイル）で行いました。
- `.gitignore` は生成物除外の設計自体は妥当です。`internal/webui/dist/.gitkeep` の例外（`.gitignore:269-272`）は正しく機能し、クリーンコピーで `//go:embed all:dist` が `.gitkeep` を拾ってコンパイルできることを確認しました（`internal/webui/webui.go:14`）。`.gitkeep` が消えると `go build ./cmd/motherbase` が `pattern all:dist: no matching files found` で失敗するため、`.gitkeep` は必ず追跡してください。
- `.dockerignore` は `.git`、`node_modules`、`dist`、`coverage`、`.tmp`、`.agents`、`.history`、`internal/webui/dist` を除外し、クリーン Docker ビルドは成立しました。ただし `.env` などの秘密情報ファイルは除外されません（R8）。
- パーミッションは通常ファイルが 0664／一部スクリプトが 0775 で、setuid 等の異常はありません。`scripts/e2e-k3d.mjs` の実行ビット欠けは軽微です（R14）。
- ツール固定・ロックファイル:
  - `.config/mise.toml:4-15` の 11 ツールは実環境に導入済みで、`mise ls-remote` により go 1.27.5、node 24.24.0、pnpm 12.29.0、jq 1.8.2、gitleaks 8.30.1、golangci-lint 2.15.0、shellcheck 0.12.0、k3d 5.9.0、kubectl 1.37.3、osv-scanner 2.7.1、govulncheck 1.10.0 がすべて取得可能であることを確認しました。完全に空の `MISE_DATA_DIR` からの実インストールは未実施です（グローバルキャッシュ共有のため）。
  - `pnpm-lock.yaml`（lockfileVersion 9.0、146 KB）と `go.sum`、`skills-lock.json`、`pnpm-workspace.yaml` のカタログ固定は機能し、`pnpm install --frozen-lockfile` は成功しました。`pnpm-workspace.yaml:3-11` の `minimumReleaseAge`／`trustPolicy` はネットワーク上のメタデータ検証を伴います。
  - `package.json` に `packageManager` フィールドがなく、Corepack 経由では pnpm 版が固定されません（mise と Dockerfile で別途固定）。`engines` はありますが pnpm の版は mise 依存です。
  - Dockerfile 側はベースイメージのダイジェスト固定、apt のスナップショット固定、workerd のロックファイル／整合性固定が欠けています（R8）。`buf.gen.yaml` のリモートプラグイン版は固定されています（`buf.gen.yaml:3,7`）。
- ドキュメントと実態のギャップ:
  - README は mise と Docker だけを前提にしていますが、実際には `gcc`、`git`、POSIX シェル／coreutils、`curl`（k3s）、ネットワーク、Linux（サーバー）が必要です。
  - README のクイックスタートは `build` を含まず、`test`／`check` が API dist 未生成で失敗します（R2）。起動例も `build:image` 後に `dist/mb` を前提にしています（R3）。
  - k3d／k3s の root 権限、StorageClass、ポート、イメージロードの前提が文書化されていません（R11）。

## 5. 推奨修正の優先順位

1. **R1**: 実装・設定・テスト・生成コード・Dockerfile をすべてコミットし、クリーンクローンで検証可能な状態にする。
2. **R2/R3**: `build`（特に `@motherbase/api` のビルド）を README クイックスタートと必要なタスク（`setup`／`test:check`／`build:web`／`dev`）の依存に組み込み、README の起動例に `mise run build` を追加する。あるいは開発時はソース直接解決に切り替える。
3. **R4**: Dockerfile の workerd を `TARGETARCH` 対応にし、arm64 ビルドとクロスコンパイルを CI で検証する。
4. **R5/R6**: `mise trust`／`GOTMPDIR` のディレクトリー作成を堅牢化し、`gcc`・`git`・シェル・`curl`・ネットワークの前提を README とプリフライトに追加する。
5. **R9/R8**: Vite 出力のクリーンビルド（`.gitkeep` を壊さない方式）と `.dockerignore` の秘密情報除外、レイヤーキャッシュ改善、ベース／依存のダイジェスト固定を行う。
6. **R7/R10/R11**: 非 Linux 開発方針（Linux 専用明記またはスタブ追加）を決め、`.gitattributes` を追加する。`proto:check` の CI 組込みと、k3s のイメージロード／StorageClass／ポート前提の整備を行う。
7. **R12〜R15**: 読み取り専用 rootfs の tmpfs／TMPDIR 方針、テストのタイムアウト安定化、実行ビット・未使用ツール整理、`localhost` の IPv4 統一を実施する。

## 6. 参考ログ・成果物（すべて `/tmp/opencode` 配下）

- `/tmp/opencode/audit-clean-1/` 〜 `/tmp/opencode/audit-clean-5/`、`/tmp/opencode/audit-clean-docker/`: クリーンコピー
- `/tmp/opencode/audit-setup.log`、`audit-testcheck-nobuild.log`、`audit-tscb-nobuild.log`、`audit-testts-nobuild.log`、`audit-buildweb-nobuild.log`、`audit-build.log`、`audit-testcheck-afterbuild.log`、`audit-testts-afterbuild.log`、`audit-testgo.log`、`audit-testcoverage.log`、`audit-protocheck.log`、`audit-clean3-{install,setup,test,check}.log`、`audit-docker-build.log`、`audit-docker-webtarget.log`、`audit-docker-arm64.log` など
- `/tmp/opencode/audit-out/motherbase-docker`: Docker から取り出した Go バイナリー（ハッシュ比較用）
- `/tmp/opencode/audit-mb-data/`: Docker 内 `motherbase control` 起動確認で生成されたデータディレクトリー
