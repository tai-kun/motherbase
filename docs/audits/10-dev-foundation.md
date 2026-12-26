# 10. Dev Foundation 監査レポート

対象: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
参照: `/home/taikun/Documents/GitHub/tai-kun/ts-template`（読み取り専用）
監査日: 2026-12-20
監査観点: TypeScript / Go モノレポ基盤、mise タスク、静的検証、AGENTS.md 準拠、ts-template との差分
制約: リポジトリーは読み取り専用（ファイル変更・コミット・インストール・整形修復・e2e:k3d は未実行）。検証用の複製と mise 実験は `/tmp/opencode/audit-dx-*` のみで実施した。

---

## 0. エグゼクティブサマリ

- **現在の作業ツリーでは** `gofmt` / `go vet` / `mise run lint:go`（0 issues）、`node --test scripts/tests/*.test.mjs`（77 pass）、`check-workspaces` / `sort-workspaces` / `check-vitest-consistency` は成功する。
- ただし **クリーンクローン直後は `mise run test` が成立しない**。`packages/api/dist` が `.gitignore` 対象である一方、`apps/web` は `@motherbase/api` の `exports` が指す `dist/index.d.ts` / `dist/index.js` に依存しており、`setup` も `test:check` / `test:ts` / `dev` / `build:web` も API のビルドを依存に持たない。複製環境で `tsc -b` を実行し、`TS2307: Cannot find module '@motherbase/api'` が 57 件以上発生することを確認した。
- **README の起動手順もクリーンクローンでは壊れている**。`mise run build:image` の直後に `./dist/mb init` を実行するが、`build:image` はホスト用 `dist/mb` を生成せず、直前のクイックスタートにも `mise run build` が含まれない。さらに README の CLI 例はすべて raw の `./dist/mb` 実行で、mise タスク経由になっていない。
- **スキル復元の失敗が握り潰される**。`setup` の `skills experimental_install || echo ...` は失敗しても exit 0 で、`.agents/` は gitignore されているためクリーンクローンではスキルが存在しないままになる。しかも `test:check` が呼ぶ `check-skills.mjs` はルート `skills/` を探すだけで、このリポジトリーでは常に「検証対象のスキルはありません」で no-op になる。
- **ts-template からの検証退行**がある。`check-osv.mjs` / `update-node-version.mjs` / `update-playwright-image.mjs` が存在せず、Node.js の EOL・セキュリティパッチ監査と更新が失われた。`audit` もネットワーク依存の `osv-scanner` 直実行のみで `test:check` からも外れている。`publint` / `@arethetypeswrong/cli` は devDependencies に残るがどのタスクからも実行されない。
- **カタログと実依存が乖離している**。`apps/web/package.json` の `@connectrpc/connect` / `@connectrpc/connect-web` は `2.4.1` 固定、`pnpm-workspace.yaml` の catalog は `2.4.2`。`minimumReleaseAgeExclude` は `@connectrpc/connect@2.4.2` だけを除外しており、`check-workspaces.mjs` / `check-vitest-consistency.mjs` はこの乖離を検出できない。ロックファイルには 2.4.1 と 2.4.2 が併存する。
- **Go は Linux 専用実装がビルドタグ無しの呼び出し側と結合している**。`GOOS=darwin GOARCH=arm64 go build ./...` は `killProcessGroup` / `processGroupRSS` 未定義で失敗し、Windows では加えて `hostmonitor` の `syscall.Statfs_t` も失敗する。README は mise + Docker だけを前提条件にしており、macOS 開発が不可能であることが明示されていない。
- **Go の静的検証・テスト基盤にも穴がある**。`test:go` は `CGO_ENABLED=1` の `-race` で C コンパイラーを暗黙に要求するが mise も README も用意/言及しない。`workerd` 統合テストは binary 不在時に静かに `t.Skip` され、workerd は mise で管理されず Dockerfile 内 `npm install` のみ。Go カバレッジ・しきい値・`go mod tidy -diff` / `go mod verify` はタスクにない。`.golangci.yml` は標準 + 11 リンターで actual 0 issues だが、`gofumpt` / `goimports` / `wrapcheck` / `depguard` 等はなく、`revive` の package-comments を無効化し、テストでは `errcheck` / `gosec` / `bodyclose` / `unparam` を除外している。
- **ビルドのバージョン情報が未接続**。`internal/cli/cli.go:25-26` は `var Version = "dev"` を「overridable at link time」と説明するが、`build:go`（`.config/mise.toml:120`）も Dockerfile（`Dockerfile:15-16`）も `-ldflags="-s -w"` のみで `-X ...Version=...` を渡さない。`motherbase` バイナリー側には version コマンド自体がない。Dockerfile と mise タスクで Go ビルドコマンドが重複している。
- **ライセンス基盤が欠落**。ルートに `LICENSE` がなく、Go/TS ソースにライセンスヘッダーもない。`check-licenses.mjs` は `pnpm licenses list` による JS 依存のみで、Go 依存のライセンス監査はない。`packages/api/package.json` は `private` でもなく `license` / `files` / `repository` もない。
- **AGENTS.md の規約は自動強制されていない**。oxlint 設定・カスタムプラグイン・scripts のどれもファイル名 kebab-case、内部 `_` prefix、runtime suffix、コメント許可リストを検査しない。Go テストには AAA 区切り以外のステップ説明コメントが 10 件以上残る。生成コード除外（`**/gen/**`）は設定にあるが AGENTS.md には記載がない。

深刻度の内訳（本レポートの判定）: High 2 件、Medium 16 件、Low 7 件。詳細は以下。

---

## 1. 実行・確認した検証と結果

読み取り専用で以下を実行した（リポジトリーのファイルは変更していない。複製検証は `/tmp/opencode/audit-dx-clean`）。

| コマンド | 結果 | 備考 |
| :--- | :--- | :--- |
| `mise tasks` | 成功 | ルート 23 タスクを列挙。workspace タスクは個別確認 |
| `mise run lint:go` | 成功（0 issues） | `gofmt -l .` 空、`go vet ./...` 成功、`golangci-lint run` 0 issues |
| `node --test scripts/tests/*.test.mjs` | 成功（77 tests / 28 suites / 0 fail） | スクリプトテストは良好 |
| `node scripts/check-workspaces.mjs` | 成功 | 現在の workspace 定義は一致 |
| `node scripts/sort-workspaces.mjs` | 成功 | 既にトポロジカル順 |
| `node scripts/check-vitest-consistency.mjs` | 成功 | catalog の `@vitest/*` は 5.1.2 一致。ただし下記の穴あり |
| `node scripts/check-skills.mjs` | 成功（no-op） | 「検証対象のスキルはありません。」 |
| `go mod tidy -diff` | 成功（差分なし） | go.mod / go.sum は整理済み。未使用 direct dep なし |
| `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./...` | **失敗** | `internal/runtime/isolate`・`internal/runtime/pod` で `undefined: killProcessGroup` / `processGroupRSS` |
| `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` | **失敗** | 上記に加え `internal/hostmonitor/collector.go:312` の `syscall.Statfs_t` / `syscall.Statfs` 未定義、`Setpgid` 未定義 |
| 複製環境 `/tmp/opencode/audit-dx-clean` で `packages/api/dist` を除去して `tsc -b` | **失敗** | `TS2307: Cannot find module '@motherbase/api'` が `apps/web/src` / `tests` で多数、`TS7006` 連鎖。`packages/api/dist` 不在のクリーンクローンを再現 |
| `pnpm exec skills experimental_install --dry-run` | 成功 | 既に 4 スキル導入済み。CLI 実装上は `install` / `experimental_install` の別名あり |
| `mise` の依存実行実験（`/tmp/opencode/audit-dx-mise`） | 確認 | `depends` は並列実行、`run` 配列は逐次実行かつ失敗時停止。`mise run` の `run` 配列に task を並べても逐次 |
| `git check-ignore -q internal/webui/dist/.gitkeep` | exit 1（無視されない） | negation は機能している |
| `git status --short` | 大半が未追跡 | 追跡済みは `.gitignore` / `AGENTS.md` / `README.md` / `docs/*` の 7 ファイルのみ。基盤ファイル 331 件が未コミット状態 |

補足: `lint:go` / `gofmt` / `go vet` は `.tmp/go` の作成やキャッシュ以外リポジトリーを変更しない。`mise run test:check` 全体は `vp check` / `tsc -b` が tsbuildinfo を書き込むため、読み取り専用制約下では実行していない。`lint:go` と scripts テスト、静的チェックの個別実行で代替した。

---

## 2. 確定所見

### High

#### H-01 クリーンクローンで TypeScript の型チェック・テスト・開発サーバーが壊れる（`@motherbase/api` の未追跡 dist 依存）

- **深刻度**: High
- **該当箇所**:
  - `packages/api/package.json:7-12`（`exports` の `types` / `default` が `./dist/index.d.ts` / `./dist/index.js`）
  - `packages/api/package.json:13-15`（`build` は `vp -C .config pack` で dist を生成）
  - `apps/web/package.json:19`（`"@motherbase/api": "workspace:*"`）
  - `apps/web/src` / `apps/web/tests` の多数（`@motherbase/api` を値・型の両方で import。例: `src/client.client.ts:2-3`, `src/app.tsx:1`, `tests/_fake-clients.ts:57-58`）
  - `.gitignore:167`（`dist`）、`.gitignore:98`（`coverage`）
  - `.config/mise.toml:21-28`（`setup` は pnpm install のみで API build なし）
  - `.config/mise.toml:44-52`（`test:ts` / `test:coverage` は各 workspace の `mise test` を呼ぶだけ）
  - `.config/mise.toml:54-68`（`test:check` は `tsc -b` を直接実行）
  - `.config/mise.toml:110-116`（`build:web` は web build のみ。`dev` は `.config/mise.toml:134-136`）
  - `.config/mise.toml:112`（`build` だけが `pnpm --filter @motherbase/api run build` を先に実行）
  - `apps/web/.config/vite.config.ts:1-36`（`@motherbase/api` の alias / source 解決なし）
  - `apps/web/tsconfig.json:1-8` / `apps/web/.config/tsconfig.base.json:1-10`（`packages/api` への project reference なし）
  - `packages/api/.config/mise.toml:1-25`（workspace に `build` mise task がない）
  - `README.md:37-41`（クイックスタートは `mise install` → `setup` → `test` → `check` の順で、`build` は含まない）
- **証拠**:
  - `packages/api/dist` は `.gitignore` の `dist` により無視される。`mise run setup` は `pnpm install --frozen-lockfile` と `go mod download` しか行わず、`packages/api` をビルドしない。
  - 複製環境で `packages/api/dist` を除いて `tsc -b --pretty false` を実行すると、`apps/web/src/_config-diff.ts(1,35): error TS2307: Cannot find module '@motherbase/api' or its corresponding type declarations.` 以下、`apps/web/src`・`apps/web/tests` に 57 件以上の TS2307 / TS7006 が発生した。
  - 現リポジトリーでコマンドが成功して見えるのは、過去に生成された ignored の `packages/api/dist` と `apps/web/coverage` が作業ツリーに残っているためである。
  - `mise run build` は `run` 配列が逐次実行されるため API → web → Go の順で動く（mise 実験で確認）が、`test:check` / `test:ts` / `test:coverage` / `dev` / `build:web` 単体は API build に依存していない。`test:ts` の apps/web テストは実行時に `@motherbase/api` を `dist/index.js` 経由で解決するため、クリーンクローンでは同じ理由で失敗する。
  - `apps/web/package.json` のテスト設定は `vite.config.ts`、root `.config/vite.config.ts:10-13,174-209` は `vite.node.config.ts` / `vite.browser.config.ts` だけを検出対象にしているため、root の `test.projects` にも apps/web が含まれない（別問題、M-06 参照）。
- **推奨**:
  1. `mise` に `build:api`（workspace でも呼べる `mise build` または root `build:api`）を追加し、`build:web` / `dev` / `test:ts` / `test:coverage` / `test:check` の依存に `build:api` を入れる（`test:check` は `vp check` / `tsc -b` の前に API build）。
  2. もしくは TypeScript project reference を `apps/web/tsconfig.json` から `packages/api/tsconfig.json` へ追加し、`tsc -b` が必ず API を先に emit する構成にする。Vite 開発には `resolve.conditions` / alias で `@motherbase/api` を `src/index.ts` に向ける「development condition」も検討する。
  3. クリーンクローンでの `mise run setup && mise run test:check && mise run test:ts` を検証するスクリプトまたは手順を追加する。README のクイックスタート順序も `mise run build` を含めるか、テストタスク側で依存を解決する形に修正する。

#### H-02 README の起動手順がクリーンクローンで成立せず、CLI 例が mise タスク経由でない

- **深刻度**: High
- **該当箇所**:
  - `README.md:37-41`（クイックスタートに `mise run build` がない）
  - `README.md:42-43`（`mise run build` の説明はあるがコマンド列には入っていない）
  - `README.md:51-56`（`mise run build:image` の直後に `./dist/mb init ...`）
  - `README.md:60-70`（CLI 操作例がすべて raw `./dist/mb`）
  - `.config/mise.toml:122-124`（`build:image` は `docker build` のみ。ホストの `dist/mb` / `dist/motherbase` は生成しない）
  - `.config/mise.toml:118-120`（`build:go` が `dist/mb` / `dist/motherbase` を生成）
  - `scripts/e2e-k3d.mjs:58-64`（`dist/mb` / `dist/motherbase` がないと `mise run build` を促して失敗）
- **証拠**:
  - クリーンクローンでは `.gitignore:167` の `dist` により `dist/mb` は存在しない。`mise run setup` → `mise run test`（H-01 で失敗）または `mise run build:image` → `./dist/mb init` のどちらも、`dist/mb` 不在のまま失敗する。
  - ユーザー指示の「ALL commands via mise tasks」に対して、README の起動・操作例はすべて raw バイナリー実行であり、`mise` のタスク/ラッパー経由になっていない。`mise run dev` は README に一切記載されていない。
  - `e2e:k3d` 自体は `depends = ["build", "build:image"]` で `build` 内の `build:go` を走らせるため `dist/mb` は生成されるが、README の手動起動手順は `build:image` のみを実行する。
- **推奨**:
  - README のクイックスタートを `mise install` → `mise run setup` → `mise run build` → `mise run test` → `mise run check` に修正する。または `build:image` の説明に「事前に `mise run build:go` が必要」と明記する。
  - CLI 例を `mise run mb -- init ...` のような mise タスク（`mb` タスクは `build:go` に依存し `exec ./dist/mb "$@"`）に統一する。`mise exec -- ./dist/mb ...` でもよいが、タスク化が要件に合う。
  - `dev` の起動方法（後述 M-11）を README に追加する。

---

### Medium

#### M-01 スキル復元失敗の握り潰しと、実態に合わない no-op のスキル検証

- **深刻度**: Medium
- **該当箇所**:
  - `.config/mise.toml:27`（`pnpm exec skills experimental_install || echo "スキルの復元に失敗しました。ローカルコピー済みの .agents/skills を使用します。"`）
  - `.gitignore:263`（`.agents/` を無視）
  - `skills-lock.json:1-33`（4 スキルのロック）
  - `scripts/check-skills.mjs:49-54`（検証対象をルート `skills/` 配下に限定）
  - `scripts/check-skills.mjs:186-227`（対象ゼロなら成功扱いで終了）
  - `.config/vite.config.ts:28`（`skills/**` を ignore）
  - `.config/mise.toml:66`（`test:check` が `check-skills.mjs` を実行）
  - `.config/mise.toml:107`（`update` が `skills update -y` を実行）
- **証拠**:
  - 実際に `node scripts/check-skills.mjs` を実行すると `検証対象のスキルはありません。` で exit 0。ルートに `skills/` ディレクトリーは存在せず、`.agents/skills` は gitignore されたローカル状態である。
  - `setup` はスキル復元コマンドの失敗を `|| echo` で吸収するため、新規環境で `.agents/skills` が空でも setup は成功する。警告文は「ローカルコピー済みの .agents/skills を使用します」としているが、`.agents/` は git 管理外なのでローカルコピーは存在しない。
  - `skills-lock.json` は追跡対象だが、`skills-lock.json` のハッシュと `.agents/skills` の内容を照合する検査はどこにもない。`check-skills.mjs` は元テンプレートの「ルート `skills/` にローカル定義したスキルを CLI でインストールできるか」を検証するスクリプトで、motherbase の「外部スキルを lock から復元する」運用には合っていない。
  - `mise.lock` 相当の frozen 保証もない。CLI には `skills install --frozen-lockfile` が存在する（`node_modules/skills` CLI の実装で確認、`experimental_install` は互換エイリアス）が、`setup` は frozen オプションなしのエイリアスを使い、失敗も隠す。
- **推奨**:
  - `setup` を `pnpm exec skills install --frozen-lockfile` に変え、`|| echo` を削除して失敗時にタスクを落とす。
  - `check-skills.mjs` をこのリポジトリー向けに書き換え、`skills-lock.json` の全エントリーが `.agents/skills/<name>/SKILL.md` に存在すること、可能なら computedHash と一致することを検証する。テンプレート由来のルート `skills/` 検証が不要ならスクリプトとテスト・ignore pattern を削除する。
  - `.agents/skills` をコミットするか、lock から復元する外部依存を明示して `setup` を必須・fail-fast にする。少なくとも `test:check` で `.agents/skills` 欠落を失敗として検出する。

#### M-02 テンプレート由来の Node バージョン監査・OSV 監査・Playwright 更新が失われている

- **深刻度**: Medium
- **該当箇所**:
  - `scripts/`（`check-osv.mjs`, `update-node-version.mjs`, `update-playwright-image.mjs`, `scripts/lib/node-version.mjs` が存在しない）
  - `.config/mise.toml:87-93`（`audit` は `pnpm audit --audit-level critical`、`govulncheck`、`osv-scanner scan source -r .` のみ）
  - `.config/mise.toml:95-108`（`update` に Node バージョン更新・Playwright 更新がない）
  - `package.json:30-32`（root `engines` は `^22.24.0 || ^24.24.0 || ^26.15.0 || >=27.0.0` だが README に Node 要件の記載なし）
  - `apps/web/package.json:30-32` / `packages/api/package.json:24-26`（`"node": ">=22.0.0"` で root のセキュリティ下限より弱い）
  - 参照テンプレート `.config/mise.toml:74-80`（`audit` に `check-osv.mjs` と `update-node-version.mjs`）、`:82-99`（`update` に `update-node-version.mjs --fix`、`update-playwright-image.mjs --fix`、`playwright install --with-deps`）、テンプレート `scripts/check-osv.mjs`, `scripts/update-node-version.mjs`
- **証拠**:
  - テンプレートの `check-osv.mjs` は `osv-scanner` の出力を重大度（既定 critical）でフィルタリングし、CI の check ジョブからも呼ばれていた。motherbase は `osv-scanner scan source -r .` を `audit` に直書きしただけで、`audit` は `test` / `test:check` のどちらからも実行されない。GitHub Actions を作らない指示自体は妥当だが、その分ローカルの既定検証に脆弱性監査が入っていない。
  - テンプレートの `update-node-version.mjs` は Node.js 公式スケジュール/パッチを参照して `.config/mise.toml`・`package.json`・README を更新・検証する。motherbase には同等機能がなく、`mise upgrade` と `ncu` 任せで Node の EOL・セキュリティパッチの検査経路がない。
  - root の `engines` はテンプレートと同じ厳しめの範囲だが、README にはテンプレートの「Node.js は 22.24.0 以上の 22 系…」に相当する説明がない。workspace の `engines` は `>=22.0.0` のままで、実際に使う 24.24.0 系のパッチ下限を表現していない。
  - `publint` / `@arethetypeswrong/cli` は root `package.json:14,25` に残るが、テンプレートの CI の package 検証ジョブ相当がなく、どの mise タスクからも呼ばれない。
- **推奨**:
  - テンプレートの `check-osv.mjs` / `update-node-version.mjs`（および必要ならローカル用の同等スクリプト）を移植し、`audit` と `update` に組み込む。CI がない前提でも `mise run audit` を明示的なリリース前チェックとして README に位置づけ、少なくとも `check-osv` は `test:check` か `test` から実行できるようにする（ネットワーク不要化は OSV のキャッシュ併用）。
  - package 検証が必要なら `mise run package:check` を追加して `publint` / `attw` を実行するか、不要なら devDependencies から削除する。`packages/api` を公開しないなら `private: true` にする。
  - workspace の `engines.node` を root と整合させ、README に Node 要件を明記する。

#### M-03 Protobuf 生成・検証タスクの破壊性と検証カバレッジ不足

- **深刻度**: Medium
- **該当箇所**:
  - `.config/mise.toml:126-128`（`proto:generate` は `rm -rf gen/go packages/api/src/gen && ... buf generate ...`）
  - `.config/mise.toml:130-132`（`proto:check` は format / lint / generate 差分のみ）
  - `.config/mise.toml:54-68`（`test:check` に `proto:check` がない）
  - `.config/mise.toml:30-33`（`test` にも `proto:check` がない）
  - `buf.yaml:1-12`（`breaking` 設定はあるが実行タスクなし）
  - `buf.gen.yaml:1-13`（remote plugin を毎回取得。バージョン固定はされているがネットワーク依存）
  - `scripts/postprocess-generated-ts.mjs:46-72`（生成後のリネーム・import 書き換え）
- **証拠**:
  - `proto:generate` は生成コマンドの成否確認前に既存の `gen/go` と `packages/api/src/gen` を削除する。remote plugin 取得失敗、buf の設定変更、`postprocess-generated-ts.mjs` 失敗時に、追跡対象の生成コードが消えた状態で作業ツリーが残る。
  - `proto:check` は一時ディレクトリーを `mktemp -d "${TMPDIR:-/tmp}/motherbase-proto-check.XXXXXX"` で作るスレッドセーフな実装になっており良い（並行実行の衝突はない）が、`test:check` / `test` から呼ばれないため、日常の検証で proto と生成物の乖離を検出できない。proto 変更だけで `mise run test` が成功し、後から `proto:check` で初めて失敗する。
  - `proto:check` は `buf breaking` を実行しないため、後方互換性のない proto 変更を検査できない。`buf.yaml` の `breaking.use: [FILE]` 設定は実質使われていない。
  - `buf generate` は remote plugin のためオフライン検証ができず、`proto:check` を `test:check` にそのまま入れるとネットワーク依存の静的検証になる。また `buf.gen.yaml` の plugin バージョンは go.mod の `google.golang.org/protobuf v1.36.12` / `connectrpc.com/connect v1.21.1` と一致しており、この点は整合している。
  - 生成 TS は `NO_CHECK_PATHS` の `**/gen/**` と `**/packages/api/src/gen/**` で lint/format 対象外。生成後ファイル名は postprocess で kebab-case（`auth-pb.ts` 等）に正規化されている。Go 生成物は `gen/go` にあり、golangci-lint の除外対象ではないが現状 lint は 0 issues。
- **推奨**:
  - `proto:generate` は一時ディレクトリーへ生成 → postprocess → 検証成功後に既存ディレクトリーと入れ替える方式（`proto:check` と同じパターン）に変更し、途中失敗で既存生成物を失わないようにする。
  - `proto:check` を `test:check` に追加するか、オフライン用とネットワーク用を分ける（buf の local plugin 化 / ローカルキャッシュ）。少なくとも `buf breaking --against '.git#branch=main'` 相当のタスクを追加する。
  - 生成コードを AGENTS.md で明示的に例外として文書化し、`.gitattributes` で `linguist-generated=true` 等を設定する。

#### M-04 ライセンス基盤・パッケージメタデータの欠落

- **深刻度**: Medium
- **該当箇所**:
  - ルート `LICENSE` なし（`ls LICENSE` 不在）
  - `package.json:1-33`（`license` フィールドなし）
  - `packages/api/package.json:1-27`（`private` なし、`license` / `files` / `repository` / `homepage` なし）
  - `apps/web/package.json:1-33`（`private: true` はあるが `license` なし）
  - `scripts/check-licenses.mjs:8-22,27,140-166`（`pnpm licenses list --json` による JS 依存のみ）
  - `.config/mise.toml:52-68`（`test:check` に `check-licenses.mjs` はあるが Go 依存のライセンス監査なし）
  - `Dockerfile:1-37` ほか Go/TS ソースに SPDX / copyright ヘッダーなし
  - `package.json:14,25`（`publint` / `@arethetypeswrong/cli` が未使用）
- **証拠**:
  - ルートに `LICENSE` ファイルが存在せず、`packages/api` は `private` でもない。template には `LICENSE`（MIT）があり、各パッケージに `license` フィールドと `LICENSE` が存在した。motherbase はライセンス上「未許諾」状態で、公開や配布の前提が不明。
  - `check-licenses.mjs` は pnpm JS 依存の許可リストのみ検査する。Go の依存（`k8s.io/client-go` Apache-2.0、`github.com/casbin/casbin` Apache-2.0、`github.com/luist18/sqlite-vec-go` alpha 等）はライセンス監査されない。`osv-scanner` には `--licenses` 機能があるが使われていない。
  - ライセンスヘッダーは Go/TS ともに無い。ルート LICENSE がないためヘッダー追加方針も未定義。
  - `publint` / `attw` は package 検証のためのツールだが実行タスクがない。`packages/api` は publish 可能な name/exports を持つのに `files` / `LICENSE` / `repository` がなく、そのままでは配布品質を満たさない。
- **推奨**:
  - ルート `LICENSE` を追加し、`package.json` / `packages/api/package.json` / `apps/web/package.json` に `license` を設定する。`packages/api` を内部専用にするなら `private: true` にする。
  - Go 依存のライセンス検査（`go-licenses` 等、または `osv-scanner --licenses`）を `mise` タスクに追加し、JS と Go の両方を `test:check` か `audit` で検査する。必要ならソースヘッダー方針を AGENTS.md に追記する。
  - 配布するなら `package:check` タスクで `publint` / `attw` を実行し、`packages/api` に `files` / `repository` / `LICENSE` / README を追加する。配布しないなら未使用 devDependencies を削除する。

#### M-05 カタログと実依存の乖離（Connect 2.4.1 vs 2.4.2）と catalog 検査の欠落

- **深刻度**: Medium
- **該当箇所**:
  - `apps/web/package.json:17-18`（`@connectrpc/connect`: `2.4.1`, `@connectrpc/connect-web`: `2.4.1`）
  - `pnpm-workspace.yaml:21-22`（catalog は両方 `2.4.2`）
  - `pnpm-workspace.yaml:5-6`（`minimumReleaseAgeExclude` は `@connectrpc/connect@2.4.2` のみ。`connect-web@2.4.2` は除外されていない）
  - `pnpm-lock.yaml:110-115`（apps/web の connect/connect-web 2.4.1）と `pnpm-lock.yaml:147-149`（packages/api の connect 2.4.2）
  - `scripts/check-workspaces.mjs:155-165`（workspace 定義・内部依存・tsconfig references のみ検証）
  - `scripts/check-vitest-consistency.mjs:12,27-43`（catalog の `@vitest/*` のみ検査）
  - `packages/api/package.json:18`（catalog 参照）と `apps/web/package.json:17-18`（直値固定）
- **証拠**:
  - catalog が 2.4.2 を指す一方、apps/web は 2.4.1 を固定している。lockfile には 2.4.1 と 2.4.2 の両方が解決されており、`@motherbase/api` の Connect 2.4.2 と apps/web の `@connectrpc/connect` / `connect-web` 2.4.1 がワークスペース全体で混在する。UI と API クライアントでプロトコル/型のバージョンがずれるリスクがある。
  - `minimumReleaseAgeExclude` が `@connectrpc/connect@2.4.2` だけを除外しているため、web 側だけ 2.4.2 に上げられなかった（あるいは手で 2.4.1 に固定した）と推測できる。除外設定の不整合。
  - `check-workspaces.mjs` は `package.json` の依存が `catalog:` を使っているか、直値が catalog と一致するかを検査しない。`check-vitest-consistency.mjs` は `@vitest/*` の catalog 版と vite-plus 同梱版だけを比較している。既存の `check-vitest-consistency` が成功しても、この Connect 乖離は検出されない。
- **推奨**:
  - `apps/web/package.json` の `@connectrpc/connect` / `@connectrpc/connect-web` を `"catalog:"` に変更する（2.4.2 を使うなら `minimumReleaseAgeExclude` に `@connectrpc/connect-web@2.4.2` も追加するか、catalog 側を 2.4.1 に揃える）。
  - `check-workspaces.mjs` に catalog 整合性チェックを追加する（例: workspace の全依存が `catalog:` か、直値なら catalog と一致していることを検証。カタログ未使用エントリーも警告）。`check-vitest-consistency.mjs` の対象を catalog 全般（少なくとも major な共有依存）に広げるか、catalog 利用を強制するリンターを追加する。

#### M-06 ワークスペースごとの Vitest 設定の不整合と、使われていないブラウザー/Playwright 足場

- **深刻度**: Medium
- **該当箇所**:
  - `.config/vite.config.ts:10-13`（`TEST_CONFIG_FILES` は `vite.node.config.ts` / `vite.browser.config.ts` のみ）
  - `.config/vite.config.ts:174-209`（root `test.projects` の探索）
  - `apps/web/.config/vite.config.ts:1-36`（ファイル名が `vite.config.ts` のため root の project 探索から除外される）
  - `apps/web/.config/mise.toml:6-8`（`vp test --config ./.config/vite.config.ts` を直接指定）
  - `apps/web/.config/vite.config.ts:5-8`（`nodeTestConfig` を使い coverage provider は v8）
  - `.config/vite.pkg.configs.ts:172-176`（`nodeTestConfig` の `coverage.provider = "v8"`）
  - `apps/web/package.json:24-29`（`@vitest/coverage-v8` を宣言していない）
  - `packages/api/package.json:20-22`（`@vitest/coverage-v8` を宣言）
  - root `package.json:22,24`（`@vitest/browser-playwright`, `playwright`）
  - `.config/vite.pkg.configs.ts:154-170`（`browserTestConfig` が未使用）
  - `pnpm-workspace.yaml:23,27-28,34`（`@solidjs/router`, `@vitest/browser-playwright`, `@vitest/coverage-istanbul`, `vitest` が未使用気味）
  - `apps/web/.config/vite.config.ts:19-22`（`build.outDir: "../../internal/webui/dist"`, `emptyOutDir: false`）
- **証拠**:
  - root の `vite.config.ts` の `test.projects` は各 workspace の `.config/vite.node.config.ts` / `.config/vite.browser.config.ts` を探すが、apps/web の設定は `apps/web/.config/vite.config.ts` なので apps/web は root のテストプロジェクト一覧に含まれない。そのため root で `vp test` を実行しても apps/web テストは実行されない。workspace の mise タスクは直接 config を指定するためローカルでは動くが、設定構造としては退行。
  - apps/web の `test:coverage` は v8 provider を使う設定なのに `@vitest/coverage-v8` を apps/web の devDependencies に持たない。`node -e` で apps/web の package.json から `require.resolve("@vitest/coverage-v8")` を試すと `MODULE_NOT_FOUND`。現状は packages/api が同パッケージを宣言しているため pnpm の workspace peer 解決で偶然カバレッジが動いているが、apps/web 単体の依存としては不完全で、packages/api の依存整理や isolated install で壊れる。
  - テンプレートの `browserTestConfig` と Playwright 依存が残っているが、apps/web は `happy-dom` 環境の node テストに変更されており、Playwright / browser テストはどこからも使われていない。root devDependencies の `playwright` / `@vitest/browser-playwright`、catalog の `@vitest/coverage-istanbul` / `@solidjs/router` 等は死んだ足場。`@types/node` は root で直値 24.19.5、catalog にも同値がある。
  - `emptyOutDir: false` のため、`build:web` を繰り返すと古いハッシュ付きアセットが `internal/webui/dist/assets` に残り続け、Go の `//go:embed all:dist` と Docker イメージに蓄積される。
- **推奨**:
  - apps/web の設定ファイル名を `vite.node.config.ts` に揃えるか、root の `TEST_CONFIG_FILES` を拡張して `vite.config.ts` も検出する。root の `vp test` と workspace の `mise test` のどちらでも全テストが走ることを確認する。
  - apps/web の devDependencies に `@vitest/coverage-v8: "catalog:"` を追加する。ブラウザーテストを復活させる予定がないなら、`browserTestConfig`・Playwright 関連 devDependencies・catalog の browser/istanbul エントリーを削除する（`packages/api` の coverage-v8 は残す）。
  - `build.outDir` の古い成果物を消す（`emptyOutDir: true` にして `.gitkeep` を保護する、またはビルド前に `assets` / `index.html` をクリーンする）。

#### M-07 Go の Linux 専用実装による非 Linux ビルド失敗と前提条件の不明示

- **深刻度**: Medium
- **該当箇所**:
  - `internal/runtime/isolate/proc_linux.go:1`（`//go:build linux`）
  - `internal/runtime/isolate/workerd.go:64,289`（`killProcessGroup` / `processGroupRSS` 使用）
  - `internal/runtime/isolate/workerd.go:169`（`syscall.SysProcAttr{Setpgid: true}`）
  - `internal/runtime/pod/proc_linux.go:1`（`//go:build linux`）
  - `internal/runtime/pod/run.go:306,317,321,395,406`（`killProcessGroup` / `processGroupRSS` 使用）
  - `internal/runtime/pod/run.go:226`（`Setpgid`）
  - `internal/hostmonitor/collector.go:311-314`（`syscall.Statfs_t` / `syscall.Statfs`）
  - `internal/hostmonitor/collector.go:2-3,59-64`（`/proc` 前提）
  - `README.md:29-33`（前提条件は mise と Docker のみ）
  - `.config/mise.toml:4-15`（OS 要件や C コンパイラーの記載なし）
- **証拠**:
  - `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./...` が次のエラーで exit 1: `internal/runtime/isolate/workerd.go:64:6: undefined: killProcessGroup`, `workerd.go:289:16: undefined: processGroupRSS`, `internal/runtime/pod/run.go:306:8: undefined: killProcessGroup` 等。
  - `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` では加えて `internal/hostmonitor/collector.go:312:19: undefined: syscall.Statfs_t`, `collector.go:313:20: undefined: syscall.Statfs`, `unknown field Setpgid` が発生。
  - procfs `/proc` 読み取りに依存する hostmonitor と process group シグナル実装は実質 Linux 専用。Docker/k3d は macOS でも動くため、開発者が macOS で mise を使うと `mise run test:go` / `lint:go` / `build:go` が失敗する。README は Linux 限定も「Linux コンテナー内で開発する」旨も書いていない。
- **推奨**:
  - Linux 専用を仕様とするなら README と AGENTS.md に明記し、`mise` の `test:go` / `build:go` が Linux 以外で明確なメッセージを出すか、Linux devcontainer を用意する。`hostmonitor` は `//go:build linux` と非 Linux のスタブ/フォールバックを分ける。
  - macOS 開発をサポートするなら、`proc_darwin.go` / `proc_windows.go` 相当（可能ならプロセスグループは `syscall` の OS 差異を吸収する `internal/platform` 共通パッケージ）を追加し、`hostmonitor` は OS 別実装または stats 取得を抽象化する。`GOOS=darwin` / `GOOS=windows` のクロスビルド CI 相当を `mise` タスクに追加する。

#### M-08 Go テスト基盤の暗黙依存・skip・カバレッジ欠落・環境パスのハードコード

- **深刻度**: Medium
- **該当箇所**:
  - `.config/mise.toml:17-19`（グローバル `CGO_ENABLED=0`）
  - `.config/mise.toml:39-42`（`test:go` は `env = { CGO_ENABLED = "1" }` で `go test -race -count=1 ./...`）
  - `.config/mise.toml:49-52`（`test:coverage` は TypeScript ワークスペースのみ）
  - `.config/mise.toml:70-76`（`lint:go` は gofmt / vet / golangci-lint のみ）
  - `.config/mise.toml:87-93`（`audit` に govulncheck / osv-scanner。`test:check` からは外れている）
  - `internal/runtime/isolate/workerd_test.go:20-28`（workerd が無ければ `t.Skip`）
  - `internal/runtime/isolate/testmain_test.go:23-39`（テスト実行時に `go build` で WASI guest を生成）
  - `tests/acceptance/helpers_test.go:54-81`（`TestMain` で毎回 `go build ./cmd/mb`、`tempBase := "/tmp/opencode"` 優先）
  - `tests/acceptance/*.go`（ビルドタグなしで `go test ./...` に常時含まれる）
  - `README.md:49`（workerd テストの skip を記載）
  - `README.md:31-32`（C コンパイラーや workerd の入手方法は未記載）
  - `.config/mise.toml:4-15`（workerd ツールが pins にない。Dockerfile:18-19 で npm インストールのみ）
  - `internal/runtime/isolate/workerd.go:27`（compatibility date `2026-12-17` と Dockerfile の workerd `1.20261217.1` が別管理）
- **証拠**:
  - `test:go` は `CGO_ENABLED=1` を設定するが、`[tools]` に C コンパイラーはなく README の前提条件にもない。mise だけを入れた環境（および `gcc` がないコンテナー）では `-race` がビルドできず失敗する。グローバルは `CGO_ENABLED=0` なので、通常ビルドと race テストで暗黙に CGO が切り替わる。
  - `workerd` バイナリーは mise で管理されておらず、`test:go` の既定環境では workerd テストが `t.Skip` される。skip されたことは `go test` の出力に `SKIP` と出るが、タスクは skip の有無を検証しないため、CI なし運用では workerd 経路が壊れていても `test:go` 成功になる。Docker イメージだけが workerd を同梱している。
  - Go のカバレッジ取得タスクが存在しない（`test:go` に `-cover` なし、`test:coverage` は TS のみ）。少なくとも Go の `-coverprofile` / しきい値 / `-covermode=atomic` を検証する経路がない。
  - `tests/acceptance` はビルドタグなしで常に `./...` に含まれ、`TestMain` が `go build ./cmd/mb` を毎回実行する。`tempBase := "/tmp/opencode"`（`helpers_test.go:64-67`）はこの監査環境由来のパスをリポジトリーに持ち込んでおり、他環境では `os.TempDir()` にフォールバックするが不自然。`/tmp/opencode` が存在する環境では外部の一時領域を優先する。
  - `tests/acceptance` は in-process の統合テスト（fake k8s、httptest）で、k3d 上で動く受け入れテストではない。`test:go` が重い統合テストと通常ユニットテストを区別なく実行し、k3d 用の E2E タスクは別に smoke のみ（M-11 参照）。
  - Go テストのコメントに `// validation`, `// nil authz forbidden`, `// Non-matching live entries are skipped.` など AAA 区切り以外の inline コメントが残る（後述 M-10）。
  - `go test` は `go` バイナリーを `exec.LookPath` で呼ぶ（`tests/acceptance/helpers_test.go:60-63`, `internal/runtime/isolate/testmain_test.go:46-58`）。mise 経由なら PATH に go があるが、直接 `go test` を実行する場合は mise 環境外依存になる。ユーザー指示「ALL commands via mise tasks」に反する導線がテスト内部にもある。
- **推奨**:
  - `mise` に `test:go:unit` / `test:go:acceptance` などの分離を設けるか、acceptance に `//go:build acceptance` を付けて明示タスクで実行する。`test:go` は `-covermode=atomic -coverprofile` としきい値検査を追加するか、少なくとも `test:coverage` に Go を含める。
  - `-race` 実行には C コンパイラーを前提として README に明記するか、race なしの通常テストを既定にして race は別タスクにする。CGO=0 の純 Go ビルド検証もタスク化する。
  - workerd を mise ツールとして pin する（または Docker 経由のテストタスクを追加する）か、`test:go` で workerd skip を検出して失敗させる。Dockerfile の workerd バージョンと `workerdCompatibilityDate` の整合を update/check タスクで管理する。
  - `tests/acceptance/helpers_test.go` の `/tmp/opencode` 固定を削除し `os.TempDir()` を使う。テスト内の `go build` は `mise` タスクから渡したバイナリー / キャッシュを利用するなど、ビルド経路を一本化する。

#### M-09 Go 静的検証の厳格さ不足と、ビルドバージョン情報・Dockerfile 重複

- **深刻度**: Medium
- **該当箇所**:
  - `.golangci.yml:1-45`（linters 一覧と設定）
  - `.golangci.yml:27-30`（`revive` の `package-comments` を無効化）
  - `.golangci.yml:31-38`（テストで `bodyclose` / `errcheck` / `gosec` / `unparam` を除外）
  - `.golangci.yml:40-45`（formatter は `gofmt simplify` のみ）
  - `.config/mise.toml:70-76`（`lint:go` は gofmt -l, go vet, golangci-lint のみ）
  - `.config/mise.toml:87-93`（govulncheck / osv-scanner は audit のみ、`test:check` に含まれない）
  - `.config/mise.toml:120`（`build:go` の ldflags は `-s -w` のみ）
  - `Dockerfile:15-16`（同一ビルドコマンドを重複）
  - `internal/cli/cli.go:25-26`（`Version` を link time 上書き可能としている）
  - `internal/cli/cli.go:156-162,271-272`（`mb version` は `Version` を表示）
  - `cmd/motherbase/main.go:1-12` / `internal/app/app.go:14-117`（motherbase 側に version コマンドなし）
  - `internal/app/control.go:198-211`（起動ログ）
  - `.config/mise.toml:11`（govulncheck pin）、`mise ls` 上に global の `nilaway` があるが `.config/mise.toml` からは削除済み
- **証拠**:
  - `mise run lint:go` は 0 issues で成功（良いベースライン）。ただし `.golangci.yml` は `default: standard` + bodyclose/errorlint/gocritic/gosec/misspell/nilerr/nilnil/revive/rowserrcheck/sqlclosecheck/unparam のみ。`wrapcheck`（エラーラップ漏れ）、`depguard`（package 境界）、`gofumpt` / `goimports`（import グループ・フォーマット）、`exhaustive`、`nilaway`、`dupl` 等は未導入。`run.tests: true` だがテストでは `errcheck` / `gosec` / `bodyclose` / `unparam` を除外しており、テストコードのエラー無視・セキュリティ検査が弱い。`revive` の package-comments を無効化しているが、実際の Go パッケージは package comment を書いている（例: `internal/app/app.go:1`, `internal/hostmonitor/collector.go:1-2`）ため、有効化しても矛盾しない。
  - `lint:go` も `test:check` も `go mod tidy -diff` / `go mod verify` を実行しない。今回の監査では `go mod tidy -diff` は差分 0 だったが、将来 `go.mod` の不要 indirect や未使用 direct が残っても検出されない。
  - `govulncheck` / `osv-scanner` は `audit` のみで、`test` / `test:check` から実行されない。GitHub Actions がない運用では `test:check` が事実上のゲートになるため、脆弱性検査が日常ゲートから抜けている。
  - `internal/cli/cli.go:25` は `Version` を link time で上書き可能とコメントしているが、`build:go` と Dockerfile の `-ldflags` は `-s -w` だけで `-X github.com/tai-kun/motherbase/internal/cli.Version=...` を渡さない。`mb version` は常に `dev` になる。`motherbase` バイナリーには version サブコマンド/フラグがない。Dockerfile と `mise run build:go` はビルドコマンドを二重管理しており、ldflags やビルドタグ変更が片方だけに適用されるリスクがある。`-buildvcs=false` 等の再現性オプションも明示されていない。
  - `nilaway` は以前の tool pin から削除されており、nil 安全性の静的検査はない（グローバルの mise には残存）。削除が意図的なら AGENTS.md / ドキュメントに理由を残すか、不要なら置き換えの nil 検査方針を決める。
  - ログ: `internal/app/control.go:210` は `logger.Info("bootstrap token loaded from file", "token", opts.BootstrapToken, ...)` とブートストラップトークン平文をログ出力している。ファイルから読み込んだ場合に起動ログへ秘密情報が出る。`internal/app/control.go:207` の internal secret は path のみで良い。
- **推奨**:
  - `.golangci.yml` に少なくとも `gofumpt`（または goimports）、`wrapcheck`、`depguard`、`exhaustive` を追加し、`revive` の package-comments を有効化する。テスト除外を最小化する（少なくとも errcheck はテストにも適用）。`lint:go` に `go mod tidy -diff` / `go mod verify` を追加する。
  - `test:check` か別の `verify` タスクに `govulncheck` / `osv-scanner` を入れ、ネットワークなしで回したい場合はキャッシュ利用の option を用意する。`audit` をリリース前提の明示タスクとして README に記載する。
  - `build:go` と Dockerfile の共通化（スクリプト化または Dockerfile 内で mise task を呼ぶ）と、`-X ...Version=${VERSION:-dev}` の注入、`motherbase version` の追加、`-buildvcs` 方針の明文化を行う。
  - `control.go:210` から `"token"` 属性を削除する（path のみ、または token の存在有無だけを記録する）。

#### M-10 AGENTS.md 規約の自動強制がなく、Go/スクリプトにコメント規約違反候補が残る

- **深刻度**: Medium
- **該当箇所**:
  - `AGENTS.md:1-17`（ファイル名・コメント規約のみ。Go 規約・mise タスク必須・ディレクトリ分離・生成物例外の記載なし）
  - `.config/vite.config.ts:15-29`（`NO_CHECK_PATHS` に `**/gen/**`, `**/packages/api/src/gen/**`, `scripts/templates/**`, `skills/**`）
  - `.config/vite.config.ts:96-112,127-152`（`tai-kun` / vite-plus ルールのみ。filename-case / `_` prefix / コメント許可リストのルールなし）
  - `node_modules/@tai-kun/vp-lint-plugins/dist/src/plugin.js:24-46`（ルール一覧: sort系、comment spacing/sentence、no-use-effect 等。filename / comment allowlist なし）
  - `.config/mise.toml:54-68`（`test:check` に AGENTS 検査スクリプトなし）
  - `scripts/check-workspaces.mjs` ほか scripts に命名検査なし
  - AGENTS.md の TS/CSS ファイル名規約と実ファイル: 全 TS/CSS ファイルは kebab-case で、内部 TS は `_` prefix（`apps/web/src/_*.ts`, `apps/web/tests/_*.ts`, `packages/api/src/_clients.ts`）。生成 TS は postprocess で kebab-case 済み（`packages/api/src/gen/motherbase/v1/auth-pb.ts` 等）。
  - Go テストの非 AAA inline コメント（例）:
    - `internal/logging/handler_test.go:134`（`// Direct Handle below MinLevel is dropped.`）
    - `internal/logging/handler_test.go:204`（`// WithGroup("") is a no-op; derived handlers do not mutate the base.`）
    - `internal/logging/service_test.go:86`（`// nil authz forbidden`）
    - `internal/logging/service_test.go:93`（`// validation`）
    - `internal/logging/service_test.go:266`（`// Non-matching live entries are skipped.`）
    - `internal/logging/service_test.go:269`（`// Duplicate of an already delivered ID is suppressed.`）
    - `internal/logging/service_test.go:277`（`// Cancel and verify the handler exits cleanly.`）
    - `internal/logging/service_test.go:289`（`// Client stream should report cancellation rather than hang.`）
    - `internal/artifacts/artifacts_test.go:291`（`// Ensure no files escaped the artifacts root.`）
    - `internal/configspec/parse_test.go:649`（`// The "web" workload references service? no, ...`）
    - `internal/runtime/k8s/reconcile_test.go:288`（`// Pre-create an unprotected stale managed PVC and an unrelated PVC.`）
  - TS/TSX のコメント: `apps/web/src/app.tsx:68`（`// エラーは bootError に保存済みです。`）は why コメントとして許容範囲だが、唯一の非 JSDoc inline。その他は公開 API の JSDoc が中心で概ね規約準拠。
  - `scripts/tests/check-skills.test.mjs:88,94,97` 等の `// 準備` / `// 実行` / `// 検証`、`scripts/tests/tsconfig-references.test.mjs:38,41,44` 等の日本語 AAA ラベル。AGENTS.md の例は英語 `// Arrange` / `// Act` / `// Assert` のみ。
  - 生成ファイル `packages/api/src/gen/*.ts:1-2` に `// @generated ...` ヘッダーがあるが、AGENTS.md に生成物例外の記載なし（ignorePatterns で検査だけ回避）。
  - runtime suffix: `.client.ts` は `_passkey.client.ts`, `client.client.ts` に付くが、ブラウザー専用の `app.tsx` / `screens/*.tsx` / `components/*.tsx` / `index.tsx` には付かない。AGENTS.md の「ブラウザー専用コードは `.client.ts(x)`」の適用範囲が曖昧で、自動検査もない。
- **証拠**:
  - カスタムプラグイン `@tai-kun/vp-lint-plugins` と `@cloudflare/oxlint-config` の設定を確認したが、`unicorn/filename-case` や `_` prefix / runtime suffix / コメント許可リストを強制するルールは有効化されていない（`@cloudflare/oxlint-config/index.js` を grep しても filename-case なし）。`test:check` にも該当検査はない。つまり `FooBar.ts`、`internal-helper.ts`、ステップ説明コメントを追加しても `vp check` は通る（フォーマットは整えられるが規約違反は検出されない）。
  - Go テストには AAA 区切りではない inline コメントが 11 件確認できる。AGENTS.md はコメントを「why / tool directive / public API JSDoc / context link / AAA test structure」に限定しているため、少なくとも `// validation` や `// nil authz forbidden` は「what」のステップ説明に該当する。Go は AGENTS.md の明示的な対象外という記述もない。
  - `AGENTS.md` はテンプレートの日本語版（34 行、禁止コメントの具体例・運用ポイントあり）を 17 行の英語に要約したもので、模板の詳細な「What を書かない」運用や具体例が薄くなっている。プロジェクト固有の Go ルール、mise のみでコマンド実行、ディレクトリ分離、生成物、ライセンスヘッダー、テスト配置の規約も入っていない。
- **推奨**:
  - `vp` の oxlint ルールまたは `scripts/check-agents-naming.mjs` を追加し、TS/CSS の kebab-case、内部ファイル `_` prefix、runtime suffix、禁止コメント（少なくとも不要な `//` の検出）を機械検証する。設定ファイル（`vite.*.ts` 等）と生成物（`**/gen/**`）の例外を AGENTS.md に明記する。
  - Go テストの inline コメント 11 件を削除するか AAA 区切り（`// Arrange` / `// Act` / `// Assert`）に統一する。日本語 AAA ラベルを使うなら AGENTS.md に許容例として追記するか、英語に統一する。
  - AGENTS.md にプロジェクト固有ルール（Go のコメント/エラーラップ、mise タスク経由、`packages/api` build 依存、Linux 前提/コンテナー開発、生成物、ライセンス）を追記し、テンプレートとの差分を意識的に管理する。

#### M-11 開発ワークフロー: `dev` はフロントエンドのみ・バックエンド起動タスクなし・e2e:k3d は smoke のみ

- **深刻度**: Medium
- **該当箇所**:
  - `.config/mise.toml:134-136`（`dev` は `pnpm --filter @motherbase/web run dev` のみ）
  - `apps/web/.config/vite.config.ts:23-33`（proxy target が `http://localhost:8080` 固定）
  - `internal/app/control.go:29-37`（control の既定 listen `:8080`、isolate runner `:8082`）
  - `.config/mise.toml:138-141`（`e2e:k3d` は build / build:image に依存）
  - `scripts/e2e-k3d.mjs:58-67`（前提確認は dist ファイル、k3d、docker のみ）
  - `scripts/e2e-k3d.mjs:140-194`（healthz と `/` の HTML に "MotherBase" が含まれるかだけ確認）
  - `scripts/e2e-k3d.mjs:9,19-36,232-242`（既定ポート 18080、`MOTHERBASE_E2E_PORT` で上書き可）
  - `internal/install/install.go:269,295-300,314`（kubectl 使用）
  - `internal/install/install.go:155-205`（k3d クラスター作成、ポートマップ、kubectl apply）
  - `README.md:43-49`（`dev` も `MOTHERBASE_E2E_PORT` も記載なし）
- **証拠**:
  - `mise run dev` は Web の Vite サーバーを起動するだけで、バックエンド（`motherbase control` / isolate-runner）を起動するタスクがない。Vite proxy は localhost:8080 固定なので、開発者は手動で `go run ./cmd/motherbase control` 等を別ターミナルで起動する必要があるが、その手順は README にない（さらに H-01 により apps/web の dev 自体が API dist に依存してクリーンクローンで壊れる）。
  - ローカル開発用のバックエンドタスク（例: `dev:control`, `dev:isolate-runner`, `dev:stack`）がなく、`--runtime k3d` で毎回 Docker/k3d を起動するか、mise 外の raw `go run` を使うしかない。ユーザー指示「ALL commands via mise tasks」と「分離ディレクトリで並列作業」を満たす開発サーバー導線が未整備。
  - `e2e:k3d` は `mb init` でクラスタへインストールし、`/healthz` と `/` の文字列 `MotherBase` を poll するだけ。認証・設定 push/pull・KV/SQLite/S3・ログ・Gateway 等の E2E 動作は一切検証しない。`tests/acceptance` は in-process テストで k3d 上では実行されない。README の「一時的な k3d クラスタへインストールし、ヘルスチェックと Web UI を検証」は実態と一致するが、E2E タスク名から期待される結合テストとしては弱い。
  - 前提条件: `e2e:k3d` の `mb init --runtime k3d` は内部で `kubectl get secret` / `kubectl apply` / `kubectl rollout` を使用するが（`install.go:269,300,314`）、`scripts/e2e-k3d.mjs:58-67` は `kubectl` を検査しない（mise タスク経由では mise の kubectl が PATH に入るため見えにくい）。Docker daemon、k3d、`kubectl`、ポート 18080 の空き、Linux の inotify sysctl（k3d/k3s が失敗し得る要件）の確認・文書化がない。`MOTHERBASE_E2E_PORT` は実装済みだが README に記載がない。`install.go` の k3d クラスター名は e2e スクリプトが PID 付きで指定するが、手動 `mb init --runtime k3d` は固定名 `motherbase` を使うため、並列実行や既存クラスター再利用時の衝突も注意が必要。
  - `e2e:k3d` の `depends = ["build", "build:image"]` は mise では並列実行される（実験で確認）。Dockerfile が web をコンテナ内で独自ビルドするため host の `internal/webui/dist` とは競合しないが、`build:image` は Docker daemon とネットワークを要求し、`build` と同時に重い処理が走る。`build` 内の `run` 配列は逐次実行なので API → web → Go の順序は保たれている（良い）。
- **推奨**:
  - `mise` に `dev:control`（例: `GOTMPDIR` 設定済みで `go run ./cmd/motherbase control --data-dir .tmp/data` を起動）、`dev:isolate-runner`、`dev:stack`（control と web を並列起動）を追加し、README に開発サーバー手順を書く。Vite proxy の target を環境変数 `MOTHERBASE_DEV_URL` 等で上書き可能にし、ポート固定を緩和する。
  - `e2e:k3d` に `kubectl` / ポート空き / inotify sysctl 等の preflight と `MOTHERBASE_E2E_PORT` の README 記載を追加する。可能なら `tests/acceptance` の一部（auth / config push / API）を k3d 上で実行する E2E タスクに拡張し、smoke とフル E2E を分離する。
  - `build` の一部を `depends` で並列化できるか検討する（ただし web → Go の順序依存は維持）。

#### M-12 ドキュメントと実装の乖離（tech_stack / README）

- **深刻度**: Medium
- **該当箇所**:
  - `docs/tech_stack.md:13,15,17,19,22,24`（`reearth/ygo`, `chi`, `coder/websocket`, `ThreeDotsLabs/watermill`, `robfig/cron/v3`, OpenTelemetry Go SDK を採用技術として記載）
  - `go.mod:5-24`（上記ライブラリーはいずれも direct/indirect に存在しない）
  - ソース grep（`cmd internal go.mod`）でも `chi`, `coder/websocket`, `watermill`, `cron`, `ygo`, OpenTelemetry の import なし。`go mod tidy -diff` は差分 0 で、go.mod 自体に未使用 direct 依存はない。
  - `docs/tech_stack.md:37`（TanStack Solid / `dschz/solid-flow` / `uplot` 等を記載。実 apps/web は Minimal の手書き画面と CodeMirror のみ）
  - `README.md:27-49`（Node 要件、C コンパイラー、workerd ローカル入手、dev タスク、E2E 環境変数、Linux 前提が未記載）
  - `README.md:75-90`（リポジトリ構成表は妥当だが、`scripts/e2e-k3d.mjs` や `.config/mise.toml`、`.agents` の説明なし）
  - 模板 `README.md` には Node.js 要件と `playwright install --with-deps` のセットアップが明記されていた。
- **証拠**:
  - ユーザー指示・プロンプトで挙げられている `chi` / `coder/websocket` は **go.mod にもソースにも存在しない**。`docs/tech_stack.md` にのみ残っている。`wazero`, `ncruces/go-sqlite3`, `k8s.io/client-go`, `certmagic`, `casbin`, `webauthn`, `oidc`, `connect-go`, `kong`, `yaml.v3`, `invopop/jsonschema`, `zap`, `x/crypto` は go.mod に存在し実際に使用されている（一部は実装が限定的）。
  - tech_stack は「採用技術」と読める表で、実装にないライブラリーを現在形で列挙している。将来計画であるなら「planned / roadmap」と明記されるべきで、現状は新規参加者・エージェントが存在しない依存を前提に設計し得る。
  - README のクイックスタートは H-01/H-02 の通り動かず、前提条件に C コンパイラー、Linux 限定（またはコンテナー開発）、workerd、E2E の環境要件がない。docs/roadmap.md の段階と実装の対応も README からは追えない。
- **推奨**:
  - `docs/tech_stack.md` を実装済み（go.mod / package.json に存在し使用）と planned に分離し、chi/coder websocket 等が未採用なら planned 側へ移すか削除する。
  - README に前提条件（Linux または devcontainer、C コンパイラー、Docker、workerd はローカルではオプション）、`mise run dev` の起動方法、`MOTHERBASE_E2E_PORT` / k3d の注意、H-01/H-02 解消後の正しいクイックスタートを記載する。
  - ドキュメントのコマンド例を `mise` タスク経由に統一する。

---

### Low

#### L-01 タスク実行の逐次性と TS 静的検証の重複実行

- **深刻度**: Low（DX / 効率）
- **該当箇所**:
  - `.config/mise.toml:30-33`（`test` は `depends=["test:check"]`、`run` 配列は `test:go` → `test:ts` の逐次）
  - `.config/mise.toml:54-68`（`test:check` は 11 個の `run` エントリーを逐次実行）
  - `.config/mise.toml:44-47`（`test:ts` は各 workspace で `mise test`）
  - `apps/web/.config/mise.toml:3`, `packages/api/.config/mise.toml:3`（workspace の `test` は `test:node` と `test:check`）
  - `apps/web/.config/mise.toml:15-17`, `packages/api/.config/mise.toml:15-17`（workspace `test:check` が `vp check` を実行）
- **証拠**:
  - mise の実験で `run` 配列は逐次、`depends` は並列と確認。`mise run test` は `test:check`（`vp check`, `tsc -b`, scripts, gitleaks, licenses, vitest, sort, workspaces, skills, lint:go）を全部逐次実行した後、Go テストと TS テストを逐次実行する。全体を並列化できる余地が大きい。
  - さらに `test:check` が root で `vp check` と `tsc -b` を実行し、その後の `test:ts` が各 workspace の `mise test` → `test:check` で再度 `vp check` を実行する。apps/web と packages/api の 2 workspace で `vp check` が合計 3 回、tsc も複数回走る。結果は正しいが CI なしの開発では待ち時間が増える。
- **推奨**:
  - `test` の `test:go` / `test:ts` を `depends` + 順序制御（例: `test:go` と `test:ts` がそれぞれ `depends=["test:check"]` を持つ）で並列化するか、mise の並列オプションを検討する。
  - workspace の `test:check` を root の一括検証と重複させない（root だけが `vp check` / `tsc -b` を実行し、workspace `mise test` はテストのみにする）。`test:coverage` も同様に整理する。

#### L-02 重複コード・未使用設定・スカフォールド残骸

- **深刻度**: Low
- **該当箇所**:
  - `internal/runtime/isolate/proc_linux.go:1-78` と `internal/runtime/pod/proc_linux.go:1-78`（`diff -u` でパッケージ名以外完全一致）
  - `.config/vite.pkg.configs.ts:154-170`（未使用 `browserTestConfig`）
  - `.config/vite.config.ts:27-28`（存在しない `scripts/templates/**`, `skills/**` の ignore）
  - `.config/vite.config.ts:22,24`（`**/gen/**` が広すぎ、`**/packages/api/src/gen/**` と重複）
  - `.config/mise.toml:13`（`shellcheck` pin だが shell スクリプト/検査タスクなし）
  - `.config/mise.toml:124,128,132`（「Dockerfile がまだありません」「buf.gen.yaml がありません」「proto 定義の追加後」等の初期スキャフォールド用メッセージが現存ファイル前提の今も残る）
  - `package.json:14,22,24,25`（未使用気味の `@arethetypeswrong/cli`, `@vitest/browser-playwright`, `playwright`, `publint`）
  - `.dockerignore:17`（`internal/webui/dist`）と `Dockerfile:4-14`（Docker 内で web を再ビルドするため host dist を無視するのは意図的だが、host の e2e は `dist/mb` と image の二重ビルド）
  - `.gitignore:259` `.history/`（ローカル editor history が作業ツリーに存在、無視されているだけ。リポジトリーには含まれない）
- **証拠**:
  - 2 つの `proc_linux.go` は完全なコピー＆ペースト。共有パッケージ（例: `internal/runtime/process`）へ抽出するか、`internal/runtime/pod` と `isolate` で同じヘルパーを共有できる。
  - `browserTestConfig` と Playwright 依存、`@vitest/coverage-istanbul` は apps/web が happy-dom に移行したため未使用。`scripts/templates/**` と `skills/**` はディレクトリー自体が存在しない。
  - `build:go` と Dockerfile の Go ビルドコマンドは同一の重複（M-09 参照）。`build:web` / `build:go` の単体実行は clean クローンでそれぞれ API dist・Web dist の隠れ依存がある。
- **推奨**:
  - `proc_linux.go` を共通化し、使われない `browserTestConfig`・依存・ignore pattern・スキャフォールドメッセージを整理する。`shellcheck` を使わないなら pin を削除するか、mise のインラインシェルを `scripts/*.sh` に切り出して `shellcheck` を `test:check` に追加する。
  - `build:go` 単体の説明に Web UI が埋め込まれない（`.gitkeep` のため 503 になる）ことを明記するか、`build:web` を依存に追加する。

#### L-03 生成物とリポジトリ設定（`.gitattributes` 不在等）

- **深刻度**: Low
- **該当箇所**:
  - `.gitattributes` なし
  - `.editorconfig:1-23`（改行 LF はフォーマッター側で管理。git の正規化設定なし）
  - `packages/api/src/gen/**`, `gen/go/**`（生成物多数）
  - `.config/vite.config.ts:22,24`（生成物を lint/format から ignore）
  - `.gitignore:259-272`（`.history`, `.tmp`, `.agents`, `.vite-hooks/_`, coverage, dist 等）
  - `internal/webui/dist/.gitkeep`（negation で追跡可能。確認済み）
- **証拠**:
  - `.gitattributes` がないため、生成物の diff 言語判定・`linguist-generated` 指定、改行コード正規化が git 任せになっている。生成 TS は `@generated` コメントを持つが ignore で検査除外されている。
  - `.gitignore` の必須ファイル除外は今回確認した範囲で意図通り（`internal/webui/dist/.gitkeep` は `git check-ignore -q` が exit 1 で無視されない）。`*.tsbuildinfo`, `coverage`, `dist`, `.agents`, `.history`, `.tmp`, `.vite-hooks/_` は無視され、`skills-lock.json` は追跡対象。問題は `.agents/` 無視と M-01 の組み合わせ。
  - `.config/tsconfig.tsbuildinfo` や workspace の `*.tsbuildinfo`、`apps/web/coverage`、`packages/api/dist`、`internal/webui/dist/assets` は作業ツリーに残存しており無視対象。ビルド成果物がローカルにあるせいで、H-01 のようなクリーンクローン問題が現在のツリーでは見えにくくなっている。
- **推奨**:
  - `.gitattributes` を追加し、生成物に `linguist-generated=true` などを設定、必要なら `* text=auto eol=lf` を明示する。AGENTS.md に生成物例外を記載する。
  - 定期的に `git clean -Xdn` 相当で無視成果物を確認するか、クリーンクローン検証をタスク化する（H-01 の再発防止）。

#### L-04 パッケージマネージャー / Node pin / Dockerfile pin の二重管理

- **深刻度**: Low
- **該当箇所**:
  - `package.json:1-33`（`packageManager` フィールドなし。pnpm は `.config/mise.toml:7` と Dockerfile:2 にだけ記載）
  - `.config/mise.toml:5-15`（go 1.27.5, node 24.24.0, pnpm 12.29.0, k3d 5.9.0, kubectl 1.37.3 等）
  - `go.mod:1-3`（`go 1.27.0`、`toolchain` ディレクティブなし）
  - `Dockerfile:1-2,9,18-19`（node 24.24.0, pnpm 12.29.0, golang 1.27.5, workerd 1.20261217.1 を独立に固定）
  - `apps/web/package.json:30-32`, `packages/api/package.json:24-26`（`engines.node >=22.0.0`）
  - `.config/mise.toml:95-108`（`update` で workerd の Dockerfile pin を更新するスクリプトなし）
- **証拠**:
  - pnpm は mise と Dockerfile の `npm install -g pnpm@12.29.0` で固定されているが、`package.json` に `packageManager` がないため corepack や mise 外の pnpm は任意バージョンを使える。テンプレートも `packageManager` はないが、`mise` を前提にするなら補強余地。
  - `go.mod` の `go 1.27.0` と mise/Dockerfile の go 1.27.5 はパッチ差。`toolchain` 未指定なので環境によって 1.27.0 でもビルド可能だが、固定ツールチェーンと厳密には一致しない。
  - workerd バージョンは Dockerfile の `npm install` に直書きされ、`mise` の `[tools]` にも `update` の管理対象にもない。`internal/runtime/isolate/workerd.go:27` の compatibility date `2026-12-17` と手動同期が必要。
- **推奨**:
  - `package.json` に `"packageManager": "pnpm@12.29.0"`（と必要なら `engines.pnpm`）を追記し、Node engines を workspace 全体で統一する。
  - `go.mod` の `go` / `toolchain` を mise の Go pin に合わせる（例: `go 1.27.5` + `toolchain go1.27.5`）。
  - Dockerfile の workerd バージョンを mise の tool として管理するか、更新スクリプト/検証タスクで compatibility date と一緒に更新する。

#### L-05 template 由来のスクリプト・ドキュメント残骸と参照整合

- **深刻度**: Low
- **該当箇所**:
  - `scripts/check-skills.mjs:14-18`（ヘルプと検証対象がルート `skills/` 前提）
  - `scripts/check-licenses.mjs`（テンプレートと完全一致。JS のみ）
  - `.config/mise.toml:25,73-75,91,120`（`go.mod がないため ... スキップ` の分岐が随所に残る。motherbase は Go プロジェクトで go.mod が常に存在）
  - `.config/mise.toml:27`（スキル警告文の「ローカルコピー済み」が実態と違う）
  - `apps/web/.config/mise.toml:27-29` / `packages/api/.config/mise.toml:23-25`（`update` が echo のみ）
  - `README.md`（テンプレートの `skills/<skill>/SKILL.md` 説明がなく、代わりに check-skills の説明もない）
- **証拠**:
  - `check-licenses.mjs` と `check-skills.mjs` はテンプレートからそのままコピーされている。`check-skills` は template のローカルスキル開発機能用で、motherbase の lock 外部スキル運用には合わない。`if [ -f go.mod ]` の分岐は全 Go タスクで常に true だが、失敗時の挙動を隠すわけではないので軽微。
  - README の記載がテンプレートのままの項目（skills ローカル検証の説明など）と、motherbase 固有タスクの説明が混在している。
- **推奨**:
  - テンプレート由来のスクリプトを現運用に合わせて整理（check-skills の書き換え/削除、check-licenses の Go 対応）、不要な `if [ -f go.mod ]` 分岐とスキップメッセージを削除する。

---

## 3. 観点別チェック結果（要求 1〜5 への対応）

### 1. ts-template との比較・採用/退行

- **採用・強化された点（良い）**:
  - `pnpm-workspace.yaml` の `minimumReleaseAge: 4320`、`blockExoticSubdeps`、`trustPolicy: no-downgrade`、`permissions`（`@bufbuild/buf` の build 許可、`skills: false` によるサプライチェーン抑制）はテンプレートより厳格で妥当。`pnpm install` 実行時にも「Lockfile passes supply-chain policies」を確認。
  - `.config/mise.toml` の `minimum_release_age = "3d"`、バージョン固定、`jq`/`gitleaks`/`osv-scanner`/`k3d`/`kubectl` の pin は妥当。`Go` 用に `GOTMPDIR` を `.tmp/go` に逃がす設定も良い。
  - `scripts/check-workspaces.mjs` は template から website 固有チェックを除去して汎用化済み。`sort-workspaces`, `check-vitest-consistency`, 各種 lib/tests は保持され 77 テストが成功。
  - `.config/vite.config.ts` の `NO_CHECK_PATHS` に `.agents/.history/.tmp/.vite-hooks/gen/node_modules` を追加し、apps/web 用に `react/no-unknown-property` を off にしている点は意図通り。`scripts` の日本語コメント・SolidJS 移行に合わせた調整。
  - `proto:check` は共有一時ディレクトリではなく `mktemp -d` を使い並列安全。生成 TS の kebab-case 正規化スクリプトとテストもある。
  - `.vite-hooks/pre-commit`（`vp staged` + `gitleaks git --staged`）と `package.json` の `prepare: vp config --no-agent` は、テンプレートの `vp config` と比べて AGENTS.md を自動上書きしない安全な変更。フックディスパッチャーは pnpm install で導入される。
  - Go 側は `go mod tidy -diff` クリーン、`gofmt`/`go vet`/`golangci-lint` 0 issues、package doc コメントが充実、エラーは概ね `%w` でラップ、`slog` 使用、`tests/acceptance` の受け入れテスト・生成コード・k8s マニフェスト同期テストまで整備されている（品質のベースは高い）。
- **退行・欠落（要修正）**:
  - `scripts/check-osv.mjs`, `scripts/update-node-version.mjs`, `scripts/update-playwright-image.mjs`, `scripts/lib/node-version.mjs` が削除/未移植（M-02）。`audit` の Node EOL/パッチ監査と `update` の Node 更新が消えた。
  - `test:check` から workflow 検証（actionlint / zizmor）が消えたのは GitHub Actions を作らない指示と整合（妥当）だが、代わりに `proto:check` 等の motherbase 固有検証が `test:check` に入っていない（M-03）。
  - `check-skills.mjs` は template のローカル `skills/` 用のままで、motherbase の `.agents` + `skills-lock.json` 運用に未適応（M-01）。
  - `TEST_CONFIG_FILES` が `vite.config.ts` を認識せず root vitest プロジェクトから apps/web が漏れる（template からの設定名変更に対する追従漏れ、M-06）。
  - `browserTestConfig`・Playwright 足場が apps/web の happy-dom 化に追従しておらず残骸化（M-06/L-02）。
  - ルート `LICENSE` が template から消失。各 package の license metadata もない（M-04）。
  - `publint` / `@arethetypeswrong/cli` は template CI の package 検証用だったが、CI 削除後もローカルタスク化されず未使用。リリース/バージョン管理・パッケージ検証の代替もない（M-02/M-04）。GitHub Actions のリリース workflow 自体を置かない指示は妥当だが、ローカルでリリース/パッケージ検証するタスクがないのはギャップ。
  - template の `check-workspaces` テスト・scripts テスト群は必要分（新規 e2e/postprocess を含む 10 本）に絞られており、`check-workspaces` のカタログ検査などは未追加（M-05）。
  - `ts-template` の `.github/actions/test-package` が行っていた「内部依存のビルド → package build → test:check → テスト/カバレッジ」の流れが mise タスクに翻訳されておらず、H-01 のクリーンクローン破綻を招いている。

### 2. mise タスクの到達性・依存・隠れ依存

- **確認結果**:
  - README に載る `mise run setup/test/check/build/test:check/test:ts/test:go/test:coverage/build:image/audit/proto:generate/proto:check/e2e:k3d` はすべて `.config/mise.toml` に存在する。
  - ただし README の起動・CLI 例は raw `./dist/mb`（H-02）。`mise run dev` はタスク存在するが README 未記載で、バックエンド起動タスクなし（M-11）。
  - **隠れ依存・前提**:
    - `test:check`/`test:ts`/`dev`/`build:web`: `@motherbase/api` の dist（H-01）。`build:go` 単体: Web UI dist（`.gitkeep` のみだと 503）。
    - `test:go`: `CGO_ENABLED=1` と `-race` のため C コンパイラー、workerd テストは workerd binary（任意 skip）、acceptance テストは `go` バイナリーを PATH から呼ぶ（M-08）。
    - `e2e:k3d`: Docker daemon、k3d、`kubectl`（install.go 内で使用、preflight なし）、既定ポート 18080（`MOTHERBASE_E2E_PORT` で変更可能だが未文書）、inotify sysctl 等の OS 要件未確認、`dist/mb` / `dist/motherbase`（`depends=build` で供給）、ネットワーク（k3d image import 等）（M-11）。
    - `audit`: `pnpm audit`、`govulncheck`、`osv-scanner` すべてネットワーク依存。`test` からは呼ばれない（M-02/M-09）。
    - `proto:generate/check`: `buf` remote plugin 取得のネットワーク依存、`proto:generate` は破壊的（M-03）。
    - `update`: `mise upgrade` / `ncu` / `pnpm update` / `skills update` すべてネットワーク依存。Node 更新・Playwright 更新・workerd 更新がない（M-02/L-04）。
    - `setup`: `go mod download` / `pnpm install` / `skills experimental_install` ネットワーク依存、スキル失敗を握り潰す（M-01）。`prepare` で `vp config --no-agent` が `.git/config` の `core.hooksPath` を変更する（`.git` が必要。scratch の `.git` なし環境では警告のみ）。
  - **依存順序・並列性**: mise の `run` 配列は逐次、`depends` は並列であることを実験で確認。`build` の API→Web→Go は逐次なので正しい。`e2e:k3d` の `depends=["build","build:image"]` は並列だが Dockerfile が自前で web をビルドし `.dockerignore` で `internal/webui/dist` を除外しているため競合しない（重い並列ビルドではある）。`test` の Go/TS 逐次と `test:check` の直列は速度面の課題（L-01）。
  - **スレッド安全性**: `proto:check` は `mktemp -d` で一意な一時ディレクトリーを使用し、`trap` で cleanup（改善済み）。`scripts/check-skills.mjs` も `mkdtempSync` で一時ディレクトリーを使用し並列安全（ただし no-op）。`apps/web` の `coverage` は workspace ごとに `reportsDirectory: "./coverage"` で分離。`internal/webui/dist` は共有出力で `emptyOutDir:false` のため並列ビルド時に古い/新しいアセットが混ざる可能性（L-02/M-06）。
  - **ポータビリティ**: `mise.toml` のシェルは POSIX sh 構文（`if`, `;`, `mktemp`）が中心だが `jq` に依存。macOS/Windows（Git Bash/WSL）では `gofmt`/`go build` の Linux 専用コードで失敗。`tests/acceptance` の `/tmp/opencode` 優先も環境依存（M-08）。`setup` の `mkdir -p` や `trap` は Windows ネイティブでは未検証。`mise` の `[env] GOTMPDIR` は `{{config_root}}` 展開でリポジトリ内 `.tmp/go` を指す良い設計。
  - **生成物/ignore**: `.gitignore` は `*.tsbuildinfo`, `coverage`, `dist`, `.agents`, `.history`, `.tmp`, `.vite-hooks/_` を無視し、`internal/webui/dist/.gitkeep` は negation で追跡可能（確認済み）。`skills-lock.json` は追跡対象。ただし `.agents` 無視と M-01 の組み合わせが問題。`.history/` は untracked のまま無視されておりリポジトリーに混入しない（期待通り）。

### 3. Go 基盤ベストプラクティス

- **モジュール構成**: 単一 Go module `github.com/tai-kun/motherbase`（`go.mod:1`）、`cmd/motherbase` + `cmd/mb`、`internal/*` にドメイン分離、`gen/go` に protobuf/connect 生成物、`tests/acceptance` は module 直下の外部テストパッケージ。Go の `internal/` 境界は適切で import cycle はない（`go build`/`go vet` 成功）。単一バイナリー 3 ロール構成として妥当だが、複数エージェントが並列に依存追加すると `go.mod`/`go.sum` が単一の競合点になる（Go workspace 分割は現段階では過剰気味。必要なら将来検討）。
- **静的検証**: `gofmt`/`go vet`/`golangci-lint` の基本は成功。`go mod tidy -diff` クリーン。一方で strictness の不足（wrapcheck/depguard/gofumpt/goimports/exhaustive、revive package-comments disabled、テストでの errcheck/gosec 除外）と、`go mod tidy -diff`/`go mod verify`/govulncheck のタスク未接続、nilaway 削除（M-09）。
- **テスト/カバレッジ**: `-race -count=1` は良いが C コンパイラー暗黙依存、CGO=1 で Linux のみ、Go カバレッジなし、workerd skip、acceptance 常時実行と `/tmp/opencode` ハードコード（M-08）。`tests/acceptance` は in-process の偽 k8s + httptest で k3d 実環境ではない。`tests/acceptance/helpers_test.go:35` の `//gitleaks:allow` でテスト用固定シークレットを明示しているのは良い。
- **ビルド再現性/バージョン**: `-trimpath -ldflags="-s -w"` は採用、`CGO_ENABLED=0` で静的ビルド。ただし `Version` 変数が未注入で `mb version` が常に `dev`、motherbase 側 version なし、`-buildvcs` 未指定、Dockerfile と mise の重複ビルド（M-09）。`go.mod` の Go パッチ版と mise の差（L-04）。
- **エラー処理/ログ**: 全体的に `fmt.Errorf(... %w ...)`、`errors.Is` 使用で良好。`golangci` の errorlint/nilerr/nilnil/gosec も有効。例外として `internal/app/control.go:210` のブートストラップトークン平文ログ（M-09）。`log/slog` と zap の二重利用（`internal/app` は slog、`internal/logging` は zap 依存）は既存設計だが、依存とロギング基盤の統一余地あり（zap は logging で使用、go.mod direct に必要）。
- **パッケージ境界/生成コード**: `gen/go` は公開可能な場所、`internal/*` は内部。生成コードは `.golangci.yml` で lint 除外されていないが現状 0 issues、gofmt も通る。mocks は手書き fakes（`tests/acceptance/helpers_test.go`, `internal/gateway/helpers_test.go` 等）で生成コード依存なし。ライセンスヘッダーなし（M-04）。
- **未使用依存/ドキュメント乖離**: `go mod tidy -diff` 0 で `chi`/`coder/websocket` 等の未使用 direct/indirect はない（良い）。ただし `docs/tech_stack.md` が chi/coder websocket/watermill/cron/ygo/OTel を採用済みとして記載しており乖離（M-12）。
- **osv/govulncheck**: `audit` に存在するがネットワーク依存で既定テストに含まれない（M-02/M-09）。`check-licenses` は JS のみ（M-04）。

### 4. AGENTS.md 準拠と自動強制

- **TS/CSS ファイル名**: 全 TS/CSS ソースファイルは kebab-case（生成 TS は postprocess で kebab-case 済み）。内部ヘルパーは `_` prefix を一貫使用（`apps/web/src/_*.ts` 14 個、`tests/_*.ts` 4 個、`packages/api/src/_clients.ts`）。runtime suffix は `.client.ts` 2 ファイル（`_passkey.client.ts`, `client.client.ts`）で使用。`.server/.node/.bun` のソースファイルはなし（`packages/api/.config/vite.node.config.ts` はテスト設定ファイルでソースではない）。設定ファイル `.config/vite.pkg.configs.ts` 等は厳密な kebab-case ではないが、tooling 慣例としてテンプレートと同一で、AGENTS.md に設定例外の記載がない。
- **コメント**: TS/TSX は公開 API の JSDoc が中心で、非 JSDoc inline は `apps/web/src/app.tsx:68` の why コメント 1 件。Go テストには非 AAA のステップ説明 inline コメントが 11 件確認された（M-10）。`internal/runtime/isolate/wasm.go:136-137` や `internal/install/install.go` の `nolint` コメントは「why / tool directive」に該当し妥当。`scripts/tests` は日本語の `// 準備/実行/検証` が残り、AGENTS.md の英語例と表記が不統一。生成 TS の `// @generated` は tool directive とも取れるが、生成物は ignore されており AGENTS.md に例外記載なし。
- **自動強制**: なし。`vp check` はファイル名・internal prefix・runtime suffix・コメント許可リストを検査しない。`check-workspaces` も TS 命名を検査しない。テンプレートの `AGENTS.md` はより詳細（日本語 34 行）で、コメントの禁止例・運用ポイントが明記されていたが、motherbase 版は英語 17 行に要約され、Go・mise・ディレクトリ・生成物・ライセンスの規約が追加されていない。結果として「規約はあるが機械的に守られない・Go/スクリプトには適用範囲が不明」な状態。

### 5. ディレクトリ構成・並列作業・重複/死んだスカフォールド

- **構成の有効性**: `apps/web`（SolidJS UI）、`packages/api`（Connect TS クライアント/生成型）、`cmd/*`（2 バイナリー）、`internal/*`（app, auth, configspec, control, data/{kv,s3,sqlitedb}, gateway, hostmonitor, install, logging, mesh, principal, runtime/{isolate,k8s,pod,protocol}, secrets, store, webui）、`proto/` + `gen/go`、`deploy/k8s`、`scripts/`、`tests/acceptance` と關心分離は明確で、並列作業しやすい。空ディレクトリーは `.tmp/go`（無視対象）のみ。`deploy/k8s/base.yaml` と `internal/install/manifest.go` の二重定義は `TestDeployBaseManifestMatchesRenderDefaults`（`internal/install/install_test.go:873-908`）で同期検証されており良い設計。
- **並列作業上の問題**: 単一 Go module の `go.mod`/`go.sum` と `internal/app`（composition root）が競合点。TS 側は `apps/web` と `packages/api` が ignored の `dist` を介して隠れ結合（H-01、最重要）。`internal/webui/dist` 共有出力と `emptyOutDir:false`。`contract` の `proto` 生成物は `gen/go` と `packages/api/src/gen` の両方を触るため `proto:generate` は排他が必要（一時生成→差し替えで改善可能）。
- **重複**: `internal/runtime/isolate/proc_linux.go` と `internal/runtime/pod/proc_linux.go` が完全一致。Dockerfile と `build:go` の Go ビルドコマンド重複。`deploy/k8s/base.yaml` のマニフェスト生成重複はテストで担保済み。`scripts/check-licenses.mjs`/`check-skills.mjs` はテンプレートそのままの未適応部分がある。
- **死んだ足場**: `browserTestConfig`、Playwright/istanbul 系依存・catalog、`@solidjs/router`、`vitest` catalog、`publint`/attw、`shellcheck` pin、`scripts/templates/**` / `skills/**` ignore、`if [ -f go.mod ]` 分岐、スキャフォールド用エラーメッセージ、`.history/` のローカル残存（gitignore 済み）。`.config/tsconfig.tsbuildinfo` / coverage / dist のローカル残存は無視対象で、クリーンクローン検証を妨げる原因になっている。

---

## 4. 既存の良い点（保持・強化すべき）

- `mise` タスクの基本は網羅的で、`build` の逐次順序（API → Web → Go）は正しく、`run` 配列の失敗時停止も機能する。`CGO_ENABLED=0` を既定にしつつ `test:go` だけ CGO=1 にする設計意図も理解できる（ただしドキュメント・C コンパイラー依存の明示が必要）。
- `go mod tidy -diff` 差分なし、`gofmt -l .` 空、`go vet ./...` 成功、`golangci-lint run` 0 issues。`go.mod` の direct/indirect は整理されており、`chi`/`coder/websocket` 等の未使用依存は go.mod にない。
- `scripts/tests` は 77 テスト全成功。`check-workspaces`, `sort-workspaces`, `check-vitest-consistency` は現状整合。`topological-order`, `tsconfig-references`, `workspace-graph`, `jsonc` パーサーのテストも充実。
- `proto:check` は一時ディレクトリー分離・trap クリーンアップ・生成差分比較を備え、並列実行安全性が改善されている。生成 TS の kebab-case 正規化とテストもある。
- `e2e:k3d` は PID 付きクラスター名、シグナルハンドラー、finally でのクラスター削除、タイムアウトと SIGTERM→SIGKILL の二段階停止を実装しており、失敗時の掃除は丁寧。
- `Dockerfile` は 3 ステージ構成で非 root（UID 1000）、`CGO_ENABLED=0`、`-trimpath -ldflags="-s -w"`、workerd 同梱、データディレクトリ権限 0700、`EXPOSE` 等の基本ができている。
- `AGENTS.md` の TS/CSS 命名・コメント規約は、対象ソースの大半で守られている。特に `apps/web/src/_*.ts` の内部 prefix、`_passkey.client.ts` / `client.client.ts` の runtime suffix、公開 API の日本語/英語 JSDoc、Go の package コメント・`%w` エラーラップは好例。
- `.gitignore` の必須ファイル保護（`internal/webui/dist/.gitkeep` の negation が機能）と、`*.tsbuildinfo` / coverage / dist / node_modules / `.agents` / `.history` の除外は確認済み。`skills-lock.json` は追跡対象、`pnpm-lock.yaml` と `go.sum` も存在。
- `skills-lock.json` の4スキルは実際に `.agents/skills` に導入済み（CLI の `skills list` で確認）。lock とインストールの仕組み自体は良いが、検証・fail-fast が不足している。

---

## 5. 優先順位付き推奨対応ロードマップ

1. **H-01 / H-02 を最優先で修正**: `build:api` を追加し TS の `test:check` / `test:ts` / `test:coverage` / `dev` / `build:web` の依存に組み込む（または `tsconfig` project references + Vite development alias）。クリーンクローンで `mise run setup && mise run test` が成功することを確認する。README のコマンド順と CLI を mise タスクに統一し、`mise run dev` とバックエンド起動タスクを追加する。
2. **M-01**: `setup` から `|| echo` を除去し `skills install --frozen-lockfile` にする。`check-skills.mjs` を lock/.agents 検証に置き換えるか削除し、`test:check` でスキル欠落を検出する。
3. **M-02 / M-03**: `check-osv.mjs` / `update-node-version.mjs` をテンプレートから移植して `audit` / `update` / README に接続する。`proto:generate` を一時生成→差し替えに変更し、`proto:check` を `test:check` に追加（ネットワーク依存を分離）し、`buf breaking` を導入する。
4. **M-05 / M-06**: Connect の catalog 統一と `minimumReleaseAgeExclude` 修正、`check-workspaces` への catalog 検証追加。apps/web に `@vitest/coverage-v8` を追加し、未使用の Playwright/ブラウザー設定・catalog/root 依存を削除。root `test.projects` の apps/web 漏れを修正。
5. **M-04**: LICENSE 追加、package metadata 整備、Go ライセンス監査追加、`publint`/`attw` をタスク化または削除、`packages/api` の公開/非公開を明示。
6. **M-07 / M-08 / M-09**: Linux 前提の明文化または OS 別実装、Go テストの unit/acceptance/race/coverage/workerd 分離と C コンパイラー・workerd の管理、`tests/acceptance` の `/tmp/opencode` 除去、`go mod tidy -diff`/`verify`/govulncheck のタスク接続、lint 厳格化、ビルドバージョン注入・Dockerfile 共通化、トークンログ削除。
7. **M-10 / M-11 / M-12**: AGENTS.md の拡張と自動命名/コメント検査、Go テストの非 AAA コメント整理、`e2e:k3d` の preflight/文書化/フル E2E 化、tech_stack/README の実装合わせ。
8. **Low 群**: タスク並列化と workspace `vp check` 重複解消（L-01）、`proc_linux.go` 共通化などの重複・未使用整理（L-02）、`.gitattributes` と生成物例外（L-03）、packageManager/go toolchain/workerd pin 統一（L-04）、テンプレート残骸の整理（L-05）。

---

## 6. 付録: ts-template からの主な差分一覧（根拠ファイル）

| 項目 | ts-template | motherbase | 判定 |
| :--- | :--- | :--- | :--- |
| `.config/mise.toml` audit | `pnpm audit` + `check-osv.mjs` + `update-node-version.mjs` | `pnpm audit` + `govulncheck` + `osv-scanner scan source -r .` | 退行（Node/OSV 重大度監査の喪失、M-02） |
| `.config/mise.toml` update | `update-node-version --fix`, `update-playwright-image --fix`, `playwright install`, `pnpm update --include-github-actions` | `mise install/upgrade`, ncu, pnpm update, vitest fix, audit, skills update | 一部退行（Node/Playwright/workerd 更新なし） |
| スクリプト群 | `scripts/check-osv.mjs`, `update-node-version.mjs`, `update-playwright-image.mjs`, `scripts/lib/node-version.mjs`, init/create/release/ci 等 | 維持スクリプトのみ + 新規 `e2e-k3d.mjs`, `postprocess-generated-ts.mjs` | GitHub Actions 削除は指示通りだが、local 代替の未移植あり |
| `check-workspaces.mjs` | website 固定チェックあり | website チェック除去 | 妥当（motherbase に website なし） |
| `.config/vite.config.ts` | TEST_CONFIG_FILES node/browser、ignore website/.blume | 同左 + `.agents/.tmp/.vite-hooks/gen/node_modules` | apps/web が `vite.config.ts` のため project 探索から漏れる（M-06） |
| `.config/vite.pkg.configs.ts` | browserTestConfig 使用 | browserTestConfig 未使用（identical コピー） | 残骸（L-02） |
| `.config/mise.toml` setup | なし（README で手動 install） | setup タスクあり | 便利だがスキル失敗を握り潰す（M-01） |
| `package.json` prepare | `vp config` | `vp config --no-agent` | 改善（AGENTS 上書き回避） |
| ルート LICENSE / package license | LICENSE あり / 各 package license あり | LICENSE なし / license なし | 退行（M-04） |
| `.github/` | あり（CI/release/update/pages） | なし | 指示通り（ただし local 代替の検証・リリースタスクなし） |
| `.config/mise.toml` tools | actionlint, zizmor, gitleaks, jq, node, osv-scanner, pnpm, shellcheck | go, node, pnpm, jq, gitleaks, golangci-lint, govulncheck, osv-scanner, shellcheck, k3d, kubectl | actionlint/zizmor 削除は妥当。shellcheck は未使用で残存、workerd/nilaway 不在（L-02/L-04） |
| `.config/mise.toml` test:check | actionlint, zizmor, update-playwright, licenses, vitest, sort, workspaces, skills | scripts, gitleaks, licenses, vitest, sort, workspaces, skills, lint:go | Go 検証追加は良い。proto:check/Go tidy/node check/license Go が未接続（M-02/M-03/M-09） |

---

（以上）
