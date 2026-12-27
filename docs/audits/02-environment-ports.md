# 監査レポート 02: ホスト環境・ポート・リソース・衝突安全性

- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 監査日時: 2026-12-20 20:00 JST 頃
- 監査方式: 読み取り専用（リポジトリ/ホストの変更、クラスタ・コンテナ操作、`mb init` / `e2e:k3d` 実行は一切なし）
- 観点: ホスト環境、ポート、リソース、既存プロジェクトとの衝突安全性

## 0. エグゼクティブサマリ

| 深刻度 | 分類 | 所見 |
| :--- | :--- | :--- |
| **High** | 環境状態＋Repo欠陥 | ホストの `0.0.0.0:8080` / `[::]:8080` は別プロジェクト `cutius-dev` の k3d ロードバランサ `k3d-cutius-dev-serverlb` が占有し、HTTP 200 で `cutius` の Web UI を返している。一方、MotherBase は README・CLI・インストーラ・Web dev プロキシの既定をすべて `8080` にしており、`mb init` にポート事前確認がない。既定手順は確実に衝突・誤接続する。 |
| **High** | 環境状態＋Repo欠陥 | `fs.inotify.max_user_instances = 128` が低く、UID 1000 だけで既に 88/128 インスタンスを使用。加えて root 所有の既存 k3d クラスタ `arc` / `cutius-dev` が 2 つ稼働中で、3 つ目の k3s クラスタ作成時に上限へ抵触しやすい。`mise run e2e:k3d` は inotify/sysctl の事前確認も対処もドキュメント化もしておらず、このホストでは一時 sysctl なしで失敗する（ユーザー報告と整合）。 |
| **High** | Repo欠陥 | `mb init` の既存 k3d クラスタ再利用判定が `k3d cluster get <name>` の成功のみ。クラスタの所有権、要求 HostPort の実マッピング、Traefik 無効化、既存 namespace/Secret の所有権を検証しない。別プロジェクトのクラスタ名（例: `cutius-dev` は Traefik 有効）を指定すると、そのクラスタへ MotherBase を適用し、URL 表示やポートを誤る。 |
| **Medium** | Repo欠陥＋環境状態 | `k3d cluster create` は既定でユーザーの `~/.kube/config` を更新・current-context 切替するが、`mb init` はこれを抑止しない。ホストでは存在しない `k3d-mb-verify-1797757787` が current-context として残り、`kubectl` が接続拒否で失敗する。`/tmp/motherbase-kubeconfig-*` に管理者資格情報を含む一時ファイルが 3 個残存。 |
| **Medium** | Repo欠陥 | k3d ポートマッピング `-p <port>:80@loadbalancer` は HostIp 未指定のため `0.0.0.0` と `[::]` の全インターフェースにバインドされる。localhost 専用にできず、他プロジェクト・LAN と衝突する。 |
| **Medium** | Repo欠陥 | e2e スクリプトは既定 18080 固定で空きポート確認なし。現在 18080 は空きなので即時衝突はないが、他プロセスが使えば k3d 作成段階まで進んで生の Docker エラーになる。固定 namespace `motherbase`、PID のみのクラスタ名（stale 再利用・PID 再利用リスク）もある。 |
| **Low–Medium** | Repo欠陥 | `--runtime k3s` では `--host-port` が無視され、LoadBalancer のポート 80 がホストで空いているか事前確認しない。Traefik 無効化は新規インストール時のみで、既存 k3s の Traefik を検査しない。`--install-k3s` は root 権限・ネットワーク・ホスト変更要。 |
| **Low** | 環境（正常） | メモリ 31Gi（空き 21Gi）、ディスク空き 447G、/tmp 空き 13G、24 CPU。Docker は rootful cgroup2 でユーザーは docker グループに所属し操作可能。UID 1000 はマニフェストの `runAsUser: 1000` / `fsGroup: 1000` と一致。k3s/proxy/motherbase イメージはキャッシュ済み。 |

---

## 1. ホスト環境の実測インベントリ

### 1.1 OS・リソース・権限

```text
$ uname -a
Linux deb13dt 6.12.121+deb13-amd64 ... x86_64 GNU/Linux
$ cat /etc/os-release
Debian GNU/Linux 13 (trixie), VERSION_ID="13"
$ id
uid=1000(taikun) gid=1000(taikun) groups=...,985(docker)
$ nproc
24
$ free -h
Mem: 31Gi total, 9.3Gi used, 21Gi available / Swap: 31Gi total, 7.6Gi used, 24Gi free
$ df -h / /tmp /home
/dev/nvme0n1p2 884G, 393G used, 447G free /tmp tmpfs 16G, 3.3G used, 13G free
$ docker info --format ...
ServerVersion=29.10.1 Runtime=runc CgroupVersion=2 SecurityOpt=[apparmor, seccomp, cgroupns] RootDir=/var/lib/docker
```

- `/tmp` は tmpfs 16GiB。空き 13GiB あり、MotherBase の一時ファイル・ビルドには現状十分。
- Docker は rootful（RootDir `/var/lib/docker`）。ユーザー taikun は docker グループに所属し、`docker ps` / `docker inspect` は成功。
- ディスク自体は余裕があるが、`docker system df` で Build Cache 217.5GB（reclaimable 207.3GB）、Local Volumes 41.59GB（14 volumes、すべて active 表示）が存在。既存プロジェクトの残骸であり MotherBase の直接の障害ではないが、ホスト資源は無制限ではない。
- `docker images` には `motherbase:dev`（659MB、約1時間前にビルド）、`rancher/k3s:v1.35.5-k3s1`、`ghcr.io/k3d-io/k3d-proxy:5.9.0`、`node:24.24.0-bookworm-slim` がキャッシュ済み。k3d 既定 k3s イメージ（`k3d version`: `k3s version v1.35.5-k3s1 (default)`）と一致しており、クラスタ作成時のレジストリ取得は不要。`mise run e2e:k3d` の `build:image` は Docker Hub / npm への到達性と BuildKit キャッシュに依存する（キャッシュ済みだが完全オフライン保証はない）。

### 1.2 待受ポート（全 TCP LISTEN）

```text
$ ss -ltn
State Recv-Q Send-Q Local Address:Port
LISTEN 0 4096 127.0.0.1:38787   (workerd, pid 3139241)
LISTEN 0 512  127.0.0.1:38455   (claude, pid 1679445)
LISTEN 0 4096 0.0.0.0:44035     ← k3d-cutius-dev-serverlb -> 6443 (docker-proxy root)
LISTEN 0 512  127.0.0.1:49374   (opencode-cli)
LISTEN 0 4096 127.0.0.1:631
LISTEN 0 512  127.0.0.1:35877   (claude)
LISTEN 0 511  127.0.0.1:36505   (code)
LISTEN 0 4096 0.0.0.0:8080      ← k3d-cutius-dev-serverlb -> 80 (docker-proxy root)
LISTEN 0 4096 0.0.0.0:40945     ← k3d-arc-serverlb -> 6443 (docker-proxy root)
LISTEN 0 50   127.0.0.1:42039
LISTEN 0 4096 [::1]:631
LISTEN 0 4096 [::]:8080         ← k3d-cutius-dev-serverlb -> 80 (IPv6)
```

- `80`, `443`, `8082`, `18080`〜`18099` は**現在すべて空き**（`ss -ltn` の該当行は 8080 のみ）。
- `8080` は **IPv4 0.0.0.0 と IPv6 [::] の両方**で別プロジェクト `cutius-dev` の k3d LB が占有。
- `6443` 自体は空き。既存 k3d クラスタの Kubernetes API は自動選択ポート（`cutius-dev`: 44035、`arc`: 40945）で待受。リポジトリは `--api-port` を指定しないため、k3d が空きポートを自動選択する（固定 6550 等の衝突はない）。

### 1.3 8080 の占有者特定（確定証拠）

```text
$ docker ps -a
k3d-cutius-dev-serverlb  Up 2 days  0.0.0.0:8080->80/tcp, [::]:8080->80/tcp, 0.0.0.0:44035->6443/tcp   ghcr.io/k3d-io/k3d-proxy:5.9.0
k3d-cutius-dev-server-0  Up 2 days  rancher/k3s:v1.35.5-k3s1   (server Cmd: --tls-san ... / Traefik 無効化なし)
k3d-arc-serverlb         Up 2 days  80/tcp, 0.0.0.0:40945->6443/tcp
k3d-arc-server-0/agent-0 Up 2 days  rancher/k3s:v1.35.5-k3s1   (server: --disable=traefik)
angry_galileo            Created    cutius-server:verify-check  (他プロジェクトの残骸)
wonderful_matsumoto      Exited     hello-world (3 weeks)
$ docker port k3d-cutius-dev-serverlb
80/tcp -> 0.0.0.0:8080
80/tcp -> [::]:8080
6443/tcp -> 0.0.0.0:44035
$ docker inspect k3d-cutius-dev-serverlb
HostConfig.PortBindings: {"80/tcp":[{"HostIp":"","HostPort":"8080"}]}
NetworkSettings.Ports:    {"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}]}
$ ps -eo pid,user,args | grep docker-proxy
root 4710 /usr/bin/docker-proxy -proto tcp -host-ip 0.0.0.0 -host-port 8080 -container-ip 172.18.0.2 -container-port 80
root 4719 /usr/bin/docker-proxy -proto tcp -host-ip :: -host-port 8080 -container-ip 172.18.0.2 -container-port 80
$ curl -sS -D - http://127.0.0.1:8080/
HTTP/1.1 200 OK
Content-Type: text/html; charset=utf-8
...
<title>cutius</title>
```

- `lsof -nP -iTCP:8080 -sTCP:LISTEN` は非 root ではプロセス所有者を表示できないため空出力になるが、`docker ps/port/inspect` と `ps`（root docker-proxy）、HTTP 応答で占有者が `k3d-cutius-dev-serverlb` であることは確定。
- `cutius-dev` クラスタの k3d ラベルは `k3d.cluster=cutius-dev`、ネットワーク `k3d-cutius-dev`（172.18.0.0/16）。Traefik は無効化されていない（server 起動引数に `--disable=traefik` なし）。
- `arc` クラスタは `k3d.cluster=arc`、ネットワーク `k3d-arc`（172.19.0.0/16）、Traefik 無効化済み、API 40945。
- 既存 Docker ネットワーク: bridge 172.17.0.0/16、k3d-cutius-dev 172.18.0.0/16、k3d-arc 172.19.0.0/16。新規 k3d は通常空きサブネット（過去の一時ファイルから 172.20.0.0/16 が使われていた）を自動選択する。

### 1.4 kubeconfig・コンテキスト・クラスタ状態

```text
$ k3d cluster list
NAME         SERVERS   AGENTS   LOADBALANCER
arc          1/1       1/1      true
cutius-dev   1/1       0/0      true
$ kubectl config get-contexts
          k3d-cutius-dev           k3d-cutius-dev            admin@k3d-cutius-dev
*         k3d-mb-verify-1797757787 k3d-mb-verify-1797757787  admin@k3d-mb-verify-1797757787
$ kubectl config current-context
k3d-mb-verify-1797757787
$ kubectl --request-timeout=2s get ns
The connection to the server 0.0.0.0:35303 was refused ...
$ k3d cluster get k3d-mb-verify-1797757787
FATA No nodes found for given cluster
$ k3d cluster get motherbase
FATA No nodes found for given cluster
```

- `~/.kube/config`（mtime 18:56）に **存在しないクラスタ `k3d-mb-verify-1797757787`** が残り、しかも current-context になっている。server は `https://0.0.0.0:35303`。`k3d cluster list` に該当クラスタは無い。過去の検証実行の残骸。
- `k3d-cutius-dev` のコンテキストも同じ kubeconfig に存在（`https://0.0.0.0:44035`）。`KUBECONFIG` 環境変数は現在未設定。
- 既定名 `motherbase` のクラスタは現在存在しない。
- `/tmp` に MotherBase 関連の残骸:
  - `/tmp/motherbase-kubeconfig-2139609785` / `-2542864083` / `-2608152726`（各 3062 bytes、mode 0600、18:14〜18:16）。`writeTempKubeconfig` の命名に一致する k3d クラスタ管理者用 kubeconfig が 3 個残存。
  - `/tmp/k3d-hostsfile-*` 4 個（18:10〜18:56）。内容に `k3d-mb-verify...-server-0`、`k3d-motherbase-e2e-...-server-0`、`k3d-mb-verify2...` のエントリがあり、過去の検証・e2e 実行の残骸。
- これらから、過去の実行で e2e クラスタ本体は削除されたが、kubeconfig コンテキストと一時ファイルが完全には掃除されていないことが確認できる。

### 1.5 `/etc/hosts`・sysctl・inotify

```text
$ cat /etc/hosts
127.0.0.1 localhost
127.0.1.1 deb13dt
::1 localhost ip6-localhost ip6-loopback
...
$ PATH=/usr/sbin:/sbin:$PATH sysctl fs.inotify.max_user_instances fs.inotify.max_user_watches fs.inotify.max_queued_events
fs.inotify.max_user_instances = 128
fs.inotify.max_user_watches = 65536
fs.inotify.max_queued_events = 16384
$ find /proc/*/fd -lname anon_inode:inotify ...（非 root で読める範囲＝uid 1000 のみ）
88 instances (すべて uid 1000)
$ find /proc/*/fdinfo ... | grep '^inotify' | wc -l
1376 watches (uid 1000 の読める範囲)
$ grep -RIn inotify /etc/sysctl.conf /etc/sysctl.d /usr/lib/sysctl.d
/usr/lib/sysctl.d/30-localsearch.conf: fs.inotify.max_user_watches = 65536
（max_user_instances を上げる設定は無し）
$ which sysctl
（何も無し。PATH に /usr/sbin /sbin が含まれないため）
$ ls -l /sbin/sysctl /usr/sbin/sysctl
-rwxr-xr-x root root /sbin/sysctl
-rwxr-xr-x root root /usr/sbin/sysctl
```

- `max_user_instances=128` は Debian 既定値のまま。UID 1000 は VS Code、claude-desktop、opencode 等で **既に 88/128（69%）** を使用し、残り 40。watches は 1376/65536 で余裕。
- root 所有プロセスは 394 個あり、既存 k3d クラスタ 2 つ（`k3d-entrypoint ... server/agent` がホスト root として見える）が稼働中。非 root では root の inotify FD を列挙できないが、3 つ目の k3s クラスタを作ると root の per-UID 上限 128 に抵触しやすい。ユーザー報告の「一時 sysctl なしで `mise run e2e:k3d` が失敗」はこの機構と整合する。
- リポジトリ・README・`.config/mise.toml` の e2e タスクには inotify/sysctl の事前確認・要件記述・自動対処がない（`grep inotify|sysctl` は `.agents` の監査スキル内にしかヒットしない）。`/sbin/sysctl` は存在するが一般ユーザーの PATH 外なので、一時対処は `sudo /usr/sbin/sysctl -w ...` か `/proc/sys/...` 書き込みが必要で、素の `sysctl` コマンドは失敗する。

### 1.6 ホスト上のツール・その他

- `k3d v5.9.0`、kubectl 1.37.3、go/node/pnpm は mise で管理。`docker` 29.10.1。
- `k3s` コマンドはホストの PATH 上に未インストール（`which k3s` なし）。
- `helm` は `mise ls` 上は 4.3.3 が入っているが、リポジトリ内で `helm version` を実行すると `mise ERROR No version is set for shim: helm` になる。MotherBase は helm を使用していないため運用影響はないが、将来 helm を使う手順を追加するなら `.config/mise.toml` の tools に固定が必要。
- Docker volumes に 64 hex の anonymous volume が 12 個（2026-12-12 作成）と `k3d-arc-images` / `k3d-cutius-dev-images`。MotherBase の残骸とは断定できないが、ホストのボリュームは 41.59GB 使用。

---

## 2. リポジトリ側のポート・資源配線

### 2.1 既定値一覧

| 場所 | 内容 |
| :--- | :--- |
| `internal/install/install.go:94-96` | `HostPort == 0` → 既定 **8080** |
| `internal/install/install.go:159-169` | `k3d cluster get <name>` が失敗した時だけ `k3d cluster create <name> --wait --timeout 180s -p <port>:80@loadbalancer --k3s-arg --disable=traefik@server:0`。ポート空き確認なし |
| `internal/install/install.go:201` | 常に `URL: http://localhost:<HostPort>` を出力（既存クラスタ再利用時も要求値をそのまま表示） |
| `internal/install/manifest.go:305-314` | k3d の `MOTHERBASE_PUBLIC_URL` を `http://localhost:<HostPort>`。k3s は `http://localhost` 固定 |
| `internal/install/manifest.go:324,333` | control コンテナは `:8080` / containerPort 8080 / probe 8080（Pod 内のみ） |
| `internal/install/manifest.go:353,359` | isolate-runner は `:8082` / containerPort 8082（ClusterIP Service のみ） |
| `internal/install/manifest.go:400,404` | `motherbase-control` は **LoadBalancer** port 80 → 8080、`motherbase-isolate-runner` は ClusterIP port 8082 → 8082 |
| `internal/cli/cli.go:37` | API URL 既定 `http://localhost:8080` |
| `internal/cli/cli.go:150` | `mb init --host-port` 既定 `8080` |
| `internal/cli/cli.go:150` (`--name`/`--namespace`) | cluster 既定 `motherbase`、namespace 既定 `motherbase` |
| `README.md:55,58,61-70` | `./dist/mb init --runtime k3d --host-port 8080 --image motherbase:dev` と `--api-url http://localhost:8080` の連番例 |
| `apps/web/.config/vite.config.ts:24-33` | dev サーバーの `/auth`・`/motherbase.v1` プロキシ先が `http://localhost:8080` 固定 |
| `scripts/e2e-k3d.mjs:9` | `DEFAULT_HOST_PORT = 18080`、`MOTHERBASE_E2E_PORT` で上書き可（整数 1..65535 の検証のみ） |
| `scripts/e2e-k3d.mjs:38-40` | クラスタ名 `motherbase-e2e-${pid}` |
| `scripts/e2e-k3d.mjs:13,79` | namespace `motherbase` 固定 |
| `scripts/e2e-k3d.mjs:58-67` | 前提確認は `dist/mb`・`dist/motherbase` の存在、`k3d --version`、`docker info` のみ。ポート確認・クラスタ名衝突確認・inotify 確認なし |
| `.config/mise.toml:138-141` | `e2e:k3d` は `build` と `build:image` に依存し `node scripts/e2e-k3d.mjs` を実行。sysctl/ポート事前確認なし |
| `deploy/k8s/base.yaml` | `namespace: motherbase` 固定、`MOTHERBASE_PUBLIC_URL: http://localhost:8080`、control LoadBalancer port 80、isolate 8082、Secret/PVC 固定名 |
| `Dockerfile:33` | `EXPOSE 8080 8082`（ドキュメント用途。ホスト公開ではない） |

### 2.2 `mb init` のポート事前確認・失敗時の挙動

- `runK3d` には**ポートの空き確認・利用者特定・分かりやすいエラー**が一切ない。`k3d cluster create` に進むまで衝突に気づかない。
- k3d 自身は `--no-rollback` が既定で無効（自動ロールバック有効）なので、`k3d cluster create` 中にポートバインドが失敗した場合、k3d 側のロールバックに依存する。ただし:
  - エラーは Docker/k3d の生メッセージ（例: Bind for 0.0.0.0:8080 failed: port is already allocated 相当）になり、「別プロジェクトの k3d LB が使っている」「`--host-port` を変えるべき」といった案内は出ない。
  - `runK3d` 自身は、クラスタ作成後の `image import`、`kubectl apply`、`rollout status` が失敗しても作成済みクラスタを削除・ロールバックしない。途中で残る可能性がある（e2e は `finally` で `k3d cluster delete` するが、手動 `mb init` には無い）。
  - k3d 作成がロールバック済みの場合、e2e の `cleanupCluster` が同じ名前で `k3d cluster delete` を呼び「No nodes found」エラーを追加表示する可能性がある（主エラーは保持される）。
- 既存クラスタ再利用時（`k3d cluster get` 成功）:
  - `HostPort` 引数は完全に無視される。既存クラスタの LB ポートマッピングを検査しない。
  - 出力 URL と manifest の `MOTHERBASE_PUBLIC_URL` は要求 `HostPort`（既定 8080）で生成されるため、既存クラスタの実マッピングと食い違う。
  - 既存クラスタが Traefik 有効でも検査しない。Traefik がクラスタ内ポート 80 を占有していると、LoadBalancer Service `motherbase-control` が正しく公開されない/誤ルーティングになる。実際に `cutius-dev` は Traefik 有効。
  - クラスタの所有権ラベル（MotherBase 用の印）を確認しない。別プロジェクトの既存クラスタ名を渡すと、そのクラスタに `motherbase` namespace とリソースを適用する。
  - 既存 `motherbase-secrets` が存在すれば、その `master-key` / `internal-secret` / `bootstrap-token` をそのまま再利用する（`install.go:264-293`）。同一インストールの冪等性としては意図通りだが、別テナント/別プロジェクトの namespace を誤って指した場合は相手の Secret を流用してしまう。
  - namespace、ServiceAccount/Role/RoleBinding/Secret/PVC/Deployment/Service 名はすべて固定（`motherbase`、`motherbase-control`、`motherbase-isolate-runner`、`motherbase-secrets`、`motherbase-data`）。PVC は `storageClass` 未指定でクラスタ既定ストレージクラス依存（k3s local-path 前提）。既存クラスタで名前衝突・既定 StorageClass 不在の検査はない。
  - `kubectl apply` は Namespace オブジェクトも apply するため、既存 cluster に同名 namespace があればラベルを上書きし得る。

### 2.3 e2e スクリプト（`scripts/e2e-k3d.mjs`）

- 既定ポート 18080 は現在空き。`MOTHERBASE_E2E_PORT` で変更可能だが、値の範囲検証だけで、**空きポート確認・自動選択はない**。占有されていれば `runInit` から k3d 作成へ進み、分かりにくい失敗になる。
- クラスタ名は `motherbase-e2e-${pid}`。通常の同時実行では衝突しにくいが、過去の異常終了で同名クラスタが残った場合や PID 再利用時は `k3d cluster get` が成功して古いクラスタを再利用し、最後に削除する。事前の `k3d cluster get` による衝突検出はない。
- シグナルハンドラは `SIGINT`/`SIGTERM` で子プロセス停止＋`k3d cluster delete` を実行するが、`cleanupStarted` により二重実行を防ぐ。`runInit` がタイムアウト（300s）した際は子プロセスを SIGTERM→5s 後 SIGKILL する。Go 側 `mb` は SIGTERM の defer を実行せず終了し得るため、`writeTempKubeconfig` の `/tmp/motherbase-kubeconfig-*` が残る（実測 3 個の残骸と整合）。
- `verifyPrerequisites` はバイナリと k3d/docker のみ。inotify 上限、ポート空き、既存クラスタ名衝突、kubeconfig 退避を確認しない。
- `pollHealthz`/`pollWebUi` は `http://localhost:<port>/...` を叩く。ポートが別プロセスに占有されていると、誤って別プロジェクトの `/healthz` や `/` を確認する可能性もある（status/body が一致すれば誤成功の余地は小さいが、衝突時の診断が悪化する）。
- README は e2e が一時クラスタを作成・削除するとだけ記載し、`MOTHERBASE_E2E_PORT`、inotify 要件、失敗時の残骸や kubeconfig への影響を記載していない。

### 2.4 k3s ランタイム

- `runK3s`（`install.go:207-240`）は `HostPort` を検証するが使用しない。control Service は LoadBalancer port 80 固定のため、ホスト（または k3s ノード）の 80/443 の空き確認はない。
- 新規インストールは `curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC="--disable=traefik" sh -` を実行する。root 権限・ネットワーク・ホストサービス変更を伴い、事前確認や明示的な同意チェックはない。
- 既存 k3s に Traefik が有効な場合の検査・無効化手順・ポート 80 競合検査はない。
- kubeconfig は `opts.Kubeconfig` → `KUBECONFIG` → `/etc/rancher/k3s/k3s.yaml` の順で探索。非 root では `/etc/rancher/k3s/k3s.yaml` は通常 root 0600 で読めず、エラーになる（sudo 前提が README に記載されていない）。このホストには k3s 未導入なので該当経路は未検証だが、ホスト共有環境で `--install-k3s` を実行すると 80/443 を新たに占有し他プロジェクトへ影響する。
- k3s エラー時のロールバックやアンインストール手順はない。

### 2.5 ポート安全性の評価

- **内部ポート（Pod 内 8080、isolate-runner ClusterIP 8082）**: ホストに直接公開されず、k3s/k3d の Service 経由。ホスト 8082 が空いていなくても ClusterIP 8082 自体は衝突しない（別途ホストで 8082 を使うプロセスがあっても影響しない）。ただし `mb` をローカルで直接 `motherbase control` / `isolate-runner` として起動する開発時は既定 `:8080` / `:8082` がホストと衝突する（`internal/app/control.go:31-37`, `isolate.go:21-22`。ローカル control は `:8080` を bind するため、このホストでは即失敗する）。
- **workerd/isolate 内部プロキシ**: `127.0.0.1:0` で空きポートを自動取得（`internal/runtime/isolate/server.go:174`、`workerd.go:137,434`）。ホスト公開なし、競合リスクは低い。
- **k3d LB ポート**: `-p <port>:80@loadbalancer` は HostIp 未指定。Docker は `0.0.0.0` と `[::]` にバインドする（cutius-dev で実証）。ローカル開発用でも LAN 全インターフェースに公開される。`127.0.0.1` に限定する CLI オプションや `[HOST:]HOSTPORT` 指定はない。
- **k3d API ポート**: 未指定で自動選択（40945/44035 の例）。固定ポート衝突はないが、k3d に任せる以上事前にポートを検査/固定できない。
- **公開 URL / isolate-runner URL**: 公開 URL は `http://localhost:<HostPort>` 固定で、別ホスト名・TLS・バインドアドレスを表現できない。`--host-port` が既存クラスタと不整合でもそのまま表示される。isolate-runner URL は in-cluster `http://motherbase-isolate-runner:8082` で安全。
- **DNS/hosts**: `/etc/hosts` は標準のみ。k3d は独自 hostsfile を `/tmp` に生成（残骸あり）。`localhost` は 127.0.0.1/::1 の両方で、k3d LB が両スタックにバインドされるため curl は IPv4/IPv6 どちらも到達可能。

---

## 3. 確認された衝突・リスク詳細

### F-01 [High, 環境＋Repo] 既定 8080 が別プロジェクトに占有され、既定手順・CLI・dev プロキシが誤接続する

- **証拠**: `docker ps/port/inspect`、`ps` の root docker-proxy、`curl http://127.0.0.1:8080/` が HTTP 200 で `<title>cutius</title>`。`ss` で 0.0.0.0:8080 と [::]:8080 が LISTEN。
- **影響**:
  - README の `./dist/mb init --runtime k3d --host-port 8080 --image motherbase:dev` は k3d 作成時にポートバインド失敗する（または k3d ロールバックに依存した不親切なエラーになる）。
  - CLI の既定 API URL `http://localhost:8080` と README の `--api-url http://localhost:8080` は cutius-dev の Web UI に接続し、ConnectRPC は HTML/404 等の不可解な失敗になる。
  - `mise run dev` の Vite プロキシ `/auth`・`/motherbase.v1` は `localhost:8080` へ転送するため、MotherBase が 8080 にいなければ cutius-dev へリクエストが飛ぶ。
- **期待動作**: `mb init` は k3d 作成前に 0.0.0.0/:: の HostPort 空きを確認し、使用中なら「8080 は container `k3d-cutius-dev-serverlb` (project cutius-dev) が使用中。`--host-port <空きポート>` を指定してください」のように明確に失敗し、クラスタを作らない。CLI/README は既定 8080 の衝突を前提に、空きポートの自動選択または明示的な `--host-port` 推奨・例（例: 18080）と `--api-url` 連動を提示する。dev プロキシは `MOTHERBASE_API_URL` 等で設定可能にする。

### F-02 [High, 環境＋Repo] inotify 上限 128 と既存 k3d 2 クラスタにより `e2e:k3d` が失敗する

- **証拠**: `sysctl`（`/usr/sbin/sysctl`）で `fs.inotify.max_user_instances=128`。uid 1000 の inotify FD 88 個（残り 40）。root 所有プロセス 394、既存 k3d クラスタ `arc`（server+agent）と `cutius-dev`（server）が root で稼働。`/etc/sysctl.d` に max_user_instances 設定なし。ユーザー報告では一時 sysctl なしで `mise run e2e:k3d` が失敗。
- **影響**: 新規 k3d クラスタ作成時、k3s server/agent や Pod が fsnotify/inotify を初期化できず k3s が起動失敗し、k3d が 180s 待機後にロールバックして失敗する。`mise run e2e:k3d` は再現性なくマシン状態依存で失敗し、原因が k3s ログを読まないと分からない。UID 1000 側も 88/128 で余裕が少なく、IDE/Node watcher 追加で ENOSPC になり得る。
- **期待動作**: 恒久対処は root で `/etc/sysctl.d/99-motherbase.conf` に `fs.inotify.max_user_instances = 1024`（必要なら `max_user_watches = 524288`）を設定し `sysctl --system` / 再起動。リポジトリ側は `mise run e2e:k3d` / README に前提と設定手順を明記し、e2e スクリプトの preflight で `/proc/sys/fs/inotify/max_user_instances` と現在使用量を検査して、不足時に「上限 128 が低い。`sudo /usr/sbin/sysctl -w fs.inotify.max_user_instances=1024` を実行せよ（PATH に /sbin が無い場合は絶対パス）」と明確に案内して早期に失敗する（自動で sudo/ホスト設定を変更しない）。可能なら e2e は低インスタンス環境向けに k3s の起動待ちタイムアウトを短縮して失敗を早める。

### F-03 [High, Repo] 既存 k3d クラスタ再利用時の所有権・ポート・Traefik 未検証

- **証拠**: `internal/install/install.go:159` は `k3d cluster get` の成否のみで作成をスキップ。`install.go:201` と `manifest.go:310-314` は要求 HostPort をそのまま URL に使用。既存クラスタ `cutius-dev` は Traefik 有効、`arc` は無効。`install_test.go:576` の既存クラスタテストは `cluster get` が成功する fake を返すだけで、ポート不一致・Traefik・所有権を検証していない。
- **影響**:
  - 同名の他プロジェクトクラスタが存在すると、そのクラスタへ namespace `motherbase` を作成し、`motherbase-secrets` が既存なら他プロジェクトの資格情報を再利用し、Deployment/PVC/Service を apply する。既存クラスタに MotherBase 以外の workload が同居し、RBAC/NetworkPolicy の前提も崩れる。
  - LB ポートが要求値と違う場合、表示 URL と実際の公開先が食い違う。
  - 既存クラスタに Traefik が有効だとクラスタ内 80 番を占有し、MotherBase の LoadBalancer Service が期待通り公開されない。
  - 既定クラスタ名 `motherbase` は現在存在しないが、過去失敗や別プロジェクトが同名で作った場合は無言で再利用する。
- **期待動作**: 再利用前に k3d クラスタの Docker ラベルまたは専用ラベルで MotherBase 所有を確認する。要求 HostPort が既存 LB の `80/tcp` マッピングと一致するか（または明示的に一致させる方法）を検査し、不一致ならエラーか警告＋実際の URL を出力する。Traefik 無効化（k3s server の起動引数/ラベル）を検査し、有効ならエラーまたは無効化手順を案内する。既存 namespace/Secret の所有ラベルも確認し、所有不明なら上書き・流用せず拒否する。新規作成クラスタには MotherBase 所有ラベルを付ける。

### F-04 [Medium, Repo＋環境] kubeconfig の副作用・stale current-context・一時 kubeconfig 残骸

- **証拠**: `k3d cluster create --help` の既定は `--kubeconfig-update-default` true、`--kubeconfig-switch-context` true。`install.go:160-165` はどちらも無効化しない。`~/.kube/config` に削除済み `k3d-mb-verify-1797757787` が残り current-context となり、`kubectl get ns` が `0.0.0.0:35303` 接続拒否。`/tmp/motherbase-kubeconfig-*` 3 個（mode 0600、18:14-18:16）が残存。`install.go:242-262` の `writeTempKubeconfig` は defer `os.Remove` のみで、SIGTERM/SIGKILL では削除されない。
- **影響**: MotherBase のインストールや e2e がユーザーの共有 kubeconfig を書き換え、他プロジェクト（cutius-dev 等）の current-context を奪う。e2e 削除後も stale コンテキストが残り `kubectl` 既定操作が壊れる。一時ファイルには k3d 管理者クライアント証明書/鍵が含まれ、異常終了時に /tmp へ残留する（mode 0600 だが掃除されない）。
- **期待動作**: `k3d cluster create` に `--kubeconfig-update-default=false --kubeconfig-switch-context=false` を渡し、インストーラは `k3d kubeconfig get` の内容をメモリ/一時ファイル（可能なら即時削除）で扱う。e2e/インストーラに SIGINT/SIGTERM ハンドラを追加して一時 kubeconfig を削除し、削除時に kubeconfig の該当コンテキストも確実に除去（または最初から書かない）。既存 stale コンテキストの検出・清掃手順を README に記載。

### F-05 [Medium, Repo] k3d LB が 0.0.0.0/:: 全公開、localhost 限定不可

- **証拠**: `-p %d:80@loadbalancer`（HostIp なし）。cutius-dev の `HostConfig.PortBindings` は `HostIp:""`、実際に `0.0.0.0:8080` と `[::]:8080`。ホストの eno1 は 192.168.10.111。
- **影響**: README は `http://localhost:8080` と案内するが、実際は LAN 上の他端末から到達可能。衝突判定も IPv4/IPv6 全インターフェースで行う必要がある。ローカル開発・検証で意図せず外部公開される。
- **期待動作**: 既定を `127.0.0.1:<port>:80@loadbalancer` にするか、`--host-port` とは別に `--bind-address` を設ける。全公開を選ぶ場合のみ明示的フラグ。preflight は実際のバインド先（IPv4/IPv6）で確認する。

### F-06 [Medium, Repo] e2e の固定ポート・クラスタ名・namespace 衝突処理不足

- **証拠**: `scripts/e2e-k3d.mjs:9` 18080 固定（`MOTHERBASE_E2E_PORT` で上書き可）、`parseHostPort` は範囲検証のみ。`verifyPrerequisites` にポート/クラスタ名検査なし。`clusterNameForPid` は PID のみ。namespace `motherbase` 固定。テスト `scripts/tests/e2e-k3d.test.mjs` は parseHostPort と clusterNameForPid のみ。
- **影響**: 18080 を他プロセスが使っていると k3d 作成失敗。古い同名クラスタ（PID 再利用/異常終了）があると再利用し、finally でそれを削除する。ポートが別サービスに占有されていると healthz/WebUI のポーリングが誤った相手を調べる可能性。
- **期待動作**: 実行前に HostPort の空き確認（使用中なら明示エラー、または `0` を渡して k3d/OS に自動選択させて検出したポートを後続に使う。ただし k3d のホストポート自動選択は `-p :80@loadbalancer` 等の挙動確認が必要）。`k3d cluster get` で名前衝突を検出して別名（PID+乱数）または失敗。namespace も一意にするか、既存クラスタ再利用を禁止。テストを追加。

### F-07 [Low–Medium, Repo] k3s ランタイムのホストポート・Traefik・権限前提

- **証拠**: `install.go:207-240` は `HostPort` 未使用、80/443 検査なし。`--disable=traefik` は新規 install コマンドのみ。既存 Traefik 検査なし。`curl https://get.k3s.io` を root で実行。kubeconfig 既定 `/etc/rancher/k3s/k3s.yaml`。
- **影響**: 既存 k3s/他プロジェクトのポート 80 や Traefik と衝突し得る。非 root では kubeconfig 読取不可。ホスト共有環境で `--install-k3s` は systemd サービスと 80/443 を追加し、他プロジェクトへ影響。
- **期待動作**: 実行前に既存 k3s/ポート 80/443/Traefik 状態を確認し、必要なら明確なエラーと手順を出す。`--host-port` を k3s でも Service/公開方法に反映するか、未対応であることを CLI/README に明記。sudo 前提・非root時の kubeconfig 探索を文書化・エラー改善。

### 環境状態のみの所見（Repo欠陥ではないもの）

- 8080 占有、既存 k3d クラスタ `arc` / `cutius-dev`、stale kubeconfig コンテキスト、`/tmp` 残骸、stale コンテナ `angry_galileo` は**ホストの現在状態**。ただし本レポートの推奨は、これらと共存できるよう Repo 側の既定値・preflight・掃除を改善すること。
- `helm` shim のバージョン未設定、`sysctl` の PATH 外、Procps/OS 差異は環境設定。MotherBase の k3d/e2e 手順では `/usr/sbin/sysctl` など絶対パス/`sudo` の案内が必要。
- UID/GID 1000 とマニフェストの `runAsUser: 1000` / `fsGroup: 1000` は一致しており、非 root 実行の不整合は確認されなかった。Docker 権限も正常。メモリ・ディスク・CPU は 1 クラスタ追加に十分（ただし既存 2 クラスタ＋BuildKit キャッシュ 217GB のため無制限ではない）。

---

## 4. 推奨修正と事前確認・テスト

### 4.1 修正優先度

1. **ポート preflight とエラー改善（F-01/F-03/F-06）**
   - Go `install` 層に HostPort 検査を追加（可能なら `net.Listen("tcp", ":port")` の一時バインド、または Linux では `/proc/net/tcp{,6}` / Docker ポート情報で占有コンテナ名も特定）。IPv4/IPv6 両方を確認。dry-run 以外の k3d 作成前に検査し、占有時はコンテナ/プロセス情報付きで失敗。テスト用に `PortChecker` を注入可能にする。
   - 既存クラスタ再利用時は `k3d cluster get -o json` 等で k3d ラベル（所有権）・LB ポートマッピング・Traefik 状態を検査し、要求と不一致なら失敗または明確に警告し実際のマッピングから URL を生成。
   - e2e はポート空き・クラスタ名衝突を事前検査し、`k3d cluster create` の失敗を早期かつ明確にする。`verifyPrerequisites` で名前衝突を検出。
2. **kubeconfig 隔離・一時ファイル清掃（F-04）**
   - `k3d cluster create --kubeconfig-update-default=false --kubeconfig-switch-context=false` を付与し、共有 `~/.kube/config` を変更しない。`writeTempKubeconfig` は SIGINT/SIGTERM ハンドラでも削除する（可能なら `os.CreateTemp` のファイルをプロセス終了時必ず削除）。テストでシグナル/失敗時の残骸なしを確認。
3. **inotify preflight・ドキュメント（F-02）**
   - `.config/mise.toml` の `e2e:k3d` 前に Node/シェルで `/proc/sys/fs/inotify/max_user_instances` と利用可能数を確認する preflight を追加（不足時は早期に失敗し、`/etc/sysctl.d/99-motherbase.conf` の設定例と `sudo /usr/sbin/sysctl -w fs.inotify.max_user_instances=1024` を案内）。README の前提条件・e2e 説明に明記。ホストではテスト前に恒久 sysctl 設定を推奨（本監査では変更していない）。
4. **バインドアドレス・既定値（F-01/F-05）**
   - HostPort の既定を空きポート自動選択または衝突しにくい値にし、README の 8080 例を環境依存として注意書き。`--bind-address` を追加し既定 `127.0.0.1` を選択可能に。CLI 既定 API URL と Vite dev プロキシも環境変数で変更可能にする（例: `MOTHERBASE_API_URL`）。
5. **k3s 前提検査・ドキュメント（F-07）**
   - 既存 k3s/ポート 80/443/Traefik を検査、sudo/kubeconfig 要件と `--install-k3s` の影響を README に明記。`HostPort` 未対応を明示。

### 4.2 追加すべきテスト

- `internal/install`（fake runner）:
  - HostPort 使用中 → `k3d cluster create` が呼ばれず、ポート番号と占有情報を含むエラーになる。
  - HostPort 空き → 従来どおり作成され、IPv4/IPv6 検査が呼ばれる。
  - 既存クラスタ再利用で LB マッピング不一致 → エラーまたは実際のポートで URL 出力。所有権ラベルなし → 拒否。Traefik 有効 → エラー/警告。namespace/Secret が MotherBase 所有でない → 拒否。
  - 作成後 `image import`/apply/rollout 失敗時のロールバックまたは残骸方針のテスト。
  - kubeconfig 一時ファイルが成功・失敗・キャンセル（context cancel）で残らない。`k3d create` 呼び出しに `--kubeconfig-update-default=false` 等が含まれる。
- `scripts/tests/e2e-k3d.test.mjs`:
  - 注入可能なポート検査で占有時に preflight 失敗し `mb init` を起動しない。
  - クラスタ名衝突時に失敗または一意名へフォールバック。
  - inotify 上限不足時に明確なエラー（モックした `/proc/sys/fs/inotify/max_user_instances` 値）。
  - cleanup が未作成クラスタで余計なエラーを出さない。
- ホスト結合テスト（将来的に許可された環境で）:
  - 8080 占有状態で `mb init --dry-run` は成功し、非 dry-run は事前検査で即失敗（クラスタ/コンテナを作らない）。
  - `MOTHERBASE_E2E_PORT=18080` が空きなら e2e 成功、占有時は即失敗。inotify を 128 のまま一時的に再現し、preflight の案内が出ること。
  - SIGTERM 中断後に `/tmp/motherbase-kubeconfig-*`、kubeconfig のコンテキスト、k3d クラスタ/ネットワークが残らないこと。

---

## 5. 参照した主な証拠コマンド（再現用・読み取り専用）

```sh
ss -ltn
docker ps -a --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
docker port k3d-cutius-dev-serverlb
docker inspect k3d-cutius-dev-serverlb --format '{{json .HostConfig.PortBindings}} {{json .NetworkSettings.Ports}}'
docker inspect k3d-cutius-dev-server-0 --format '{{json .Config.Labels}}'
ps -eo pid,user,args | grep docker-proxy
curl -sS -D - http://127.0.0.1:8080/ -o /dev/null
k3d cluster list -o json
kubectl config get-contexts; kubectl config current-context
kubectl --request-timeout=2s get ns
k3d cluster get motherbase; k3d cluster get k3d-mb-verify-1797757787
PATH=/usr/sbin:/sbin:$PATH sysctl fs.inotify.max_user_instances fs.inotify.max_user_watches fs.inotify.max_queued_events
find /proc/*/fd -lname anon_inode:inotify 2>/dev/null | wc -l
find /proc/*/fd -lname anon_inode:inotify -printf '%h\n' 2>/dev/null | ... # uid 1000 集計
free -h; df -h / /tmp; nproc; docker info
ls -l /tmp/motherbase-kubeconfig-* /tmp/k3d-hostsfile-*
grep -RIn -E '8080|8082|18080|HostPort|k3d cluster|KUBECONFIG|inotify|sysctl' internal scripts README.md .config deploy
```

---

## 6. 結論

このホストでは **別プロジェクト `cutius-dev` の k3d LB が IPv4/IPv6 の 8080 を占有しており、MotherBase の既定ポート 8080 は即衝突する**。さらに **inotify `max_user_instances=128` と既存 k3d 2 クラスタにより `mise run e2e:k3d` は事前対処なしで失敗する**。Repo 側にはポート preflight、既存クラスタの所有権/ポート/Traefik 検証、kubeconfig 隔離、一時ファイル掃除、e2e のポート/名前/inotify 検査が欠けている。環境資源（メモリ・ディスク・CPU・Docker 権限・UID 1000 整合）自体は概ね良好であり、まず F-01〜F-03 の preflight/ガード、次に F-04 の kubeconfig/一時ファイル清掃と F-02 の inotify 手順・preflight を実装することが必要。
