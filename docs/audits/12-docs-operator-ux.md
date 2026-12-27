# 監査レポート 12: ドキュメント正確性・オペレーター/アプリ開発者 UX

- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 監査日: 2026-12-20
- 視点: ドキュメント正確性、オペレーター体験、アプリケーション開発者契約
- 制約: リポジトリは読み取り専用。repo 編集・commit・install・k3d/e2e 実行なし。スクラッチは `/tmp/opencode/` のみ。
- 確認方法: README/docs/.config/mise.toml/CLI・installer・control・auth・gateway・runtime・k8s・UI・proto・acceptance tests のコード読解。`./dist/mb` の `--help`/`schema`/`version`/引数エラー、`./dist/mb init --dry-run --runtime k3s` の出力確認（読み取り専用）。

---

## 1. エグゼクティブサマリー

MotherBase の設計ドキュメントはビジョンとして非常に詳細だが、**実装とドキュメントの乖離が広範**であり、特に「初回に動かす」「CLI を使い始める」「アプリを書く」の 3 点でオペレーター/開発者が詰まる。

最重要の指摘:

1. **クイックスタートが新規 clone で成立しない**: README の手順に `mise run build` がなく、`./dist/mb` が存在しないまま `./dist/mb init` を実行する。`mise` のツール（k3d/kubectl）を PATH に載せる手順もない。
2. **最初の API トークンを作る導線が存在しない**: `mb init` が出力する Bootstrap token はセットアップ専用で CLI の Bearer トークンにならず、`mb token create` 自体が Admin の API トークン（またはブラウザセッション）を要求する。Web UI にトークン管理画面はなく、CLI にログイン手段もない。README の CLI 例はすべて `<token>` を前提にしているが、その入手方法がない。
3. **README のセットアップ説明が実装と不一致**: 「Bootstrap token でサインイン」ではなく、実体は「Bootstrap token + 任意の管理者ユーザー名 + パスワード（8 文字以上）で初期管理者を作成」。UI のプレースホルダーは「起動ログのセットアップトークン」だが、Kubernetes インストールではトークンは Pod ログに出ず `mb init` 出力／`motherbase-secrets` Secret にある。
4. **リモートホスト/k3s/HTTPS の公開 URL 設計が未文書化かつ既定値が壊れている**: インストーラーは常に `MOTHERBASE_PUBLIC_URL=http://localhost`（k3d は `http://localhost:<port>`）を埋め込み、S3 署名付き URL がリモートから使えない。TLS/ACME を YAML で有効にすると `:8080` 自体が TLS になり HTTP の readiness/liveness probe が失敗する一方、Service は 80 のみ、443 マッピングなし。
5. **アプリケーション開発者向け契約ドキュメントが皆無に近い**: 5 ランタイムのコード契約、Binding URL/環境変数/Connect JSON パス、サービス呼び出しの `/internal/invoke/<target>/...`、JS Isolate の `globalOutbound` 制約（外部 fetch は常に 404）、Wasm の標準入力/標準出力エンベロープ、Pod の固定ポート 8080、シークレットの `_PREVIOUS` 命名などが Go の doc comment にしか存在しない。
6. **未実装機能が「利用可能」として書かれている**: `features.md`/`architecture.md`/README は CRDT・Cron/Queue/Topic/Webhook/Durable Execution・PITR・画像変換・静的ホスティング・チーム RBAC・`mb dev`/`mb types`/`mb upgrade` 等を現在形で記載。設定では Cron/Queue 等のトリガーや CRDT/Topic バインディングが検証を通過して保存されるが、実行されない（サイレント無効）。
7. **`tech_stack.md` の未実装ライブラリ行が多い**: `chi`・`ygo`・`watermill`・`coder/websocket`・`OpenTelemetry`・`robfig/cron`・`ui-sdk`・`TanStack`・`Spectrum 2`・`@dschz/solid-flow`・`uPlot` 等は `go.mod`/`package.json` に存在しないが、採用済みとして記載。
8. **CLI ドキュメントの誤り/不足**: `secret set <name>` は値必須（`--value`/`--stdin`）で例が実行不能。`--force` の help/説明は revision conflict 用と書かれているが実際は DB 削除保護の迂回にも使われる。JSON 出力は `status --json` のみ、終了コード契約未記載、`MOTHERBASE_URL`/`MOTHERBASE_TOKEN` 未記載。

重大度の目安: **Critical** = 初回導入・基本操作が不可能/誤案内、**High** = 高い確率で失敗・データリスク・主要契約の不在、**Medium** = 混乱/手戻り/誤用、**Low** = 表記・整合性。

---

## 2. クイックスタート・初回導入

### [CRIT-1] README クイックスタートが新規 clone で動かない（`mise run build` 欠落、PATH 問題）
- 根拠:
  - `README.md:36-41` のセットアップは `mise install`, `mise run setup`, `mise run test`, `mise run check` のみ。`mise run build` は `README.md:43` の説明箇条書きにあるだけで、実行手順に入っていない。
  - `README.md:53-56` は `mise run build:image` の直後に `./dist/mb init ...` を実行するが、`mise run build:image` は Docker イメージをビルドするだけでホストの `dist/mb` を作らない（`.config/mise.toml:122-124`）。Dockerfile 内で `/out/mb` をビルドしているがホストへは出ない（`Dockerfile:15-16`）。
  - `dist/` は生成物。新規 clone では `dist/mb` が存在しない。
  - `./dist/mb init --runtime k3d` は `k3d`/`kubectl` を PATH から呼ぶ（`internal/install/install.go:156-178, 269`）。`mise install` 後もシェル統合（`mise activate`）や `mise exec --` なしではこれらに PATH が通らない環境がある。
  - `mise run test:go` は `CGO_ENABLED=1` で `-race` を実行（`.config/mise.toml:39-42`）するため C コンパイラーが必要だが、前提条件にない。
- 具体修正:
  - README の起動手順に `mise run build` を追加（または `mise exec -- ./dist/mb` を明記）。例:
    ```sh
    mise run build          # dist/mb, dist/motherbase, Web UI
    mise run build:image    # motherbase:dev
    mise exec -- ./dist/mb init --runtime k3d --host-port 18080 --image motherbase:dev
    ```
  - 前提条件に「mise のシェル統合 or `mise exec`」「Docker デーモン起動」「Linux/macOS と CPU アーキテクチャ（後述）」「C コンパイラー（Go race テスト用）」を追加。
  - `mise run check` は `--fix` でファイルを書き換える（`.config/mise.toml:78-85`）。クイックスタートの検証手順なら `mise run test:check` に置き換えるか説明を追加。

### [CRIT-2] 最初の API トークン取得が不可能（Bootstrap token と CLI token の混同）
- 根拠:
  - `README.md:58`: 「Bootstrap token でサインインします。CLI では `--api-url` と `--token` を指定して操作できます。」として `README.md:61-70` がすべて `--token <token>` を前提にしている。
  - `mb init` が出力するのは `Bootstrap token: mbadmin_...` のみ（`internal/install/install.go:201`、`internal/install/manifest.go:37`）。
  - Bootstrap token は `SetupAdmin` でのみ検証され（`internal/auth/service.go:353-402`）、Bearer 認証は `mb_` プレフィックスしか受け付けない（`internal/auth/service.go:508-528`、bootstrap は `mbadmin_` で不一致）→ CLI で使うと匿名扱い。
  - `SetupAdmin` はユーザー作成後に完了不可（`service.go:365-367`）で、セッション Cookie を返す。CLI は Bearer 固定で Cookie 認証にも対応しない（`internal/cli/client.go:22-53`）。
  - `CreateAPIToken` は `requireAdmin` で認証済み Admin を要求（`internal/auth/service.go:530-567`、`569-578`）。`mb token create` も `--token` 必須（`internal/cli/cli.go:690-724`）。CLI にログインコマンドなし。
  - Web UI のルートは overview/config/workloads/sqlite/secrets/logs/kv/s3 の 8 画面のみ（`apps/web/src/_routing.ts:1-14`、`apps/web/src/screens/shell.tsx:240-265, 291-319`）。トークン管理画面はない。
  - 受け入れテストはブラウザセッション相当の Cookie Jar で `CreateAPIToken` を直接 RPC 呼び出しして回避している（`tests/acceptance/helpers_test.go:314-345`）。これはオペレーター向け導線ではない。
  - README の `secret set <name>` も値が必要なのに省略している（`internal/cli/cli.go:592-597` で `--value` か `--stdin` 必須）。このコマンドはトークン未指定時は値エラーより先に「token is required」で終了する（確認済み: `./dist/mb secret set FOO` → `error: token is required...`）。
- 影響: 初回オペレーターは Web UI で管理者作成までは進めるが、その後の CLI 例を一切実行できない。トークンを紛失した場合も Web UI から再発行できない。
- 具体修正（ドキュメント + UX 両方）:
  - UX: Web UI に「API トークン」管理画面（admin のみ作成/一覧/失効、secret 一回表示）を追加。または CLI に `mb login`（パスワード→セッション Cookie 保存）／`mb setup-admin`／`mb token create` のセッション認証対応を追加。
  - 暫定ドキュメント: Bootstrap token は「初期管理者作成専用の一回限りトークン」、API トークンは別物と明記。初回トークン取得手順を明記（現状は Web UI に手段がないため、実装追加までの間は「ブラウザセッションで Connect RPC を直接呼ぶ」手順か、初期セットアップ画面で API トークンを発行する案内が必要）。
  - README の `<token>` を `API token (mb_...)` と定義し、`mb_` prefix と Admin ロール要件、secret は一度しか表示されないことを追記。
  - `secret set` の例を `printf %s "$VALUE" | ./dist/mb secret set JWT_SIGNING_KEY --stdin` または `--value` に修正（`--value` は argv/シェル履歴に残る旨の警告付き）。

### [HIGH-1] 初期セットアップ/ログイン UI と README の文言不一致、トークン再取得不可
- 根拠:
  - `README.md:58` は「Bootstrap token でサインイン」だが、実装/UI は「初期管理者の作成」で、Bootstrap token + ユーザー名 + パスワード（`minPassword=8`、`internal/auth/passwords.go:22`、username 正規表現 `service.go:38, 374-380`）を要求する（`apps/web/src/screens/auth-screen.tsx:26-124`）。パスワード確認欄なし・要件表示なし。
  - UI 文言「サーバー起動時に表示されたブートストラップトークン」（`auth-screen.tsx:62-64`）、プレースホルダー「起動ログのセットアップトークン」（`:79`）は、Kubernetes デプロイでは誤り。インストーラーは `MOTHERBASE_BOOTSTRAP_TOKEN` を env で注入し（`internal/install/manifest.go:330`）、`control` はファイル由来のときだけログに出す（`internal/app/control.go:184-193, 209-211`）。トークンは `mb init` 出力と Secret にある。
  - `apps/web/src/app.tsx:83-85` は作成後に「作成したアカウントでログインしてください」と表示するが、`SetupAdmin` は既にセッション Cookie を設定しており（`internal/auth/service.go:395-401`）、UI はそのままサインイン状態になる。文言矛盾。
  - トークン再取得手順がドキュメントにない。`mb init` の再実行は既存 Secret を再利用して再出力する（`install.go:264-280`）ほか、`kubectl -n motherbase get secret motherbase-secrets -o jsonpath='{.data.bootstrap-token}' | base64 -d` が可能。
- 具体修正:
  - UI 文言を「`mb init` が出力したブートストラップトークン」「初期管理者作成（ユーザー名・8 文字以上のパスワード）」に修正。SetupAdmin 成功後のメッセージを「管理者を作成しました。」に修正。
  - README/docs にトークン再表示コマンドと注意（セットアップ完了後は Bootstrap token は無効、`mb init` 再実行で同じ Secret を再利用）を追記。
  - パスワード確認・要件表示、エラー表示を追加すると UX 改善。

### [HIGH-2] 既定ポート 8080 の衝突と API URL の扱い
- 根拠: CLI 既定 `http://localhost:8080`（`internal/cli/cli.go:37`）、`mb init --host-port` 既定 8080（`cli.go:150`, `install.go:94-96`）、README 例も 8080（`README.md:55-65`）。E2E は衝突回避のため既定 18080 を使う（`scripts/e2e-k3d.mjs:9`）。
- 影響: 8080 は一般的な開発サーバーと衝突しやすい。既存 k3d クラスタを再利用する場合はポートマッピング自体が更新されない（`install.go:159-169`）。カスタム `--host-port` 時は CLI の `--api-url`/`MOTHERBASE_URL` も毎回変える必要がある。
- 具体修正: README で 8080 衝突時の手順（`ss -ltn`/`lsof -i :8080`、`--host-port 18080`、`export MOTHERBASE_URL=http://localhost:18080`）、既定変更の検討、`mb init` 完了出力に CLI 用 `export` 行を含める。E2E の 18080 と `MOTHERBASE_E2E_PORT`（`scripts/e2e-k3d.mjs:19-36`）を README に明記。

### [HIGH-3] k3s インストールの既定が実質動かない／前提条件不足
- 根拠:
  - `mb init --runtime k3s` はイメージを k3s containerd へ取り込まない（`internal/install/install.go:207-239` は apply と rollout のみ。k3d のみ `k3d image import` を実施 `:170-174`）。一方 manifest は既定 `image: motherbase:dev` かつ `imagePullPolicy: IfNotPresent`（`manifest.go:316-342, 345-373`）。ローカル k3s に `motherbase:dev` がなければ ImagePullBackOff になる。`--image` にレジストリイメージを指定する以外の手段（`docker save | sudo k3s ctr images import -` 等）が未文書。
  - k3s のインストール完了メッセージは URL を出さず「Access: Service motherbase-control (LoadBalancer) ... port 80」のみ（`install.go:236`）。ノード IP の調べ方も未記載。
  - k3s は `--install-k3s` で `curl | sh`（`install.go:212`）、root 権限・curl・既存 k3s の traefik 競合が未記載。kubectl 必須（`:216-218`）、既定 kubeconfig `/etc/rancher/k3s/k3s.yaml`（権限）も未記載。
  - 前提条件 README は mise と Docker のみ（`README.md:29-32`）。不足: Docker デーモン稼働、mise PATH 統合、C コンパイラー、ネットワークアクセス、OS/アーキテクチャ。Dockerfile は `@cloudflare/workerd-linux-64` を固定コピー（`Dockerfile:18-30`）しており、**ARM64 ホストでは workerd が動かない可能性が高い**（未検証だが明記必要）。`inotify`/`sysctl` 要件はコード上存在しない（grep で該当なし）ので、ドキュメントに書くべきは上記の実際の制約。
- 具体修正: k3s 用イメージ配布手順（registry push または containerd import）、kubeconfig/権限、Service/ノード IP の確認方法、`--install-k3s` の注意、root 要件、x86_64/Linux 要件を追記。インストーラーに k3s 用 preflight/import オプションと完了 URL 表示を追加。

### [HIGH-4] 公開 URL・S3 署名付き URL・HTTPS/TLS/セキュア Cookie の不整合
- 根拠:
  - `controlPublicURL`: k3d は `http://localhost:<port>`、k3s は **`http://localhost`（ポートなし）**（`internal/install/manifest.go:305-314`）。`MOTHERBASE_PUBLIC_URL` は常にこの値（`:327`）。`MOTHERBASE_SECURE_COOKIES` は installer が設定しない。
  - S3 は `BaseURL` を `PublicBaseURL` から作り、署名付き URL は `baseURL + /s3/...`（`internal/control/control.go:395-405`、`internal/data/s3/s3.go:77-85, 395-420`）。リモートホストや k3s の `http://localhost` ではクライアントから到達不能、Host 署名も不一致。
  - セッション Cookie の `Secure` は `MOTHERBASE_PUBLIC_URL` が https のときだけ自動 true（`internal/app/control.go:169-171`）。HTTP のままリバースプロキシで TLS 終端する場合、`MOTHERBASE_SECURE_COOKIES=true` を手動設定する必要があるが docs に記載なし。`mb init` に `--public-url`/`--secure-cookies` フラグもない（`internal/cli/cli.go:143-154`）。
  - TLS: `gateway.tls`（off/custom/acme）は `control` 起動時に `:8080` リスナー自体を TLS 化する（`internal/control/control.go:448, 586-609`、`internal/gateway/tls.go:54-100`）。k8s manifest の probe は `scheme: HTTP` で 8080（`manifest.go:231-243, 332-336`）なので TLS 有効化で Pod が Ready にならない。Service は 80→8080 のみ、443 マッピングなし（`:399-405`、`install.go:163` の `-p host:80@loadbalancer`）。custom TLS の cert/key ファイルはマウント手段なし、ACME は HTTP-01/TLS-ALPN 用の 80/443 公開が不可能。`features.md:46` / `roadmap.md:10` は ACME を M1 機能として現在形で記載。
  - `MOTHERBASE_PUBLIC_URL` は path 付き不可（S3 が拒否 `s3.go:77-85`）だが、control 側 URL 検証は path を許可（`internal/app/control.go:435-455`）で挙動差あり。
- 具体修正:
  - オペレーターガイドに「ローカル k3d」「リモート k3s」「HTTPS リバースプロキシ」「TLS 終端」別の設定を追加。`MOTHERBASE_PUBLIC_URL`/`MOTHERBASE_SECURE_COOKIES` の意味、`mb init` フラグ化（`--public-url` 等）、k3s の Service/Ingress 手順を記載。
  - TLS を提供するなら installer で Service 443/ホスト 443 マッピング、probe scheme の TLS 対応、cert の Secret マウント、あるいは「アプリ終端 TLS は外部プロキシ推奨、内蔵 TLS/ACME は現状未対応」とドキュメントを明示して roadmap の M1 記載を修正。
  - README の「S3 署名付き URL」は現状ローカル限定であること、正しい URL の作り方（`MOTHERBASE_PUBLIC_URL` を外部から見える URL に設定）を明記。

### [HIGH-5] 既存クラスタ/Traefik/アップグレード/削除/バックアップ/PVC の運用未文書
- 根拠:
  - k3d は新規作成時のみ `--k3s-arg --disable=traefik@server:0` とポートマッピングを指定（`internal/install/install.go:159-169`）。既存クラスタ再利用時は検証も更新もしない。k3s は既存クラスタの Traefik を無効化しない（`:207-215` は未導入時のみ `--disable=traefik`）。ポート 80 競合/マッピング欠落の警告なし。
  - `mb init` は冪等を謳い Secret を再利用（`install.go:117-121, 264-280`）するが、同一タグ `motherbase:dev` と `IfNotPresent` のため再ビルドしても Deployment が変わらず新しいイメージが使われない。`mb upgrade` は未実装（features/roadmap に記載）。
  - アンインストール/cleanup コマンドなし。`k3d cluster delete motherbase` や `kubectl delete namespace motherbase` は PVC・control DB・設定・シークレット・アーティファクトを全消去するが警告なし。現行バックアップ/リストア機能は未実装で、手動保全手順もなし。データは PVC `motherbase-data`（既定 5Gi, `manifest.go:201-212`）にあり、`MOTHERBASE_MASTER_KEY` を失うとシークレット復号不能。
  - ワークロード PVC の「削除保護」は MotherBase の prune が annotation `motherbase.dev/deletion-protected=true` の PVC をスキップするだけ（`internal/runtime/k8s/render.go:501-510`、`reconcile.go:586-604`）。`kubectl delete pvc` や namespace 削除では消える。ワークロード削除後も PVC は残り、CLI/UI から一覧・削除不可。
  - `fast` tier は StorageClass `motherbase-fast` を指定（`render.go:34-35, 544-552`）するが、installer は作成せず k3d/k3s 既定の local-path しかないため PVC が Pending になる。永続化ボリュームの mount path は `/data/<volumeName>`（`render.go:527`）、control データは `/var/lib/motherbase` read-only マウント（`render.go:470-483`）。
  - `deploy/k8s/base.yaml` は既定値の参照 manifest だが README からリンクされず、Secret は base64 でない `REPLACE_ME` のまま（install 経由で使う前提が不明）。
- 具体修正: `docs/operations.md` を新設し、既存クラスタの注意、Traefik/ポート、再デプロイ時のイメージ更新（rollout restart 手順）、アンインストールとデータ消去、PVC 一覧/削除（annotation 除去）、バックアップ対象（PVC + `motherbase-secrets` の master-key/internal-secret/bootstrap-token）、リストア未実装の明示、`fast` tier 用 StorageClass 要件を記載。

### [MEDIUM-1] `mise run e2e:k3d` の説明不足
- 根拠: `scripts/e2e-k3d.mjs:9` 既定ポート **18080**（README の 8080 と異なる）、環境変数 `MOTHERBASE_E2E_PORT`（`:19-36, 233`）、前提として `dist/mb`・`dist/motherbase`・k3d・Docker を確認（`:58-67`）、`mise` の依存タスクで build/build:image を実行（`.config/mise.toml:138-141`）、検証内容は init→`/healthz`→`/` に "MotherBase" が含まれるか（`:232-259`）のみ。ログイン/セットアップ/ワークロード/CLI は未検証。クラスタ名は PID 付き `motherbase-e2e-<pid>`、終了時 delete（`:196-215`）。sysctl/inotify 設定は一切ない。
- 具体修正: README に既定ポート 18080、`MOTHERBASE_E2E_PORT`、前提、検証範囲（install/health/UI のみ）、失敗時のログ確認、データが残らないことを追記。

---

## 3. CLI の正確性・操作性・スクリプタビリティ

### [HIGH-6] README のコマンド例・フラグ・出力契約の不足/誤り
- 根拠と個別修正:
  - **グローバル**: `--api-url` は `MOTHERBASE_URL`、`--token` は `MOTHERBASE_TOKEN` の env 対応（`internal/cli/cli.go:37-38`、`./dist/mb --help`）。README は `--token` を毎回引数で渡しており、プロセス一覧/シェル履歴に漏れる。env 推奨を明記。
  - **`secret set`**: README `README.md:68` は値なしで実行不能。`--value` か `--stdin` が必須（`cli.go:592-607`）。`--stdin` は改行を含めそのまま保存する（`io.ReadAll` を trim しない）ので `echo` ではなく `printf %s` を案内。秘密値の `--value` は argv 露出に注意。
  - **`rollback`**: `--generation` は任意、0/未指定で直前世代、明示値で指定世代（`cli.go:95-98`、`artifacts.go:203-253`）。README は必須のように見える。
  - **`push`**: `-f`, `-m`, `--no-artifacts`, `--base-revision`, `--force`, `--dry-run` が未記載（`cli.go:64-71`）。`--force` の help は "Force the push on revision conflict." だが、サーバーでは DB 削除保護遷移の bypass にも `Force` を使う（`internal/control/config_server.go:360-365`、`configspec/validate.go:613-645`）。ドキュメントと help を「revision conflict と削除保護遷移の両方を強制」に修正。
  - **`diff`**: `-f`, `--exit-code` 未記載（`cli.go:58-61`）。CI では `--exit-code` が便利。
  - **`pull`**: `-o`, `--stdout` 未記載（`cli.go:73-77`）。正規化 YAML が返り、デフォルト値が補完されコメントは失われる（`config_server.go:345-349` は Canonicalize した YAML を保存）。この往復仕様を明記。
  - **`status`**: `--json` は唯一の JSON 出力（`cli.go:79-82, 504-511`）。列・field の説明なし。`artifacts list`/`secret list`/`token list`/`rollback`/`push` はテキストのみ。スクリプト向けにグローバル `--json` と構造化出力を追加し、exit code（0=成功、1=エラー、`diff --exit-code` で差分あり=1）を文書化。
  - **`token`**: `--role`（admin/operator/viewer、既定 operator）、ID 指定 revoke が未記載（`cli.go:122-141`）。admin のみ実行可能。secret は一度のみ表示（stderr に警告 `cli.go:722`）。
  - **`schema`**: ローカル生成で認証不要（`cli.go:283-297`）。README 例は `--token` 付きで不要な誤解を与える。
  - **`init`**: `--name`, `--namespace`, `--kubeconfig`, `--dry-run`, `--skip-image-import`, `--install-k3s` が未記載（`cli.go:143-154`）。`--dry-run` は stdout に **ランダム生成された Secret（master-key 等）を含む manifest** を出力（`install.go:138-146`、`manifest.go:45-58`）するので、ログ共有に注意。
  - **その他**: `mb` は無引数で `--help` を出すが exit 0（`cli.go:193-217`）。`--help` に `MOTHERBASE_URL`/`MOTHERBASE_TOKEN` は表示されるが、CLI のトークン要件は全 API コマンドで `clientsFor` が先に検査するため、設定ファイル検証より先に "token is required" になる（`cli.go:279-281, 403-415`）。オフライン検証コマンドの追加または順序改善を検討。
  - **ログ CLI なし**: ログは Web UI (`logs` 画面) / Connect のみ。オペレーター向けに `mb logs`（履歴/フォロー）があると `kubectl logs` 依存を減らせる。
  - **ヘルプの冗長性**: `mb init --help` に `--api-url`/`--token` が表示されるが init では使われない（グローバルフラグのため）。混乱の元。

---

## 4. 認証・回復・ロックアウト（オペレーター導線）

### [HIGH-7] パスワード/トークン/パスキー/OIDC の運用手順・回復手順が皆無
- 現状:
  - 管理者ユーザーは初回 1 人だけ自動作成（`SetupAdmin`）。追加ユーザー作成・パスワード変更/リセット・ユーザー一覧・セッション失効の UI/CLI/API はない（`internal/auth/service.go` の AuthService RPC に該当なし、`proto/motherbase/v1/auth.proto:145-160`）。
  - API トークンは `CreateAPIToken`/`ListAPITokens`/`RevokeAPIToken` があるが admin 必須で Web UI 画面なし（前述）。トークン消失時は admin でも CLI から再発行できない（ブラウザセッション経由で RPC を直接叩く以外）。
  - セッション TTL 7 日（`internal/auth/service.go:35`）。期限切れ後は再ログイン必要。パスワード忘れ時の回復手順なし。Bootstrap token はセットアップ完了後は無効。データディレクトリの `control.db` 削除以外にリセット手段がなく、全設定・秘密・アーティファクトを失う。
  - パスキー: 登録 API は admin 必須（`internal/auth/passkey.go` の `PasskeyRegisterBegin` で `requireAdmin`）、Web UI はログインボタンのみ（`apps/web/src/screens/auth-screen.tsx:254-268`、`apps/web/src/_passkey.client.ts:9-34` はログインのみ）。**Web UI からパスキー登録できない**。有効化には `auth.builtin.passkey` の rp_id/rp_name/origins 設定と、API 直接呼び出しが必要で未文書。
  - OIDC: ログインボタンはあるが、issuer_url/client_id/client_secret_ref/redirect_url/allowed_emails の設定手順、secret 登録、ユーザー自動プロビジョニング/許可ルール、コールバック URL、エラー対処が未文書（`internal/auth/oidc.go`）。UI に OIDC 設定画面なし（YAML のみ）。
  - 2FA（TOTP 等）は未実装。回復コードもなし。
  - Perimeter モード: Cloudflare Access JWT / Tailscale ヘッダを信頼し、認証ユーザーを **RoleAdmin** として扱う（`internal/auth/perimeter.go:61-119, 121-143`）。trusted_cidrs/trusted_proxies 設定ミスで全リクエストが匿名になる。設定ガイドなし。
  - `auth.builtin.password_enabled: false` にすると UI のパスワードログインが消える（`auth-screen.tsx:211-253`）。OIDC/Passkey が未設定のまま false にするとロックアウトする。注意書きなし。
  - 管理者作成後の Bootstrap token ローテーション手順なし（Secret に残存）。`mb init` 再実行は既存 Secret を再利用する（`install.go:264-280`）。
- 具体修正: `docs/authentication.md` とリカバリ節を作成:
  - 初回セットアップ、パスワード要件、API トークン発行/失効、ロール（admin/operator/viewer）の権限差（`internal/mesh/authorizer.go:180-188`）。
  - パスワード忘れ時の復旧手順（現状: data PVC 初期化で全消失する旨の警告、将来のリセット機能）、秘密鍵 (`MOTHERBASE_MASTER_KEY`) 紛失時の影響。
  - パスキー登録手順（UI 実装後は画面操作、現状は API 手順）、OIDC 設定例、Perimeter 設定と信頼境界、`password_enabled` 無効化の注意。
  - Bootstrap token の保管/再取得/ローテーション方法。
  - UX: Web UI にトークン管理・ユーザー管理/パスワード変更・パスキー登録画面、CLI にログイン/トークン発行導線を追加。

---

## 5. アプリケーション開発者契約（最重要の欠落領域）

現行の契約情報は `internal/runtime/protocol/protocol.go:87-99`、`internal/runtime/pod/run.go:31-41`、`internal/runtime/isolate/*.go` の Go doc comment と `proto/*.proto` の一部コメントに散在するのみで、README/docs には実質何もない。**`docs/app-contract.md` と実行可能な最小サンプル（少なくとも JS isolate / Wasm / Go pod / JS pod / OCI 各 1 つ）を追加すべき**。

### [HIGH-8] デプロイ手順・成果物・サンプル・スキーマの不足
- 根拠:
  - `mb push` は config の `workloads.<name>.artifact` を **motherbase.yaml のあるディレクトリ基準**で読み込み、1 ファイルとしてアップロードする（`internal/cli/cli.go:359-389`）。OCI は artifact 不可で `image` 必須（`configspec/validate.go:332-357`）。
  - 成果物アップロードは CLI のみ。Web UI にアップロード画面はなく、workloads 画面は状態・世代一覧・rollback のみ（`apps/web/src/screens/workloads-page.tsx`）。README `README.md:12` は「Web UI ... からそのままデプロイ可能」、features は「CLI / Web UI からの ... アップロード」「GitHub リポジトリ連携」と記載するが、Web UI アップロード/ GitHub 連携は実装なし。
  - サンプルプロジェクト・テンプレート・チュートリアルが一切ない。初期 config は `project:\n  name: motherbase\n  env: prod\n` のみ（`internal/control/control.go:46`）。schema はフィールド型/enum を出すが、**description も default もほぼ無く**、条件付き必須（OIDC/Passkey、trigger 種別ごとのフィールド、binding の排他制約、文字種/名前長、egress 仕様）も JSON Schema に表現されていない（`./dist/mb schema` 出力確認、`internal/configspec/schema.go`）。`README.md:73` の「エディター補完や検証に利用できます」は現状過大。
  - 同じ成果物は digest で冪等（gen を増やさない `artifacts/artifacts.go:79-126`）、生成番号はアップロードごと。rollback は active artifact のみ切替で config revision は変わらない（`config_server.go:857-915`）。
- 具体修正: `docs/app-contract.md` + `examples/` に `motherbase.yaml` とビルド/実行手順を追加（ブラウザから `curl http://localhost:<port>/...` まで）。`mb push` の相対パス、artifact 1 ファイル制約、digest/世代/rollback、schema の限界を明記。Web UI からのアップロードを実装するか README/features を修正。

### [HIGH-9] Binding/Connect/認証の契約が未文書（環境変数・URL・サービス呼び出し・ACL）
- 実装されている契約（コードのみ）:
  - バインディング名 `NAME` は `^[A-Z][A-Z0-9_]*$`（`configspec/validate.go:48, 483-484`）、環境変数は **`MOTHERBASE_BINDING_<NAME>`**（`internal/runtime/protocol/protocol.go:87-99`）。
  - URL 形式: pod は `http://127.0.0.1:<port>/bindings/<NAME>`、isolate (workerd) は nonce 付き `http://127.0.0.1:<port>/bindings/<nonce>/<NAME>`（`internal/runtime/pod/run.go:37-41, 560-571`、`isolate/workerd.go:459-464`、`isolate/proxy.go:113-175`）。アプリは URL を組み立てず必ず env の値を基底 URL として使う必要がある。
  - **リソース Binding**（`resource: databases.main` / `kv.cache` / `buckets.assets` / （未実装の）`crdts.*`/`topics.*`）は、`<bindingURL>/motherbase.v1.SQLiteService/Query` 等の **Connect JSON** を POST する（`protocol.go:89-95`）。JSON フィールドは proto の lowerCamelCase（例 `paramsJson`, `maxRows`, `ttlSeconds`, `expiresSeconds`）、`Content-Type: application/json`、Connect プロトコルのバージョンヘッダーが必要（connect-go ハンドラー）。proto コメントには全 RPC の使用例・エラー形式・認可要件がない。
  - **サービス Binding**（`service: media-worker`, `access: invoke`）は `<bindingURL>` の後ろに **`/internal/invoke/<target>/<path>`** を付けて呼ぶ。Gateway が capability を検証し、呼び出し元の service binding と、呼び出し先 `allow_requests_from` の両方が一致した場合のみプロキシする（`internal/gateway/invoke.go:12-88`、`internal/mesh/authorizer.go:234-281`）。呼び出し先には `X-MotherBase-Caller` が付与される。このパス仕様と「両側 ACL 必須」は docs にない。
  - プロキシは `Authorization`/`Cookie`/`X-MotherBase-*` を除去し、capability token（`mbcap.`、TTL 15 分、`internal/mesh/capability.go:18-19`）を付与する。トークンはプロキシが自動更新する（isolate/pod の `bindingSession`）ため、アプリは `MOTHERBASE_CAPABILITY_TOKEN` を直接使い続けるべきではない（pod では初期トークンを env で受け取るが更新はプロキシ内部、`pod/run.go:37-41, 558-559`）。
  - Gateway は外部リクエストから `Authorization`/`Cookie` を削除して上流へ渡し（`internal/gateway/proxy.go:88-96`）、認証済みユーザー情報ヘッダーも注入しない。`visibility: protected` は「human principal（session/API token/perimeter）を要求するゲート」であり、アプリにユーザー ID が渡るわけではない（`gateway.go:244-262`、`principal.go:60-68`）。internal は外部から 404（`gateway.go:254-256`）。
  - Connect エラーは HTTP ステータス + JSON `{"error":"..."}` 形式のゲートウェイエラーと、Connect エラー JSON が混在。エラー契約未文書。
- 具体修正: `docs/bindings.md` に上記を表形式で記載:
  - binding 種別ごとの基底 URL と呼び出し例（SQLite Query/Exec、KV、S3、service invoke）。
  - Connect JSON の例（JS fetch / Go http / Node）と `Connect-Protocol-Version`、フィールド命名、レスポンス形式、エラーコード。
  - capability のスコープ/更新、`allow_requests_from` と binding の関係、`X-MotherBase-Caller`、ヘッダー剥離、protected の意味と ID 非伝播。
  - 全 Binding の認可（`access: r/rw/invoke`）、未実装リソース（CRDT/Topic）の扱い。

### [HIGH-10] ランタイム別契約・制約・既定値が未文書
- **JS Isolate (`js-isolate`)**（`internal/runtime/isolate/workerd.go:448-500, 303-367`）:
  - 成果物は **単一 ES モジュール**（`worker.js` 固定名で embed）。`export default { fetch(req, env) }` 形式。相対 import / npm 依存 / 複数ファイルは不可（補完で `nodejs_compat` も無効、`compatibilityDate` は `2026-12-17` 固定）。
  - シークレット・`MOTHERBASE_WORKLOAD`・`MOTHERBASE_BINDING_*` は **`env` の text binding** として渡る。`process.env` ではない。カスタム env フィールドは config に存在しない（`handleIsolateRuntimeConfig` は `Env: map[string]string{}`、`internal/control/http.go:222-238`）。
  - **`globalOutbound = "bindingsProxy"`**: すべての `fetch` がローカル binding proxy へ向けられ、`/bindings/...` 以外は 404 になる（`workerd_test.go:215-228`）。つまり `egress: allow` でも JS Isolate から外部インターネットへは出られない。Binding 経由の呼び出しのみ可能。この重大制約は docs にない。
  - 既定: タイムアウト 30 秒、メモリ 256MiB（RSS 監視）、レスポンス最大 4MiB、同時実行 16（超過時 429）、workerd の stdout/stderr はランナーのログ（debug/warn）へ出るだけで Web UI のワークロードログには入らない（`isolate/server.go:31-33, 118-129, 357-361`、`workerd.go:195-203`）。
- **Wasm (`wasm-isolate`)**（`internal/runtime/isolate/wasm.go:77-280`、`testdata/guest/main.go`）:
  - WASI preview1 の **コアモジュール**（component model ではない）。`_start` 必須。リクエストは stdin（body）、処理情報は env `MB_METHOD`/`MB_PATH`/`MB_QUERY`/`MB_HEADERS_JSON`（`map[string][]string` JSON）、シークレットは env、`MOTHERBASE_BINDING_*` も env に注入されるが **WASI preview1 にソケットがなく呼び出せない**（コードコメント `protocol.go:96-97`、`wasm.go:136-141`）。
  - stdout に JSON エンベロープ `{"status":201,"headers":{"Content-Type":"..."},"body":"..."}` または `body_base64` を出力する契約。`status` 省略/0 は 200。ヘッダーは `map[string]string`。不正 JSON/非 0 exit は 502。標準エラーは失敗時ログにのみ出る。メモリ上限はページ数（既定 256MiB、16〜4096 ページ = 1MiB〜256MiB）に丸められる。
  - `features.md:9` は「Wasm（WASI）コンポーネント実行」、README は Binding 自動注入を謳うが、component model もホスト Binding 呼び出しも未実装。**README/features の記述を現状に合わせて修正**し、サンプル（Rust/Go のビルド例、エンベロープ出力例）を追加。
- **Go Pod (`go-pod`)**（`internal/runtime/pod/run.go`、`internal/runtime/k8s/render.go`）:
  - 成果物は単一の `CGO_ENABLED=0` 実行ファイル。ステージング時に 0700 が付与され直接実行。追加ファイル・引数・npm 等は不可（単一 artifact）。
  - **アプリは `0.0.0.0:8080` で HTTP を待ち受ける必要がある**（`render.go:32-33, 311-318, 356-373`: containerPort 8080 固定、Service 80→8080、設定で変更不可）。ヘルスチェックはラッパーではなく Kubernetes 側でもアプリポートへはなく、コンテナに probe がない（wrapper の `/healthz` は localhost の binding proxy ポートのみ）。アプリの起動失敗は Deployment の CrashLoop になる。
  - env: 継承は `PATH`, `HOME`, `TMPDIR` のみ。シークレットは `NAME` と（前世代があれば）**`NAME_PREVIOUS`**、`MOTHERBASE_WORKLOAD`, `MOTHERBASE_GATEWAY_URL`, `MOTHERBASE_CAPABILITY_TOKEN`, `MOTHERBASE_BINDING_<NAME>`（`pod/run.go:544-581`、`internal/secrets/secrets.go:336-349`）。シークレット名に `PATH` 等を指定すると上書きされるリスクあり。
  - stdout/stderr は Web UI ログへ送られ、コンテナログにも echo される（`pod/run.go:236-261, 374-381`）。メモリラッパー監視は既定 256MiB 固定（`memory-limit-bytes` env/flag はあるが manifest から `resources.memory` を反映しない、`internal/app/pod.go:93-97`、`render.go:434-461`）。`resources.memory` を 512Mi にしてもラッパーが 256Mi で kill し得る。Graceful shutdown は SIGTERM 後 10 秒、K8s terminationGracePeriod 35 秒、preStop sleep 2 秒（`pod/run.go:493-495`、`render.go:37-38, 412-418`）。
- **JS Pod (`js-pod`)**（`pod/run.go:222-224`）:
  - 実行は `node <artifact>`。単一 JS ファイルで、`package.json`/`node_modules`/追加依存はアップロード不可（イメージ同梱 Node 24 の組み込み API のみ）。`0.0.0.0:8080` 待受、env は Go Pod と同等。
  - 成果物は `.js` でも media type は octet-stream だが実行は artifact 拡張子に依存しない。
- **OCI Pod (`oci-pod`)**（`render.go:292-325`、`manifest.go` 相当の role）:
  - `image` 必須、`artifact` 禁止。コンテナは pod-wrapper を使わず、イメージの Entrypoint/Cmd をそのまま実行。**binding proxy・シークレット env 注入・capability 自動更新・artifact 展開はない**。注入される env は `MOTHERBASE_WORKLOAD`, `MOTHERBASE_CONTROL_URL`, `MOTHERBASE_DATA_DIR`, `MOTHERBASE_WORKLOAD_TOKEN`（bootstrap token）のみ（`render.go:313-318, 394-409`）。`securityContext` は non-root を強制しない（`render.go:420-431`）。ポート 8080 待受と Service 80→8080 は同じ。rollback 不可（`config_server.go:876-878`）。`architecture.md:50` の「汎用 OCI ... 同等の環境変数・NetworkPolicy」は誤り（同等ではない）。NetworkPolicy は共通で付与される。
- **共通の制約・既定値**:
  - Workload 名 `^[a-z][a-z0-9-]{0,62}$`、binding 名/secret 名は大文字 env 形式、volume 名 DNS label（`configspec/validate.go`）。
  - `replicas` は pod/OCI では有効（既定 1）だが isolate では無視され status の desired=0（`config_server.go:175-186`）。`resources.cpu` は isolate では未使用、`resources.memory` は isolate のメモリ上限に使われるが pod の wrapper には未反映。
  - isolate では `gpu: true` / `volumes` 不可（`validate.go:291-298`）。
  - Secret は値が空不可、名前 `^[A-Z_][A-Z0-9_]*$`（`internal/secrets/secrets.go:46, 227-246`）。1 シークレットにつき現行と直前の 2 世代のみ保持し、ランタイムには `NAME` と `NAME_PREVIOUS` が渡る。値は Never return、UI で確認不可。
  - 各ランタイムの商標的制約（single file, 8080, single module, no sockets, no component model, globalOutbound）をドキュメント化。

### [HIGH-11] トリガー/データ機能の「受け入れるが実行されない」問題
- 根拠:
  - `configspec` は `triggers.type` として `http, cron, once, queue, topic, crdt` を検証して通す（`internal/configspec/validate.go:400-446`、sample でも `queue` 等をテスト `parse_test.go:9-80`）。しかし実行されるトリガーは HTTP のルートマッチのみ（`internal/control/routing.go:85-183`）。cron/once/queue/topic/crdt のスケジューラ・キュー・Pub/Sub 実装はなく、`internal/runtime/k8s` も CronJob/Job をレンダリングしない（RBAC にも batch jobs なし `manifest.go:132-161`）。
  - 同様に `crdts`, `topics`, `databases.*.pitr`, `databases.*.deletion_protection` の一部（削除保護は config 遷移のみで実ファイル削除は別 RPC/UI）、`crdts.auth_hook`/`on_update_topic` は保存されるが機能しない。`buckets` の画像変換/公開配信、`static hosting`、`webhook`、`LLM gateway` も実装なし（grep・go.mod で該当パッケージなし）。
  - 設定が成功して status が `deployed` になるため、オペレーターは「動いているが反応しない」と誤認する。`features.md`/README/architecture はこれらを現在形で説明。
- 具体修正: 未実装トリガー/リソースは検証エラーまたは警告（`unsupported trigger type`）にするか、ステータスに `unsupported` を出す。ドキュメントは「設定スキーマ上は受理するが実行はされない」と明記、または将来機能表へ分離。`features.md` の M2/M3 項目を「予定」と明示。

### [HIGH-12] データ API の開発者向け仕様が不明
- 根拠:
  - SQLite: `Query` は単一読み取り文のみ、`Exec` は単一書き込み文、`params_json` は位置パラメータ JSON 配列、BLOB は `{"$base64":"..."}`、`Query` の既定 maxRows 500/上限 1000、`rows_json` は行ごと JSON 配列文字列（`proto/motherbase/v1/sqlite.proto:37-52`、`internal/data/sqlitedb/sql.go`、`sqlitedb.go:372-457`）。FTS5/sqlite-vec は全 DB の接続初期化で常に登録される（`sqlitedb.go:257-263`）が extensions 設定はメタデータのみ。PITR/ブランチ/マイグレーション/自動ロールバックは未実装。削除保護は `DeleteDatabase(force)` と config 遷移のみ。`Query`/`Exec` の認可は binding access 由来。
  - KV: in-memory（プロセス再起動で消失）、`ttl_seconds`、lease の fencing_token/renew/release。認可は `kv:<name>` の `read/write`（binding `r/rw`）。TTL の単位・既定なし等の説明が docs にない（`proto/motherbase/v1/kv.proto`）。
  - S3: `buckets` 宣言名のみ（バケット作成 RPC なし）、オブジェクト最大 512MiB、パス `/s3/<bucket>/<key>` の AWS SigV4 パススタイル、`CreateSignedURL` は GET/HEAD/PUT、既定 900 秒・最大 604800 秒（`internal/data/s3/sigv4.go:25-29`、`s3.go:333-344`）。アクセスキーは `motherbase` 固定だが secret は internal-secret 由来でアプリに配布されないため、アプリからは Connect RPC (`/motherbase.v1.S3Service/...`) かバインディング経由の署名 URL 発行を使う（AWS SDK 直結は現実的でない）。この利用方法 docs なし。`features.md` の画像変換は未実装（Web UI の S3 画面は一覧/アップロード/署名 URL 取得を提供）。
  - ログ: Connect の `WatchLogs` サーバーストリーム（WebSocket ではない、`internal/logging/service.go:105-...`、`proto/logs.proto:34-44`）。workerd の stdout/stderr はワークロードログに入らず、Wasm の stderr も成功時は破棄。フィルタ/保留件数等の説明なし。
- 具体修正: 各データサービスの RPC リファレンス（Q/A 例・制限・認可・持続性）を `docs/data-services.md` に追加。S3 は「S3 互換 HTTP ゲートウェイ」と「Connect RPC」の違い、署名 URL の base URL 要件を明記。未実装（PITR/branching/画像変換等）を明示。

### [MEDIUM-2] 設定リファレンス・既定値・YAML 例の不備
- 根拠:
  - `canonical.go:124-297` の隠れた既定値: `project.env=prod`, `auth.mode=builtin`, `auth.builtin.password_enabled=true`, `gateway.tls.mode=off`, CORS origins `*` / methods / headers / max_age 600, security headers `X-Frame-Options=DENY`, Referrer-Policy, HSTS=true, rate_limit enabled=true / 20 rps / burst 40, workload visibility=protected, replicas=1, egress=deny, volume type=pvc/tier=standard/lifecycle=persistent/size=1Gi, DB type=sqlite/extensions=[fts5,sqlite-vec]。**既定でレートリミット 20rps と visibility protected が有効**であることが README/docs に一切書かれていない。
  - `architecture.md:93-163` の YAML 例はパース可能だが、`crdts`/`topics`/`queue` トリガー/`pitr`/`fast` tier が未実装、`binding resource crdts.notes` は実行時 404、`features` の topology SSOT も存在しない。`on_update_topic`/`auth_hook` は未検証・未使用。例を読んだ開発者が動くと思い込む。
  - 検証の詳細（`validate.go`）: リソース名 regex、binding/secret/request source 排他、topic/CRDT 参照、HTTP route 重複検出（同一 route 文字列のみでワイルドカード重複は未検出）、egress allowlist は `validEgressEntry` が `*.example.com` を許すが `resolveAllowlist` は DNS 解決時にワイルドカードを処理しない（`render.go:655-697` で LookupHost にそのまま渡る）。Pod の allowlist は push 時の DNS 解決で IP CIDR 化し **TCP 443 のみ** 許可（`render.go:634-648`）。isolate には適用されない。これらは docs になし。
  - シークレット/DB の削除保護: config 遷移チェックは `push --force` で迂回（`configspec/validate.go:613-645`、`config_server.go:363-365`）、`DeleteDatabase` は admin + `force` 必須。UI の DB 削除は `force: false` 固定（`sqlite-page.tsx:237-239`）なので保護 DB は Web UI から消せない（API では可能）。`deletion_protection` の正確な意味と `--force` の副作用を明記。
- 具体修正: `docs/configuration-reference.md`（全フィールド、型、既定値、制約、実行時挙動/未実装、例）を追加。`mb schema` に description/default を追加し、例を「現実に動作する最小構成」と「将来構想」に分離。`--force` の説明を明確化。

---

## 6. ドキュメント間の矛盾・計画/実装ギャップ

### [HIGH-13] README / features / architecture / tech_stack / roadmap が未実装を現在形で記載
- 根拠:
  - `README.md:11-16` の「主な特徴」は Cron/One-off/Queue/Topic/CRDT トリガー、PITR/ブランチング/CRDT (`reearth/ygo`)、GitHub 連携（本文なしだが features）、デュアル認証、CLI/Web UI 同期をすべて現在形で提示。
  - `docs/features.md:5-67` は全項目を能力として現在形で列挙。含まれる未実装/部分実装（コード・go.mod・package.json で確認）:
    - GitHub リポジトリ連携、Web UI からの成果物アップロード（feature:12）
    - カナリア/Blue-Green/PrePost フック（:14）
    - Cron/One-off/Queue/DLQ/リプレイ/テストイベント/トピック Pub/Sub/Webhook 署名/Durable Execution（:18-22）
    - SQLite マイグレーション/ロールバック/ブランチング/PITR（:30-31）
    - 永続 CRDT/ygo/WebSocket・SSE/インスペクタ/更新トリガー（:32-35）
    - S3 画像変換（:37）
    - LLM/AI ゲートウェイ（:39）
    - 静的サイト/SPA ホスティング（:45）
    - カスタムドメイン + ACME 実運用（:46、TLS コードはあるが installer 非対応）
    - HTTP エッジキャッシュ/タグパージ（:47）、TCP/UDP プロキシ（:49）、期限付き共有リンク（:50）
    - エンドユーザー認証 BaaS、メール抽象化/`mb dev` 仮想受信箱（:56-57）
    - チーム RBAC（:58。実装は admin/operator/viewer の 3 ロールのみ、ユーザー管理/チーム概念なし）
    - `mb dev`, `mb types`, `mb db pull`, `mb s3 sync`, 本番 DLQ 再現（:63）
    - 環境分離（Namespace）（:64。project.env は文字列のみで namespace 分離なし）
    - HTTP リクエストログ、分散トレーシング、トポロジー図、テストコンソール、OpenAPI ビューア（:65）
    - 容量逼迫時の自動退避、深夜 VACUUM/GC、メンテナンスモード、Discord/Slack/Webhook 通知、監査ログ（:66。audit 実装なし）
    - バックアップ/リストア、標準形式エクスポート、`mb upgrade`、アプリテンプレート（:67。`mb upgrade` サブコマンドなし `internal/cli/cli.go:36-50`）
  - `docs/architecture.md:43-50` は Edge Gateway に WebSocket/SSE、TCP/UDP、HTTP cache、canary/Blue-Green、分散トレース、エンドユーザー Auth BaaS、チーム RBAC、監査ログ、CRDT/ygo、Durable Execution、S3 画像変換、PITR 等を列挙。`architecture.md:67-70, 82`（トポロジー図 SSOT）も未実装。
  - `docs/tech_stack.md` の未実装行:
    - `chi`（`go.mod` になし。`internal/control/http.go` は `net/http.ServeMux`）
    - `reearth/ygo`（なし）
    - `watermill`（なし）
    - `coder/websocket`（なし。ログは Connect サーバーストリーム `WatchLogs`）
    - `OpenTelemetry Go SDK`（なし、`slog` のみ）
    - `robfig/cron`（なし）
    - `ncruces` の PITR/Litestream 方式統合（`go.mod` に Litestream なし、実装なし）
    - `ui-sdk`, Adobe Spectrum 2, TanStack 群, `@dschz/solid-flow`/`elkjs`, `uPlot`/`@dschz/solid-uplot`（`apps/web/package.json` に依存なし。実際は SolidJS + CSS Modules + CodeMirror 6 + 独自 SVG スパークライン + ハッシュ独自ルーティング）
    - `k8s.io/client-go` の `SharedIndexInformer` によるリアルタイム監視も未使用（Reconcile は都度 API 呼び出し、Observe は Get）
    - WebSocket 行は「リアルタイムログ・CRDT・Pub/Sub に活用」だが現在は未採用。ConnectRPC 行は正しい。
  - `docs/roadmap.md` は M1/M2/M3 の箇条書きのみでチェックボックス/完了/部分実装/未実装の区分・受入基準なし。にもかかわらず Web UI は「MotherBase M1」と表示（`auth-screen.tsx:339`、`shell.tsx:286`）。M1 に含まれる ACME TLS・GPU パススルー等も完全ではない。
  - README の「主な特徴」と features が設計目標のコピーになっており、実装済み範囲（HTTP トリガー、SQLite FTS5/sqlite-vec、KVS、S3 基本、認証基礎、CLI 同期、Pod/Isolate 実行、監視、ログ、シークレット）と未実装範囲が区別できない。
- 具体修正:
  - `docs/status.md` または roadmap 各項目に `[実装済み]`/`[部分実装: 制約]`/`[未実装]` を付け、README/features 冒頭に「現行実装は M1 のサブセット; 未実装項目は roadmap 参照」と明記。features の M2/M3 は「予定」と書き換える。
  - tech_stack の各行を「採用済み」「将来採用予定」に分類し、実装で使っていない行を削除または計画欄に移す。architecture の図/説明も現行実装と将来構想を分ける。
  - Web UI の「MotherBase M1」をビルドバージョンまたは「M1 (partial)」等、誤解を招かない表示にする。
  - README の「GitHub 連携」「Web UI からのデプロイ」等、実装されていない記述を削除または「予定」と明示。

---

## 7. Web UI のコピー・発見可能性

### [MEDIUM-3] UI 文言/ラベルの誤り・未翻訳・画面不足
- 根拠:
  - 認証画面のプレースホルダー「起動ログのセットアップトークン」（`auth-screen.tsx:79`）— 前述のとおり誤り。
  - シークレット画面の名前例「`database_password`」（`apps/web/src/screens/secrets-page.tsx:179-181`）は小文字のためサーバー検証 `^[A-Z_][A-Z0-9_]*$`（`internal/secrets/secrets.go:46, 227-231`）で拒否される。UI にクライアント側検証/説明なし。正しい例は `DATABASE_PASSWORD`。
  - ランタイムラベル `runtimeLabel` は `wasm/container/process/static` のみ変換し、現行ランタイム `js-isolate`/`wasm-isolate`/`go-pod`/`js-pod`/`oci-pod` は生文字列表示（`apps/web/src/_labels.ts:183-205`）。`visibilityLabel` は `private` を変換するが現行値は `protected` なので生の `protected` が表示される（`:207-225`、設定 enum は `public/protected/internal`）。
  - サイドバー/ルートにトークン管理・認証設定・パスキー登録・ユーザー管理・トポロジー図・テストコンソール・OpenAPI ビューア・アプリテンプレート・バックアップ/リストアがない（`_routing.ts`）。README は Web UI 双方向同期や Passkey、デプロイをうたうため期待値とギャップ。
  - セットアップ完了通知「作成したアカウントでログインしてください」（`app.tsx:83-85`）は自動ログインと矛盾。
  - 初回 onboarding/サンプル config/アプリがない。空の初期状態で何をすればいいか UI から分からない。
  - `deploy/k8s/base.yaml` の存在と使い方が README にない（リポジトリ構成表は「k8s マニフェスト」とだけ記載）。
- 具体修正: UI 文言修正（トークン入手先、シークレット名例・検証、ログイン後通知、`protected`→「認証必須」、各ランタイムの表示名）。`apps/web/src/_labels.ts` の古い `wasm/static/private` 分岐を現行 enum に合わせる。トークン管理/認証/パスキー登録画面または「CLI で実行」案内を追加。README に Web UI で可能な操作/不可能な操作の一覧を明記。

---

## 8. 推奨ドキュメント追加・修正（優先順）

### P0（今すぐ README/既存 docs を直す）
1. README クイックスタートを新規 clone で再現可能に: `mise run build` 追加、`mise exec`、必要前提（Docker デーモン, C コンパイラ, Linux/x86_64 注意、ネットワーク）、ポート衝突回避と `MOTHERBASE_URL`。
2. 初回セットアップを正確に記述: `mb init` 出力 → ブラウザで「初期管理者の作成」（Bootstrap token + ユーザー名 + 8 文字以上パスワード）→ 自動サインイン。Bootstrap token はセットアップ専用。トークン再取得法（`mb init` 再実行 or `kubectl get secret ...`）。
3. API トークン取得手順を用意/明記（UI 追加または CLI ログイン実装まで、手順を明示）。`secret set` の例を `--stdin` に修正し、`<token>` を `mb_` API token と定義。`--force`/`--exit-code`/`--json` 等の CLI リファレンスを整備。
4. `docs/operations.md` を新設: k3s のイメージ投入・kubeconfig・URL、リモートホストの `MOTHERBASE_PUBLIC_URL`、HTTPS/リバースプロキシ/TLS/secure cookie の現状制約、既存クラスタ/Traefik、再デプロイ/rollout、アンインストールと全データ削除、PVC 保護の実際、バックアップ対象（PVC + master-key Secret）と未実装の明示、e2e:k3d のポート/環境変数/範囲。
5. `docs/app-contract.md` + `examples/`: 5 ランタイムの成果物形式、単一ファイル制約、8080 固定、env/Binding URL/Connect JSON/サービス invoke パス、JS Isolate の単一モジュール・env binding・`globalOutbound`/外部 fetch 不可、Wasm の stdin/env/stdout envelope・Binding 不可、secrets の `_PREVIOUS`、ボリューム mount path、OCI 制約、既定リソース/タイムアウト/制限、visibility と auth ヘッダー剥離、未実装トリガー/データ機能。
6. `docs/status.md`（または roadmap 改訂）+ features/tech_stack 修正: 実装済み/部分/未実装を明示。README/architecture の現在形の未実装記述を「予定」へ。tech_stack の未使用ライブラリを将来枠へ。

### P1（ドキュメント整備）
7. `docs/configuration-reference.md`: 全フィールド・既定値（特に 20rps rate limit, visibility protected, HSTS, auth default, volume defaults）・制約・未実装項目・実行時の egress 解決 (443/TCP, CIDR)・削除保護/`--force`・`mb pull` の正規化挙動。`architecture.md` の例を「動作する実例」に差し替え、将来例を分離。
8. `docs/data-services.md`: SQLite（単一 read/write 文、params/rows JSON、max rows、FTS5/sqlite-vec）、KV/lease、S3（Connect RPC と `/s3/` SigV4、署名 URL の base URL/期限/最大サイズ）、ログ（Connect streaming、取得範囲の違い）を RPC 例付きで。
9. `docs/authentication.md`: 認証モード、API トークン/ロール、Passkey 登録/ログイン（現状と将来 UI）、OIDC 設定例、Perimeter 設定、パスワード無効化の注意、ロックアウト/パスワード忘れ/秘密鍵紛失時の復旧と注意、Bootstrap token 管理。
10. `docs/troubleshooting.md`: 症状別（Pod が Ready にならない→probe/TLS/パスワード; ImagePullBackOff→k3s image import; 8080 bind 失敗; PVC Pending→StorageClass missing; 401/403→token 種別/role; 429→rate limit/isolate concurrency; 404 external→visibility/internal trigger; JS isolate fetch 404→globalOutbound; secret 保存失敗→name regex; 設定 invalid→`mb diff`/`mb schema`; `mb init` 失敗→kubectl events/logs）。`kubectl -n motherbase logs deploy/motherbase-control` 等の確認コマンドを記載。

### P1（UX/実装側の改善提案 — ドキュメントだけでは解消しない）
11. Web UI に API トークン管理画面（admin）、パスキー登録、パスワード変更/ユーザー管理、可能ならログイン/設定導線。CLI に `mb login`/セッション対応または初期トークン発行手段。
12. `mb init` に `--public-url`/`--secure-cookies`（または環境変数明示）、k3s 用 image import/収束確認、既存クラスタ/port/Traefik の preflight、TLS をサポートするなら 443 マッピング/probe scheme 切替/cert mount、完了時に CLI 用接続情報を出力。
13. `fast` tier 用 StorageClass 作成または「事前作成必須」を明確化。wrapper の `resources.memory` 反映と既定値の開示。
14. 未実装 trigger/CRDT/topic/PITR の設定を拒否または警告、isolate external egress を実装/明示。UI のシークレット名検証・placeholder、runtime/visibility ラベル、セットアップ通知を修正。
15. CLI の全コマンドに `--json` と一貫した exit code、`mb logs`、`--value` 警告、`--stdin` 改行扱いの明記/改善、`secret set` の事前検証。

---

## 9. 主要証拠インデックス

| テーマ | 証拠（パス:行） |
| :--- | :--- |
| Quickstart の build 欠落 | `README.md:36-41,43,53-56`, `.config/mise.toml:21-28,110-112,122-124`, `Dockerfile:15-16` |
| Bootstrap/API token 断絶 | `README.md:58-71`, `internal/auth/service.go:353-402,508-567,569-578`, `internal/cli/client.go:22-53`, `internal/cli/cli.go:690-724`, `apps/web/src/_routing.ts:1-14`, `tests/acceptance/helpers_test.go:314-345` |
| セットアップ UI 文言 | `apps/web/src/screens/auth-screen.tsx:26-124,62-79`, `apps/web/src/app.tsx:83-85`, `internal/install/manifest.go:330`, `internal/app/control.go:184-193,209-211` |
| ポート/API URL/E2E | `internal/cli/cli.go:37,150`, `internal/install/install.go:94-96,159-169`, `scripts/e2e-k3d.mjs:9,19-36,58-67,232-259`, `README.md:47,55-70` |
| k3s image/public URL | `internal/install/install.go:207-239`, `internal/install/manifest.go:305-342,345-405`, `README.md:29-32`, `Dockerfile:18-30` |
| S3/TLS/cookie | `internal/control/control.go:395-405,448,586-609`, `internal/data/s3/s3.go:77-85,395-420`, `internal/app/control.go:89-99,141-171,435-455`, `internal/gateway/tls.go:54-100`, `internal/install/manifest.go:231-243,332-336,399-405` |
| 運用/PVC/バックアップ | `internal/install/install.go:117-121,264-280`, `internal/runtime/k8s/render.go:469-574`, `internal/runtime/k8s/reconcile.go:586-604`, `docs/features.md:67`, `docs/roadmap.md:22-23`, `deploy/k8s/base.yaml` |
| CLI フラグ/contract | `internal/cli/cli.go:53-154,403-466,587-607,690-724`, `internal/cli/format.go:18-50,83-98`, `internal/control/config_server.go:330-365`, `internal/configspec/validate.go:613-645` |
| 認証/回復/Passkey/OIDC/Perimeter | `internal/auth/service.go:31-38,353-402,530-578`, `internal/auth/passwords.go:22`, `internal/auth/passkey.go`（RegisterBegin で requireAdmin）, `apps/web/src/_passkey.client.ts:9-34`, `internal/auth/oidc.go`, `internal/auth/perimeter.go:61-143`, `proto/motherbase/v1/auth.proto:145-160` |
| Binding/connect/invoke | `internal/runtime/protocol/protocol.go:87-99`, `internal/runtime/isolate/proxy.go:113-175`, `internal/runtime/pod/run.go:31-41,544-581`, `internal/gateway/invoke.go:12-88`, `internal/mesh/authorizer.go:180-281`, `internal/gateway/proxy.go:88-96`, `internal/gateway/gateway.go:244-262` |
| JS isolate 制約/globalOutbound | `internal/runtime/isolate/workerd.go:27,195-203,303-367,448-500`, `internal/runtime/isolate/server.go:31-33,118-129,357-361`, `internal/runtime/isolate/workerd_test.go:18-77,215-228` |
| Wasm 契約 | `internal/runtime/isolate/wasm.go:77-280`, `internal/runtime/isolate/testdata/guest/main.go:13-100`, `internal/runtime/protocol/protocol.go:89-97` |
| Pod/OCI/ボリューム | `internal/runtime/pod/run.go:31-41,100-128,183-371,493-495,544-655`, `internal/runtime/k8s/render.go:32-38,292-325,394-461,469-530,532-697` |
| シークレット `_PREVIOUS`/検証 | `internal/secrets/secrets.go:46,227-246,336-349`, `configspec/validate.go:376-389`, `apps/web/src/screens/secrets-page.tsx:179-181` |
| トリガー未実装 | `internal/configspec/validate.go:400-446`, `internal/control/routing.go:85-183`, `internal/runtime/k8s/render.go:265-285`, `internal/install/manifest.go:132-161` |
| 既定値/schema | `internal/configspec/canonical.go:124-297`, `internal/configspec/schema.go` と `./dist/mb schema` 出力（description/default なし）, `docs/architecture.md:93-163`, `internal/configspec/parse_test.go:9-80` |
| UI ラベル/画面不足 | `apps/web/src/_labels.ts:183-225`, `apps/web/src/screens/secrets-page.tsx:179-181`, `apps/web/src/screens/auth-screen.tsx:62-79,338-340`, `apps/web/src/screens/shell.tsx:240-319`, `apps/web/src/_routing.ts` |
| 計画 vs 実装 | `README.md:11-16`, `docs/features.md:5-67`, `docs/architecture.md:43-82`, `docs/roadmap.md:5-31`, `docs/tech_stack.md:7-41`, `go.mod:5-24`, `apps/web/package.json:15-26` |

---

## 10. 監査上の注意

- 変更・実行は行っていない。`./dist/mb` は既存成果物に対して `--help`/`schema`/`version`/`status`（トークンなし）/`secret set`（トークンなし）/`init --dry-run` の読み取り確認のみ実施。
- k3d/k3s 実環境、Docker build、`mise run test`、`e2e:k3d` は制約により未実行。TLS/ACME の probe 不整合、k3s の ImagePullBackOff、ARM64 の workerd はコード/設定からの静的推論であり、実機再現は未実施。ただし根拠は manifest の `imagePullPolicy`/`scheme: HTTP`/Service ポート/`workerd-linux-64` 固定にある。
- git 状態では実装ファイルの多くが未追跡・README/tech_stack が未コミット修改であり、ドキュメントは設計時点のまま実装に追随していない状態と整合する（`git status` 確認）。
