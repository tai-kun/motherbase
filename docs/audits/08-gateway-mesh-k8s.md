# 08 Gateway / Zero-Trust Mesh / Kubernetes 監査レポート

- 監査日: 2026-12-20
- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase` (HEAD 時点、読み取り専用)
- 対象範囲: `internal/gateway/`, `internal/mesh/`, `internal/runtime/k8s/`, `internal/runtime/isolate/` のゲートウェイ接続部分, `internal/runtime/pod/` の環境注入, `internal/control/` のルーティング・内部エンドポイント, `internal/install/`, `deploy/k8s/base.yaml`, `internal/configspec/` の検証, `docs/architecture.md` ほか
- 方法: コード精読、Go 標準ライブラリ (go1.27.5) / Casbin v2.135.0 / CertMagic v0.25.6 の実動作確認、既存テストの仕様確認。Kubernetes 実クラスタへの apply / k3d / install は禁止条件により未実施。

---

## エグゼクティブサマリ

最も重大な問題は「ゼロトラスト Mesh の境界そのものが破れ得る」点と「ワークロード Pod にコントロールプレーンのデータディレクトリ全体が読取可能でマウントされている」点です。

1. **全ワークロード Pod / OCI に共有 PVC `motherbase-data` が読み取り専用マウントされ、`control.db`、全 SQLite DB、全 S3 オブジェクト、全ワークロードのアーティファクト、ACME アカウント鍵・TLS 秘密鍵が同一 UID (1000) で読める**。Mesh の Binding ACL・データ分離・protected アーティファクト秘匿・ACME 鍵保護を物理的に迂回できる。
2. **isolate-runner の呼び出しハンドラは `X-MotherBase-Workload` / `X-MotherBase-Artifact-Digest` ヘッダのみを信頼し、自ら `InternalSecret` で制御プレーンから対象ワークロードのシークレットと Capability Token を取得して実行する。isolate-runner に NetworkPolicy が無く Service ClusterIP で全 Pod から到達可能なため、任意の Pod / `egress: allow` ワークロードが Gateway の Capability 検証・ACL・visibility を完全に迂回して任意 isolate ワークロードを起動・呼び出しできる。**
3. **レートリミッタは Authorization ヘッダの Bearer 文字列を検証せずにバケットキーとして使用するため、偽の `Authorization: Bearer <任意文字列>` を毎回変えるだけでレート制限を完全に回避でき、同時に 4096 バケット満杯時の O(n) 走査・正当バケット追い出し攻撃も成立する。**
4. **内部 invoke の ACL 判定はデコード済み `URL.Path` に対して Casbin `keyMatch2` を適用し、ドットセグメント (`/encode/%2e%2e/admin`) やエンコードスラッシュを通す。ACL は `/encode/*` に一致するが上流ルータが正規化すると `/admin` に到達し得る。さらに keyMatch2 は正規表現メタ文字をエスケープせず、`:param` 解釈・不正正規表現による全 invoke 拒否 (fail-closed DoS) もある。**
5. **Pod ワークロードの Deployment には readiness/liveness probe が一切なく、wrapper コンテナは起動直後に Ready 扱いになる。Gateway はアプリが 8080 を listen する前に Service へ転送して 502 を返し、Reconciler も「起動直後 = deployed」と誤判定する。**
6. **control Deployment は RWO PVC をマウントしたまま既定の RollingUpdate 戦略で、rollout 中に同一ノード上で 2 Pod が同時に SQLite データディレクトリへ書き込む (split-brain / DB 破損)。readiness も `/readyz` ではなく `/healthz`。**
7. **TLS (custom/ACME) は制御プレーン単一リスナに適用され、Pod/isolate-runner の既定の内部 URL は `http://motherbase-control` (Service port 80 → 8080) のままなので TLS を有効にすると runtime bootstrap/refresh/isolate config が壊れる。PushConfig で TLS 設定を変更しても稼働中サーバには反映されず、custom 証明書のリロードも無い。**

以下、詳細を重大度別に記載する。

---

## 詳細所見

### F-01 [Critical] 共有データ PVC が全ワークロードへマウントされ、制御プレーン DB・全データ・ACME/TLS 秘密鍵が読める
- **箇所**:
  - `internal/runtime/k8s/render.go:469-483` (`renderWorkloadVolumes`: 全 Pod/OCI に `motherbase-data` を `ReadOnly: true` で `/var/lib/motherbase` にマウント)
  - `internal/control/control.go:311-313` (`artifactStore` を DataDir 直下に配置), `internal/artifacts/artifacts.go:38,163` (`<DataDir>/artifacts/...`)
  - `internal/data/sqlitedb/sqlitedb.go:66,111` (`<DataDir>/databases/*.db`), `internal/data/s3/s3.go:77-79` (`<DataDir>/s3/...`)
  - `internal/control/control.go:277` (`<DataDir>/control.db`), `internal/control/control.go:605-607` (ACME `StorageDir` 既定 `<DataDir>/acme`)
  - `deploy/k8s/base.yaml:211-224,317-333`, `internal/install/manifest.go:316-373` (control と isolate-runner が同一 PVC `motherbase-data` を共有)
  - `internal/control/control.go:135-166` (`DataDir` 0700 owner、install/control は UID 1000)、`render.go:425-427` (wrapper も UID 1000)、`internal/runtime/k8s/render.go:428-430` (OCI は root も可)
- **シナリオ**: 任意の `go-pod`/`js-pod`/`oci-pod` ワークロード内で `/var/lib/motherbase/control.db`、`/var/lib/motherbase/databases/*.db`、`/var/lib/motherbase/s3/objects/*`、`/var/lib/motherbase/artifacts/<他ワークロード>/...`、`/var/lib/motherbase/acme/...` を読み取る。wrapper は UID 1000、control も UID 1000、control が作成するファイルは 0600/0640 owner 1000 が多く、0700 ディレクトリも owner 一致で読める。OCI は root 実行を許容するためさらに容易。
- **影響**: Mesh の Binding (`sqlite:main` read/write 等) の ACL を完全に迂回して全 DB・S3 データを読める。protected ワークロードのアーティファクト (ソース/バイナリ) も他ワークロードから読める。ACME アカウント秘密鍵・証明書秘密鍵も読め、ドメインなりすまし/MITM が可能。データ分離・ゼロトラストの根幹が崩壊する。
- **修正案**: 共有データディレクトリ全体をマウントしない。アーティファクト取得は wrapper が `WorkloadToken` + digest で制御プレーンからストリーム取得するか、ワークロードごとの read-only アーティファクト専用 PVC (`artifacts/<workload>` のみ) を subPath マウントする。ACME ストレージは別ボリューム/別 namespace/別 Pod 権限に分離。可能なら control と workload の UID を分離し、データディレクトリは 0700 owner root/専用 UID にする。
- **テスト案**: `render` の PodSpec に `motherbase-data` 全体マウントが含まれないことを assert。E2E/統合でワークロード UID が `control.db`/他ワークロード artifact/ACME key を open できないこと、wrapper が digest 検証付きで自分の artifact だけ取得できることを確認。

### F-02 [Critical] isolate-runner 直接呼び出しで Capability/ACL/visibility を迂回可能 + NetworkPolicy 欠落
- **箇所**:
  - `internal/runtime/isolate/server.go:290-330` (`handleInvoke`/`serveInvocation`: `X-MotherBase-Workload` と `X-MotherBase-Artifact-Digest` のみで対象を決定)
  - `internal/runtime/isolate/server.go:376-406` (`fetchIsolateConfig` が `InternalSecretHeader` を付けて制御プレーンへ取得)
  - `internal/control/http.go:157-238` (`handleIsolateRuntimeConfig` が secrets と capability token を返す)
  - `internal/runtime/isolate/workerd.go:448-490` (workerd に secrets/capability を注入して実行)
  - `internal/control/routing.go:128-138` (Gateway は isolate へヘッダを付けるだけ), `internal/gateway/proxy.go:88-95` (クライアントの `X-MotherBase-*` は剥がすが isolate-runner 自体は検証しない)
  - `internal/runtime/k8s/render.go:576-604` (NetworkPolicy は pod/OCI のみ。isolate-runner は対象外)
  - `deploy/k8s/base.yaml:245-353`, `internal/install/manifest.go:345-404` (isolate-runner 用 NetworkPolicy なし、Service ClusterIP 8082)
  - `internal/runtime/isolate/server.go:141-156` (`:8082` で全インターフェース listen), `internal/app/isolate.go:105-115`
- **シナリオ**: 同一 namespace の任意 Pod (または `egress: allow` のワークロード) が `http://motherbase-isolate-runner:8082/<任意パス>` へ `X-MotherBase-Workload: <target>` と現在の `X-MotherBase-Artifact-Digest` を付けて直接 HTTP リクエストする。isolate-runner は何の認証もせず制御プレーンから対象の secrets + capability token を取得し、対象の workerd ハンドラを実行する。対象が protected/internal であっても visibility チェック・発信元 Capability 検証・`allow_requests_from` の caller/method/path ACL は一切通らない。`egress: deny` の通常ワークロードは egress NP で isolate-runner へ届かないが、`egress: allow` や任意の非ワークロード Pod、control Pod からは到達可能。
- **影響**: ゼロトラストのネットワーク層・アプリケーション層の両方を迂回。対象ワークロードのシークレットを保持したコードを任意パス/メソッドで起動できるため、情報漏洩・内部 API 不正操作・他ワークロード権限での Binding 呼び出しにつながる。control/isolate-runner に NetworkPolicy が無いため「Pod 間直接通信全面遮断」という docs (`docs/architecture.md:76`) も成立していない。
- **修正案**: isolate-runner の invoke エンドポイントに Gateway との共有シークレット/mTLS/短命トークンを必須化し、クライアント指定ヘッダを其のまま信頼しない (Gateway が署名した workload/digest/capability/caller 情報を検証)。NetworkPolicy で isolate-runner の ingress を control Pod の 8082 のみに制限し、egress も制限。制御プレーン/isolate-runner/namespace の default-deny NetworkPolicy を install manifest に追加。
- **テスト案**: isolate Handler に認証なし/誤ヘッダでアクセスし 401/403 になること。NetworkPolicy に isolate-runner 用 ingress ルール (control Pod のみ) が生成されること。E2E で egress allow ワークロードが isolate-runner に到達できないこと。

### F-03 [High] レートリミット: 不正/任意 Bearer トークンで完全回避、バケット満杯時の CPU/追い出し DoS、内部/ヘルス/SNAT の誤適用
- **箇所**:
  - `internal/gateway/security.go:250-264` (`rateLimitKey`: 構文的に Bearer 2 トークンなら値検証なしで `token:sha256(...)`)
  - `internal/gateway/security.go:304-315` (4096 上限時に毎回 cleanup+evictOldest の O(n) 走査、新しいキーは無条件に作成)
  - `internal/gateway/security.go:318-343` (バケット処理), `internal/gateway/security.go:345-365` (cleanup/evict)
  - `internal/gateway/gateway.go:171-189` (`handleCORS` の preflight は rate limit より前で 204、rate limit は全パス共通で auth 前)
  - `internal/gateway/gateway.go:203-211` (`/internal/invoke/`・`/internal/`・`/healthz`/`/readyz` も rate limit 対象)
  - `deploy/k8s/base.yaml:225-243`, `internal/install/manifest.go:399-401` (control Service `LoadBalancer`, `externalTrafficPolicy` 未指定 = Cluster で SNAT されやすい)
- **シナリオ**:
  1. 外部攻撃者が `Authorization: Bearer x1`、`Bearer x2`… と毎回変えて送る。`bearerToken` は形式のみ確認し認証しないため、毎回新しい `token:<hash>` バケットが作られ、初回は必ず 1 リクエスト許可される。無認証で無制限にレート制限を回避。
  2. 4096 バケット満杯後は新規キーごとに 4096 件の map 走査 2 回 (cleanup + evictOldest) が走る。CPU DoS + 正当な IP/トークンのバケットを追い出し、さらに制限を無効化。
  3. preflight (`OPTIONS` + `Access-Control-Request-Method`) は rate limit 前に 204 を返し、認証も rate limit も受けない (テスト `security_test.go:387-431` が仕様化)。
  4. 既定 20rps/40burst が `/healthz`・`/readyz`・`/internal/runtime/isolate/{workload}` にも適用。isolate-runner は **invoke ごとに** `fetchIsolateConfig` を呼ぶ (`isolate/server.go:313-341,376`) ため、isolate-runner Pod の IP バケット共有で全 isolate ワークロード合計 20rps に制限される。さらに k3s LoadBalancer の SNAT で外部クライアントと kubelet ヘルスチェックが同じ node IP バケットを共有し得るため、外部トラフィックでヘルスチェックを 429 に落とし liveness/readiness 失敗を誘発できる。
- **影響**: レート制限の全面バイパス、CPU/メモリ逼迫、正当バケット追い出し、isolate スループット低下、ヘルスチェック妨害による再起動ループ。
- **修正案**: rate limit キーは (a) 認証成功後の principal (`UserID`/`Role`/`Workload`) と (b) 常にソース IP の組み合わせにする。未認証 Authorization はキーに使わない (認証後または IP フォールバック)。`MaxBuckets` 超過時は O(1) の LRU/リングバッファで追い出し、cleanup は定期 sweep のみ。preflight と `/healthz`/`/readyz`/`/internal/*` の扱いを明示 (内部は別リミッタ/免除、preflight も IP ベースで制限)。LB 配下のクライアント識別は信頼できる proxy 設定 or 接続元で意味のある単位に。`UpdateSecurity` 時にバケットをリセット/新ポリシーへ再評価する仕組みも検討。
- **テスト案**: 異なる偽 Bearer 1000 個で全て 200 にならず IP で 429 になること。4096+1 件で処理時間が線形増加しないこと。preflight がレート制限される/されない仕様を明文化。内部エンドポイントと `/healthz` が公開トラフィックの 429 に巻き込まれないこと。

### F-04 [High] 内部 invoke の ACL パス正規化欠如 + Casbin keyMatch2 の過剰一致/不一致/DoS
- **箇所**:
  - `internal/gateway/invoke.go:12-40` (`EscapedPath` → target/rest を `PathUnescape`、`restPath` はデコード済み、`restRawPath` は生エスケープのまま上流へ)
  - `internal/gateway/invoke.go:62` (`CanInvoke(caller, target, r.Method, restPath)` にデコード済みパスを渡す)
  - `internal/mesh/authorizer.go:34-46` (`keyMatch2(r.path, p.path)`)
  - `internal/mesh/authorizer.go:234-268,324-329` (`validPath` は先頭 `/` と CRLF/NUL のみ検査、regex メタ文字・ドットセグメント・`%`・`:` を許容)
  - `internal/control/routing.go:85-118` (外部トリガーは `/api/*` が `/api` と `/api/a/b` に一致、`/api*` は `/apix` にも一致)
  - `internal/configspec/validate.go:558-585` (`allow_requests_from.paths` は先頭 `/` のみ検証)
- **シナリオ**:
  1. 対象 `media-worker` が `allow_requests_from: [{app: api, methods:[POST], paths:[/encode/*]}]` を持つ。呼び出し元は `POST /internal/invoke/media-worker/encode/%2e%2e/admin` を送る。`restPath` は `/encode/../admin` になり Casbin の `^/encode/.*$` に一致して ACL 通過。上流には `RawPath=/encode/%2e%2e/admin` が渡り、Go `ServeMux` 等が正規化して `/admin` へ到達し得る。`%2f` エンコードスラッシュや `//` も同様。
  2. ポリシー `/api/v1.0/*` は `.` が未エスケープで `/api/v1X0/x` にも一致。`/files/:id` は `:id` がパラメータ扱いになり `/files/secret` に一致。`/api*` は `i*` の正規表現になり `/ap` にも一致し `/api/foo` には一致しない。
  3. ポリシーに `[` 等の不正正規表現があると `util.KeyMatch2` → `RegexMatch` が panic し、Casbin `Enforce` が recover して error を返す。`CanInvoke` は error で false を返すため、**その 1 ルールが混入すると全 target/path の invoke が一律拒否**される (fail-closed DoS、ログも出ない)。
  4. ルーティングの `/api/*` は `/api` に一致するが、Mesh ACL の `/api/*` は `/api` に一致しない (逆方向の不一致)。
- **影響**: ACL で許可されたパス外への到達 (上流正規化依存の認可バイパス)、意図しないパスの許可、設定ミスによる Mesh 全停止。
- **修正案**: パス正規化ポリシーを一元化し、`restPath`/`restRawPath` を `path.Clean` 相当で正規化できるものだけ許可 (`.`/`..` セグメント、`\`、エンコードスラッシュ/バックスラッシュ、`//` を拒否または正規化し、**ACL 判定と上流へ渡すパスを同一表現**にする)。Gateway のルートマッチングも同じ正規化規則を使う。Casbin の `keyMatch2` は使わず、明示的な安全な glob (`*` の定義: セグメント境界/末尾のみ) を実装し、正規表現メタ文字を `regexp.QuoteMeta` するか独自 matcher にする。`validateAllowRequestsFrom` で文法検査し、不正ポリシーは PushConfig 時に拒否。`allow_requests_from` の `*` メソッドとパス `*` の意図を明文化。
- **テスト案**: `/encode/a/../admin`、`/encode/%2e%2e/admin`、`/encode/%2f..%2fadmin`、`/encode//x`、`/encode/`、`/api` (ACL とルートの差)、`/api/v1X0/x`、`/files/:id`、`/api*`、不正 `[` パスを表駆動テスト。上流 (ServeMux と生パスハンドラ双方) で ACL 通過後に許可パス外へ到達しないことを確認。

### F-05 [High] Pod ワークロードに readiness/liveness probe が無く、起動直後に Ready/deployed 扱い
- **箇所**:
  - `internal/runtime/k8s/render.go:287-355` (`renderWorkload`: `Probes`/`ReadinessProbe`/`LivenessProbe`/`StartupProbe` を一切設定しない)
  - `internal/runtime/k8s/render.go:311-325` (`go-pod/js-pod` は `/usr/local/bin/motherbase pod-wrapper`、`oci-pod` は任意イメージ)
  - `internal/runtime/pod/run.go:198-246,299` (wrapper は artifact 取得・copy・child 起動前に Running、`ready` は child 起動後にしか true にならないが `/healthz` `/readyz` は 127.0.0.1 のランダム port `r.proxySrv` のみ; containerPort 8080 では配信されない)
  - `internal/runtime/k8s/reconcile.go:206-243` (ReadyReplicas/UpdatedReplicas のみで判定、crash/ImagePullBackOff は pending)
  - `docs/architecture.md:49-50` (wrapper が Graceful Shutdown/Drain を担う)
- **シナリオ**: Pod 作成直後、container が起動した瞬間に Kubernetes は readiness probe 無しで Pod Ready とし、Service Endpoint に追加する。しかし wrapper はまだ bootstrap/secrets 取得、artifact ステージ、child 起動、child の 8080 listen が完了していない。Gateway は Service へ転送し connection refused → 502。child が 8080 を listen しない/ハングした場合も wrapper プロセスは生き続け Ready のままで、ユーザーには deployed と表示される。rollout 中も新 Pod が即 Ready になり、旧 Pod が生きていても新 Pod に 502 が分散する。ImagePullBackOff/CrashLoop は `ProgressDeadlineExceeded` (既定 600s) まで "waiting for pods" の pending のまま原因が出ない。
- **影響**: デプロイ直後/ロールアウト中の 502 多発、アプリ不健康検知不能、偽の deployed 表示、自動復旧不能 (liveness 無しで wrapper がハング child を放置)。
- **修正案**: wrapper 自体のヘルスエンドポイントを固定 port (例 8081) で listen し、readiness は child の app port 8080 へ接続可能かつ bootstrap 完了を条件にする。`containerPort` 8080 の app 用 readiness/liveness (httpGet or exec) と startupProbe を追加。OCI 用には HTTP `GET /` 等の既定 readiness を設定可能にするか、少なくとも `containerPort` と probe をユーザー設定可能にする。wrapper は child ハングを liveness/watchdog で検出して exit/restart。Reconcile の status は ImagePullBackOff/CrashLoop 等の Pod waiting reason と Deployment conditions を error/pending メッセージへ反映。
- **テスト案**: `Render` で Deployment に readinessProbe/livenessProbe/startupProbe と固定 health port が存在することを assert。実 k8s で child が 8080 を bind する前は Service から失敗/Ready にならないこと、child を停止しても再起動されることを確認。

### F-06 [High] control Deployment が RWO PVC + RollingUpdate で 2 Pod 同時書込み (DB 破損) / readiness が `/healthz`
- **箇所**:
  - `deploy/k8s/base.yaml:112-126,127-224` (PVC ReadWriteOnce + Deployment 既定 RollingUpdate, `replicas:1`)
  - `internal/install/manifest.go:201-213,262-303,316-343` (同様、strategy 未設定、readinessProbe に `healthProbe(8080)` = `/healthz`)
  - `deploy/k8s/base.yaml:195-203` (readiness も `/healthz`)
  - `internal/control/control.go:277-291` (SQLite `control.db` を単一 DataDir で open)
  - `internal/control/http.go:136-146` (`/readyz` は store.Ping を確認するが manifest の readiness は `/healthz` を叩く)
- **シナリオ**: `kubectl rollout restart`/image update 時、Deployment 既定 `maxSurge 25%` (round up = 1) で新旧 2 Pod が同時に存在する。k3s は単一ノードなので RWO PVC を同じノード上の複数 Pod が同時マウント可能 (実際に共有される)。新旧 control Pod が同じ `motherbase-data` の SQLite `control.db` を開き同時に書込み、reconcile/ACME 発行/セッション更新が競合する。readiness は `/healthz` でストレージ未接続でも通るため、新 Pod が SQLite ロック/破損状態でも Service (LoadBalancer) へトラフィックを向ける。
- **影響**: SQLite DB の破損・ロック失敗、設定/監査/セッションの不整合、2 つの control Pod による二重 reconcile (一部リソースの競合更新)。
- **修正案**: control Deployment に `strategy: {type: Recreate}` を設定、または PVC accessMode を `ReadWriteOncePod` (単一 Pod 保証) にして leader election を導入。readinessProbe は `/readyz` に変更 (liveness は `/healthz` のままで可)。`terminationGracePeriodSeconds` が graceful shutdown (15s) をカバーするか確認。install/base 双方を同期 (テストの base 比較も更新)。
- **テスト案**: `RenderManifests` に `strategy.type=Recreate` または `ReadWriteOncePod` が含まれること、readiness path が `/readyz` であることを assert。k3d で rollout 中に control Pod が同時に 2 つ Running にならないことを確認。

### F-07 [High] TLS 有効化で内部 runtime 通信が破綻; PushConfig の TLS 変更未反映; custom 証明書リロード無し; ACME 制約
- **箇所**:
  - `internal/gateway/tls.go:46-132` (単一 `opts.Addr` リスナに TLS を適用; HTTP :80 リダイレクト/challenge ハンドラ無し)
  - `internal/gateway/tls.go:182-192` (`loadCustomTLSConfig` は起動時 1 回ロードのみ)
  - `internal/control/control.go:432-448,586-609` (`srv.tls` は `New()` 時のみ設定、`TLSConfig()` は保存値を返す; `PushConfig` は TLS を更新しない)
  - `internal/control/config_server.go:330-505` (`PushConfig` は spec/security/authorizer のみ適用)
  - `internal/app/control.go:128-170` (`ControlPlaneURL` 既定は in-cluster `http://motherbase-control`)
  - `internal/app/isolate.go:22,82`, `internal/install/manifest.go:354` (isolate-runner の ControlURL は `http://motherbase-control`)
  - `internal/runtime/k8s/render.go:394-399` (Pod の `MOTHERBASE_CONTROL_URL` 既定 `http://motherbase-control` port 80)
  - `deploy/k8s/base.yaml:234-243`, `internal/install/manifest.go:399-401` (Service port 80 → container 8080)
  - `internal/control/control.go:605-607` (ACME `StorageDir` 既定 `<DataDir>/acme`)
- **シナリオ**:
  1. spec で `gateway.tls.mode: acme|custom` を設定して control を再起動すると、control の唯一のリスナ (:8080) が TLS になる。しかし Pod/isolate-runner は `MOTHERBASE_CONTROL_URL=http://motherbase-control` (Service 80 → 8080) で plain HTTP 接続するため TLS ハンドシェイクに失敗し、bootstrap/refresh/isolate config/ログ送信が全て壊れる。ACME 証明書も `motherbase-control` のクラスタ DNS 名では検証できない。
  2. 稼働中に PushConfig で `gateway.tls` を変更しても `srv.tls` は更新されず、`Serve` の listener/TLS は再構成されない (次回再起動まで設定が無視される)。
  3. custom 証明書は起動時ロードのみで、ファイル更新/SIGHUP でリロードされない。
  4. ACME は `AltHTTPPort`/`AltTLSALPNPort`/`ListenHost` 未設定。CertMagic の challenge solver は既定で 80/443 を一時 bind する前提 (CertMagic v0.25.6 solvers.go)。gateway が `:8080` 等の非標準アドレスや、port 80 に別 HTTP サーバがある環境、LB 背後でポート変換される環境では HTTP-01/TLS-ALPN が成立しない。また `validateACMEConfig`/configspec validate は `*.example.com` を許可するが DNS-01 solver 未設定のため取得不能。staging CA/rate limit 回避設定もない。
  5. ACME の既定 StorageDir (`dataDir/acme`) は F-01 の共有 PVC 上にあり、FileStorage の 0700/0600 は同一 UID 1000 のワークロード Pod には効かない。
- **影響**: TLS を有効にすると自己運用の機能が停止する (実質 TLS を有効化できない)。設定変更が無言で無視される。証明書ローテーションは手動再起動必須。ACME 運用が特定構成でしか動かない。秘密鍵がワークロードから読める (F-01)。
- **修正案**: 外部リスナ (例 `:443`/`:8443`) と内部リスナ (例 `127.0.0.1`/専用 `:8080` plain HTTP、NetworkPolicy でクラスタ内のみ) を分離するか、内部も HTTPS にする場合はクラスタ内 CA/証明書を別途用意し `MOTHERBASE_CONTROL_URL` を https に統一。TLS 設定変更を検知して server を graceful 再起動する仕組みを実装。custom 証明書は `GetCertificate` でファイル再読込 (mtime 監視) または SIGHUP 対応。ACME に `AltHTTPPort`/`AltTLSALPNPort`/`ListenHost`/CA (staging 含む)/DNS-01 可否を設定可能にし、起動前に challenge 構成を検証。ACME storage を共有 PVC から分離。install manifest に TLS 用 Service/port と 80→443 リダイレクト/challenge 経路を用意。
- **テスト案**: TLS 有効時に Pod wrapper の bootstrap/refresh と isolate config 取得が成功する統合テスト。PushConfig で TLS を変更した際に稼働サーバへ反映される (再起動 or listener 切替) テスト。custom 証明書ファイル更新後の新規 TLS 接続で新証明書が提示されるテスト。非標準 listen port で ACME 設定エラーになる/Alt ポートで動作するテスト。

### F-08 [High] Kubernetes リソース名衝突 (PVC 名曖昧性・ハッシュ 32bit 切詰め・末尾ハイフン・volumes 名衝突)
- **箇所**:
  - `internal/runtime/k8s/render.go:108-136` (`ResourceName`/`DeploymentName`/`ServiceName`/`NetworkPolicyName`/`TokenSecretName`/`PVCName`)
  - `internal/runtime/k8s/render.go:794-802` (`dnsName`: 63 超で `sha256[:4]` 8 hex = 32bit のみ使用、prefix 54 chars)
  - `internal/runtime/k8s/render.go:134-136` (`PVCName = "mb-"+workload+"-"+volume`、区切りに `-` を使用)
  - `internal/runtime/k8s/render.go:465-483` (`dataVolumeName = "motherbase-data"` を固定追加)
  - `internal/configspec/validate.go:46,278-280` (`resourceNameRE = ^[a-z][a-z0-9-]{0,62}$`: 末尾 `-` を許可; label value/DNS-1123 名として不正)
  - `internal/configspec/validate.go:587-610` (`volumeNameRE` は `motherbase-data` を許可)
  - `internal/runtime/k8s/render.go:706-718` (`workloadLabel: workload` を label value にそのまま使用)
- **シナリオ**:
  1. Workload `a` の volume `b-c` と Workload `a-b` の volume `c` はどちらも PVC 名 `mb-a-b-c` になる。render は同名 PVC オブジェクトを 2 つ生成し、reconcile は後半の workload の PVC を適用/上書き。両 Deployment が同じ PVC を mount し、互いの永続データを読み書きできる (F-01 と同様のデータ分離破壊)。
  2. Workload 名が 63 文字近い場合 `dnsName` の 32bit ハッシュ切詰めで衝突可能。また切詰め結果と、それをそのまま名前とする短い workload (`mb-...` 部分) が一致するよう構成すれば、別 workload の Deployment/Service/PVC/Secret 名を乗っ取れる。PVCName さらに workload 名/volume 名の区切り曖昧性で衝突する。
  3. Workload 名 `foo-` (末尾ハイフン) は configspec/mesh 検証を通過するが、`ResourceName` = `mb-foo-` は DNS-1123 subdomain 不正、`workloadLabel=foo-` も label value 不正。PushConfig は成功するが Kubernetes API が Deployment/Service 等を拒否し reconcile が失敗し続ける。
  4. Volume 名 `motherbase-data` を定義すると固定の data volume と同名になり、PodSpec `volumes` に重複 volume 名が生成され Deployment が拒否される。
- **影響**: 別ワークロードの PVC/Secret/Service の取り違え、データ漏洩・破損、所有権衝突、設定保存後の恒久的 reconcile 失敗。
- **修正案**: リソース名に可逆・一意なエンコード (例: workload 名と volume 名をそれぞれ長さ付き/hex/ハッシュ併記、全体 63 文字内で衝突しない方式、または K8s 名に workload/volume の完全ハッシュを含める) を使い、`Render`/configspec で生成名の衝突を検出してエラーにする。DNS-1123 label 検証を `^[a-z][a-z0-9-]*[a-z0-9]$` (1 文字は別) に修正し、`validateWorkloads` で末尾ハイフン拒否。volume 名に予約語 `motherbase-data` を禁止。`workload_label` は検証済みの DNS label 名にする。
- **テスト案**: 上記の衝突名ペアで config 検証/Render がエラーになること。末尾ハイフン workload が拒否されること。`motherbase-data` volume が拒否されること。Render 出力に重複 kind/name が無いこと。長名 workload の一意性テスト。

### F-09 [High/Medium] Reconcile のエラー握り潰し・リトライ無し・部分適用・初期適用順序による一時的な NetworkPolicy 欠落
- **箇所**:
  - `internal/control/config_server.go:496-504` (`PushConfig` は reconcile エラーをログのみで 200 Changed:true を返す)
  - `internal/control/config_server.go:537-688` (`reconcile` は同期 1 回のみ; `Reconcile` エラー時は statuses を error にするだけ)
  - `internal/control/config_server.go:690-739` (`refreshObservedWorkloads` は List/GetWorkload 時の Observe のみ)
  - `internal/runtime/k8s/reconcile.go:54-113` (逐次 apply、途中エラーで return; rollback 無し)
  - `internal/runtime/k8s/render.go:766-775` (`sortObjects` は kind アルファベット順 → Deployment が NetworkPolicy/Secret/Service より先)
  - `internal/runtime/k8s/reconcile.go:520-606` (prune は Deployment→Service→NetworkPolicy→Secret→PVC の順で削除呼び出し、Pod 終了待ち無し)
  - `docs/tech_stack.md:14` (`SharedIndexInformer` によるリアルタイム監視と記載)
- **シナリオ**:
  - API 一時エラー、DNS 解決失敗 (F-16)、K8s validation エラー、context cancel 等で `Reconcile` が途中失敗すると、途中まで適用された Deployment/Service 等が残り、prune も走らない。`PushConfig` は成功応答を返す。以後の PushConfig/rollback/プロセス再起動まで再試行されず、クラスタは半端な状態のまま。
  - 初回作成時、Deployment が NetworkPolicy/Secret/Service より先に作成される。Pod が即スケジュールされると NetworkPolicy が存在しない (default allow) 時間帯が発生し、Secret 未作成で Pod が CreateContainerConfigError になる。既存 Deployment 更新時に新 Pod が起動しても、Secret/Service/NP の更新は後。
  - Workload 削除時、prune は Deployment の delete を発行して即次へ進む。Pod は preStop 2s + terminationGrace 35s 残るが、その間に Service/NetworkPolicy/Secret を削除するため、停止中 Pod へのネットワーク隔離が消える (fail-open)。Deletion が完了するまで待たない。
  - docs の `SharedIndexInformer` は実装されておらず、Reconcile は PushConfig/起動時のみ、Observe は API 呼び出し時の polling。
- **影響**: 設定 push 成功に見えて実は反映されていない/一部のみ反映。一時エラー後の自動回復なし。起動/更新/削除時の一時的な無防備状態。Pod 強制終了中に Secret/NetworkPolicy が先に消える。
- **修正案**: Reconcile を (1) 事前 render/検証、(2) 依存順 (Secret/PVC/NP/Service → Deployment) で適用、(3) エラー時は呼び出し元へ伝播し少なくとも `PushConfigResponse` に反映 or 非同期 reconcile queue + backoff リトライ (informer/event 駆動) を導入、(4) per-workload 部分適用を許容しつつ desired 状態へ収束させる。Prune は Deployment 削除完了待ち (または Pod selector 失効を待つ) してから NP/Secret/Service を削除、NP は最後。初回作成時も Secret/NP/Service を先に作成。context cancel 時も途中状態を記録して再試行キューへ。
- **テスト案**: 途中で API エラーを注入し、PushConfig がエラーを返す/再試行されること。k8s fake または実クラスタで apply 順序 (Secret/NP/Service が Deployment より先) を検証。pod 削除完了前に NP/Secret が消えないこと。DNS 一時失敗後の自動回復。

### F-10 [Medium] OCI escape hatch が bootstrap/secret/binding/capability 注入を欠く
- **箇所**:
  - `internal/runtime/k8s/render.go:292-325` (`isOCI` は `Image` を直接設定、wrapper/Command/Lifecycle 無し; env は `renderContainerEnv` の 3 値 + `MOTHERBASE_WORKLOAD_TOKEN`)
  - `internal/runtime/k8s/render.go:394-409` (`MOTHERBASE_DATA_DIR`, `MOTHERBASE_CONTROL_URL`, `MOTHERBASE_WORKLOAD`, Secret token のみ)
  - `internal/control/http.go:246-317` (`handlePodBootstrap`: `if workload.Runtime != "go-pod" && workload.Runtime != "js-pod"` → OCI は 404)
  - `internal/control/http.go:319-353` (`handlePodRefresh` も go/js-pod のみ)
  - `docs/architecture.md:50` (OCI でも同等の環境変数・NetworkPolicy を適用すると記載)
- **シナリオ**: `oci-pod` ワークロードを起動すると、コンテナは `MOTHERBASE_WORKLOAD_TOKEN` (bootstrap token) をもらうが、wrapper が居ないため `/internal/runtime/pod/{workload}/bootstrap` を呼んでも runtime チェックで 404。Capability Token、起動時 secrets、Binding 名 (`MOTHERBASE_BINDING_*`)、Gateway ローカル proxy、artifact は一切注入されない。アプリは 8080 を listen するよう設定されていても `PORT=8080` 等の環境変数は提供されない。private image 用 imagePullSecrets/ServiceAccount 設定も無い。docs の「同等の環境変数」は成立していない (Pod wrapper が child に渡す env とも異なる)。
- **影響**: OCI ワークロードは Mesh/データ Binding/Secret を利用できず、実質 HTTP のみの孤立コンテナ。仕様・ドキュメントとの乖離。運用者が bootstrap token を利用して何かを期待しても 404。
- **修正案**: OCI でも (a) sidecar/webhook または起動ラッパーを介して bootstrap/refresh と secrets/binding env を注入する、(b) 少なくとも control の bootstrap エンドポイントを OCI 対応にし、`MOTHERBASE_WORKLOAD_TOKEN` で secrets/capability を取得できるようにし、更新契約 (capability の TTL/refresh) を OCI にも提供する。`PORT`/アプリ port 環境変数、`imagePullSecrets`/ServiceAccount を設定可能に。ドキュメントを実装に合わせる。
- **テスト案**: OCI workload の render に必要な env/ボリューム/ServiceAccount が含まれること、bootstrap が OCI でも成功すること (または明示的にサポート外と文書化)。実 Pod で secrets/Binding/Mesh 呼び出しが可能なこと。

### F-11 [Medium] install の資格情報再利用フォールバックが master key を破壊し得る; Secret ローテーションで既存 Pod が陳腐化
- **箇所**:
  - `internal/install/install.go:264-293` (`resolveCredentials`: `kubectl get secret` のエラーを無視して新規生成、`reuseSecretValue` は欠落/不正キーごとに fallback で新値生成)
  - `internal/install/manifest.go:21-39,184-199` (RenderManifests は毎回新規 Credentials; Secret を data/ で上書き)
  - `internal/control/control.go:298-309` (master key が変わると既存 `secrets` の暗号文を復号できない)
  - `internal/control/control.go:123-127`, `internal/control/control.go:332-335` (WorkloadBootstrapToken / CapabilityManager は InternalSecret に由来)
  - `internal/runtime/k8s/render.go:720-735,434-461` (config hash は WorkloadSpec+Artifact のみ; token を含まない)
  - `internal/runtime/k8s/reconcile_test.go:180-250` (token rotation で hash が変わらないことをテストが仕様化)
  - `deploy/k8s/base.yaml:97-110` (data `REPLACE_ME` は標準 base64 としても不正)
  - `internal/control/control.go:298-304` (MasterKey 未指定時のみ file 生成)
- **シナリオ**:
  1. 再 install/upgrade 時に API 一時エラー・RBAC 不足・JSON 破損で `kubectl get secret` が失敗すると、`resolveCredentials` は新 master key/internal secret/bootstrap token を生成して apply し、既存の暗号化 Secret を復号不能にする。一部キーだけ欠落した場合も、そのキーのみ新規生成して新旧混在の Secret を作る (例: master-key だけ新規、internal-secret は旧)。
  2. 既存クラスタで internal secret をローテーションすると、control の CapabilityManager secret と WorkloadBootstrapToken が変わる。k8s Reconciler は token Secret を更新するが、Deployment template/hash は変わらない (テストで明示) ため既存 Pod は再起動されない。Pod wrapper は古い `MOTHERBASE_WORKLOAD_TOKEN` のまま refresh/bootstrap が 401 になり、既存 Capability Token も失効。Secret の環境変数は Pod 再作成まで更新されない。
  3. `base.yaml` の Secret は `REPLACE_ME` が base64 不正 (length/文字種) で直接 apply 不可。
- **影響**: 誤操作で暗号化データ恒久喪失。ローテーション時に稼働系が 401/503 連鎖。base manifest の参照性低下。
- **修正案**: `resolveCredentials` は Secret が存在するのに取得/デコードできない場合は fail-closed (新規生成して上書きしない)。既存 Secret の必須 3 キーが揃わない場合はエラー。master key ローテーションは明示コマンド (再暗号化付き) のみ。internal secret 変更時は worktree の token 指紋を PodTemplate annotation/hash に含めるか Secret 更新時に Deployment を rollout する。CapabilityManager に旧/新キー併用 (kid 付き) をサポート。base.yaml は placeholder をコメント/削除するか `mb init` 専用と明記し、apply 可能な形にする。
- **テスト案**: `kubectl get` 失敗/部分 Secret で新規値が生成・上書きされないこと。internal secret 変更後に Deployment hash が変わり rollout されること。base.yaml が apply 可能 (base64 検証) であること。

### F-12 [Medium] Gateway の 1xx 応答で security headers/CORS が消える; responseTracker の状態管理欠陥
- **箇所**:
  - `internal/gateway/gateway.go:144-148` (security headers を ServeHTTP 冒頭で一度だけ設定)
  - `internal/gateway/gateway.go:319-346` (`responseTracker`: `WriteHeader`/`Write`/`Flush`/`Hijack`/`Unwrap`)
  - `internal/gateway/proxy.go:50-71` (`ReverseProxy` の `ModifyResponse` は上流ヘッダから gateway ヘッダを削除するが、rw 側の事前設定ヘッダは再付与しない)
  - Go 1.27 `net/http/httputil/reverseproxy.go` の `Got1xxResponse`: `rw.Header()` に 1xx ヘッダをコピー→`rw.WriteHeader(code)`→`clear(h)` でヘッダマップを全消去
  - `internal/gateway/gateway.go:193-201` (`http.MaxBytesReader(w, ...)` に responseTracker を渡す)
- **シナリオ**:
  1. 任意のワークロード (public 等) が上流から `103 Early Hints` を返す。ReverseProxy は 1xx をクライアントへ転送し、その直後 `clear(rw.Header())` を実行するため、事前に設定した `X-Content-Type-Options` / `X-Frame-Options` / `CSP` / `HSTS` / CORS ヘッダが消える。最終 200 応答には上流ヘッダのみが付与され、gateway のセキュリティヘッダ/CORS が欠落した状態で配信される。1xx のヘッダ自体は上流が自由に設定でき、ヘッダ注入ではないが gateway ポリシーが消える。
  2. `responseTracker.WriteHeader` は 1xx (103 等) でも `wroteHeader=true` にする。最終ヘッダ未確定なのに panic recovery が 500 を書かない。逆に `Flush()`/`Hijack()` は `wroteHeader` を立てないため、Flush が暗黙に 200 をコミットした後に panic すると recovery が `writeJSONError(500)` を呼び、既に 200/ヘッダ送信済みのストリームへ JSON を追記する (superfluous WriteHeader + 本文破壊)。Hijack 後も同様。
  3. `http.MaxBytesReader` は `requestTooLarge()` を内部 interface 型アサーションで呼ぶが、responseTracker はその unexported メソッドを持たないため、サイズ超過時に `net/http` server が `requestBodyLimitHit` を認識できず、Connection close/ドレイン抑止が効かない (リクエストボディ残骸の扱いが壊れる)。
  4. responseTracker は `http.Pusher` と `io.ReaderFrom` を実装しない (Push 非対応、`io.Copy` 最適化不可)。`Unwrap` は正しく実装されている。ReverseProxy の SSE/WebSocket は `ResponseController` 経由で Flush/Hijack が機能し既存テストも通るが、上記 1xx/Flush 状態の穴は残る。
- **影響**: 上流ワークロードが 103 を返すだけで Gateway のセキュリティヘッダ/CORS を剥がせる。Flush 後 panic 時の応答破損。MaxBytesReader の接続管理不整合。
- **修正案**: セキュリティヘッダ/CORS は `ModifyResponse` (または responseWriter の WriteHeader 前) で最終応答に必ず再適用する。1xx は `wroteHeader` に数えず、最終 status (>=200) のみ記録。`Flush`/`Hijack` は wroteHeader=true にする。MaxBytesReader には underlying の `ResponseWriter` を渡す (responseTracker ではなく)。Pusher/ReaderFrom を必要に応じて実装/委譲。1xx 転送前に gateway ヘッダを退避/再設定する。
- **テスト案**: 上流が 103 を返してから 200 を返すケースで最終応答に gateway security/CORS ヘッダが 1 つずつ存在すること。handler が Flush 後に panic しても 500 JSON が追記されないこと。1xx の後で panic した場合に 500 が書けること。MaxBytesReader 超過時に server が接続を close すること。

### F-13 [Medium] リクエストボディ上限・タイムアウト不足
- **箇所**:
  - `internal/gateway/gateway.go:60-70,93-95,193-201` (`MaxBodyBytes` は Options だが `control.New` (`internal/control/control.go:432-440`) が設定せず 0 = 無制限)
  - `internal/gateway/tls.go:102-107` (`ReadHeaderTimeout` 既定 10s、`IdleTimeout` 既定 120s、`ReadTimeout`/`WriteTimeout` 未設定)
  - `internal/app/control.go:245-250` (`gateway.Serve` にタイムアウト指定なし)
  - `internal/control/http.go:33` (`ArtifactService` のみ `connect.WithReadMaxBytes(256MB)`), 他の Connect ハンドラ (Config/Secret 等) に上限指定なし
  - `internal/control/routing.go:120-145` (`workloadRoute` は `Timeout` を設定しない; gateway `Route.Timeout` は常に 0)
- **シナリオ**: 遅いリクエストボディを送り続ける slowloris (ヘッダは 10s で制限されるがボディは無制限)。巨大な Config Push/Secret/JSON/Connect ボディでメモリ/CPU 消費。上流 Pod が応答しない/ストリーミングを開いたままにすると Gateway は `WriteTimeout` 無しで接続/ゴルーチンを保持し続ける (client 切断まで)。route.Timeout が未設定のため route 単位タイムアウトも無い。
- **影響**: 単一 control Pod のリソース枯渇による全停止、遅い攻撃への耐性不足。
- **修正案**: configspec/Control に max body 上限 (例 1–10MB、artifact のみ別上限) を追加し `gateway.New` に渡す。`ReadHeaderTimeout` に加えボディ読取 deadline/`ReadTimeout` (長時間 SSE は `WriteTimeout` をストリーム用エンドポイントで解除)。`http.Server` の `MaxHeaderBytes` も明示。ルートごとの `Timeout` を spec/既定 (例 30s、streaming は別) から設定。Connect ハンドラにエラー型を 413 にマップする `MaxBytesReader` を共通適用。
- **テスト案**: 上限超過ボディが即 413 になり接続が close されること。遅延ボディのタイムアウト。応答しない上流が route timeout で 504 になりリソース解放されること。匿名巨大 Config Push が拒否されること。

### F-14 [Medium] CORS の Origin 正規化/検証不足、preflight の rate limit/auth バイパス、HSTS の X-Forwarded-Proto 信頼
- **箇所**:
  - `internal/gateway/security.go:71-105` (`allowedOrigins` は TrimSpace のみ、Origin 文字列完全一致)
  - `internal/gateway/security.go:107-162` (`validateHeaderValues`/`hasInvalidHeaderValue` は CR/LF/NUL のみ拒否)
  - `internal/gateway/security.go:190-237` (`handleCORS`: preflight は Origin+OPTIONS+ACRM だけで 204、要求メソッド/ヘッダ検証なし、rate limit/auth より前)
  - `internal/gateway/security.go:183-188` (`requestIsHTTPS` はクライアント由来 `X-Forwarded-Proto: https` を信頼)
  - `internal/gateway/gateway.go:144-174` (security headers/CORS を先に設定、rate limit は CORS の後)
- **シナリオ**:
  - `allowed_origins: ["https://app.example.com/"]` (末尾 slash) や大文字 scheme/host、明示既定ポート `:443` を設定しても、ブラウザが送る正規化 Origin (`https://app.example.com`) と完全一致せず CORS が効かない。逆に config 検証はこのような不正/非正規 Origin を受理する。Origin に空白を含む設定も Trim で消える。
  - `AllowedMethods`/`AllowedHeaders` に `*` や無効 token を含んでも検証されず、Allow-Credentials と `*` の組み合わせで CORS が壊れる。
  - preflight は rate limit 前に 204 を返すため、大量 OPTIONS でレート制限を消費せずリソースを使える (DoS の片翼)。
  - 平文 HTTP に `X-Forwarded-Proto: https` を付けたクライアントは HSTS ヘッダを取得できる (ブラウザは HTTP 上の HSTS を無視するが、プロキシ/キャッシュ/クライアント実装によっては影響)。信頼できる proxy の CIDR 設定なしでヘッダを信頼している。
  - header 値検証は `\v` 等の制御文字を許し、Go のヘッダ書き込み時にエラー/改変され得る。
- **影響**: CORS 設定の無言不動作、CORS ポリシー検証の抜け、preflight 経由のリソース消費、HSTS/ヘッダ設定の信頼境界の曖昧さ。
- **修正案**: 設定時に `url.Parse` で origin を検証・正規化 (scheme 小文字、host 小文字、default port 除去、path/query/fragment 禁止、`*`/`null` の明示扱い)。リクエスト Origin も同じ正規化で比較。AllowedMethods/Headers は token/正規表現で検証。preflight も IP ベースでレート制限 (または独立小リミット)。`X-Forwarded-Proto` は trusted proxies 設定がある場合のみ採用し、無ければ `r.TLS` のみ。ヘッダ値検証を RFC 許容文字に厳格化 (`\t` 含む制御文字拒否)。
- **テスト案**: 末尾 slash/大文字/`:443` origin 設定とリクエストの正規化一致テスト。不正 origin/method/header 設定が PushConfig/UpdateSecurity で拒否されること。preflight 連打が制限されること。XFP 偽装で HSTS が出ない (trusted proxy 未設定時)。

### F-15 [Medium] Proxy の query 再現が Go ReverseProxy の `cleanQueryParams` を迂回
- **箇所**: `internal/gateway/proxy.go:51-61,98-108` (`restoreRawQuery` が `pr.In.URL.RawQuery` をそのまま再設定)
  - Go 1.27 `reverseproxy.go` は Rewrite 前に `outreq.URL.RawQuery = cleanQueryParams(outreq.URL.RawQuery)` を実行し、`;` や不正パーセントを含む場合 `url.ParseQuery` で再エンコードする。その直後に `restoreRawQuery` が元の生文字列へ戻す。
- **シナリオ**: クライアントが `?a=1;b=2` や `?x=%ZZ`、10000 超のパラメータを含む query を送る。Gateway の Rewrite は clean 済みを上書きして生の不正/semicolon query を上流へ送る。upstream の query parser と Gateway/Go の解釈差 (semicolon を区切りと解釈する/しない、invalid escape の扱い) を利用したパラメータスマグリングが可能。target URL に既存 query がある場合も `target.RawQuery + "&" + inbound.RawQuery` を単純結合する。
- **影響**: Gateway と上流アプリで認可/キャッシュ/ルーティングに使う query 解釈がズレ、パラメータ偽装 (例: `?admin=false;admin=true`)。Go 標準ライブラリのドキュメントも raw query を Rewrite で復元する際のセキュリティ警告を明記。
- **修正案**: `restoreRawQuery` を削除し `SetURL` の結果 (clean 済み query) を尊重するか、strict な parser で検証して安全な文字のみ再エンコードする。target query と inbound query の結合は `url.Values` ベースで衝突規則を明確化 (重複キー/セミコロン拒否)。raw query を保持する必要性があるなら、Gateway と上流が同一解釈になることを単体テストで固定。
- **テスト案**: `;`、不正 `%`、10001 パラメータ、target+inbound の同一キーで上流が受ける RawQuery が安全な正規形になること。上流ハンドラでの解釈が Gateway の想定と一致すること。

### F-16 [Medium] Egress allowlist の実効性・可用性問題 (ワイルドカード、DNS 固定、443 限定、private/metadata 許可)
- **箇所**:
  - `internal/configspec/validate.go:669-690` (`validEgressEntry` は `*.example.com` を許可)
  - `internal/runtime/k8s/render.go:655-697` (`resolveAllowlist`: `*.example.com` をそのまま `LookupHost`、ワイルドカード展開なし)
  - `internal/runtime/k8s/render.go:606-653` (`renderEgressRules`: DNS+control は常に許可、`IsAllowAll` は空ルールで全許可、allowlist は TCP 443 のみ)
  - `internal/control/routing.go` / `internal/runtime/k8s/render.go:576-604,606-653` (NetworkPolicy は DNS `kube-system` namespaceSelector 全 Pod port 53)
  - `internal/control/http.go:236` (`AllowEgress: !workload.Egress.IsDeny()` は allowlist でも true; しかし `internal/runtime/isolate/` に消費箇所なし)
  - `internal/runtime/isolate/workerd.go:489` (`globalOutbound = "bindingsProxy"` で外部 fetch は binding proxy の `/bindings/...` 以外 404)
- **シナリオ**:
  1. `egress: ["*.example.com"]` は config 検証を通過するが、Render 時に `net.DefaultResolver.LookupHost("*.example.com")` が失敗し、**その 1 ワークロードのせいで Reconcile/Render 全体がエラー**になる。ワイルドカード用の DNS-01/証明書や IP 集合もない。
  2. 通常ホスト名は config Push/Reconcile 時点の DNS 解決結果を `/32`/`/128` として固定する。CDN/クラウドの IP ローテーションで通信不能になる。逆に同一 IP を共有する別ドメイン/CDN テナントも許可される (IP ベースのため SNI/Host 制約なし)。IPv6 は `/128` で正しく処理されるが、CDN の IPv6 多数化でルール肥大化。DNS 一時失敗でも全体 Reconcile が止まる (F-09 と相乗)。
  3. allowlist は TCP 443 のみ許可するため、HTTP (80) や任意ポート、UDP (QUIC/HTTP3) を使う許可先には到達できない。`allow` の空 `NetworkPolicyEgressRule{}` は全宛先・全ポート (クラスタ内 Service/Pod、リンクドメイン `169.254.169.254` メタデータ、control/isolate への直接通信も含む) を開放する。allowlist に `169.254.169.254` やクラスタ CIDR を書くことも検証で拒否されない。
  4. isolate では `AllowEgress` フィールドがどこからも参照されず、workerd の `globalOutbound` は常に bindingsProxy のため、`egress: allow` でも外部 `fetch()` は 404 になる。ドキュメントの egress 制御と乖離。
  5. NetworkPolicy の DNS peer は `kube-system` の全 Pod port 53 を許可する (狭められる)。
- **影響**: egress 設定の機能不全/全ワークロード reconcile 停止、外部通信の可用性低下、クラスタ/メタデータへの過剰 Egress、isolate の egress allow が機能しない。
- **修正案**: ワイルドカードを明示的に非対応とするか、適切な TLS SNI 制約付き egress proxy (Envoy/HTTP proxy) で実装する (L3 NetworkPolicy の IPBlock だけではドメイン制約にならないことを明文化)。DNS 解決はワークロード単位でエラー分離し、定期再解決/キャッシュ/複数 IP/タイムアウトを設ける。allowlist ポート/プロトコルを設定可能にし、デフォルトで link-local/メタデータ/クラスタ/loopback CIDR を拒否 (または allow-all でもクラスタ内を除く)。DNS peer は CoreDNS PodSelector (`k8s-app=kube-dns`) に限定。isolate の egress 実装と設定項目を一致させ、未実装なら `AllowEgress` を削除/明示的に拒否。
- **テスト案**: `*.example.com` の扱い (エラー/展開) テスト。DNS 失敗が他ワークロードの reconcile を巻き込まないこと。allowlist にメタデータ IP/クラスタ CIDR を入れた場合の拒否または除外。allow-all の意味 (クラスタ内も許可 or 除外) のテスト。isolate 外部 fetch の可否テスト。

### F-17 [Medium] NetworkPolicy 欠落・port 整合・prune 順序による隔離破綻
- **箇所**:
  - `internal/runtime/k8s/render.go:576-653` (ポリシーは pod/OCI のみ; `opts.controlPlanePort` 既定 8080)
  - `internal/runtime/k8s/render.go:591-600` (ingress は control Pod の appPort のみ)
  - `internal/runtime/k8s/render.go:617-626` (egress は control Pod の 8080 のみ)
  - `internal/runtime/k8s/render.go:27-38,224-230` (`defaultControlPlanePort=8080`; `internal/control/control.go:456-477` は `ControlPlanePort` を渡さず env `MOTHERBASE_LISTEN` 変更を反映しない)
  - `deploy/k8s/base.yaml`, `internal/install/manifest.go` (control/isolate-runner 用 NP なし)
  - `internal/control/control.go:51` (`defaultControlPort = 8080`), `internal/app/control.go:128-139` (ControlURL は Service port 80)
  - `internal/runtime/k8s/reconcile.go:520-606` (prune 順)
- **シナリオ**:
  - control/isolate-runner に NetworkPolicy が無い。workload の egress NP は DNS と control port 8080 のみだが、`egress: allow` の workload は `{}` ルールで control/isolate/他クラスタ内宛先へ自由に到達できる。任意の非ワークロード Pod も制限なし。
  - ワークロードの control URL は `http://motherbase-control` (Service port 80) だが NP egress は control Pod の target port 8080 を許可する。k3s/kube-proxy DNAT 後の port で評価する CNI では一致するが、pre-DNAT で評価する CNI では全ワークロード→control 通信がブロックされる (CNI 依存)。またユーザーが `MOTHERBASE_LISTEN=:9090` に変えると control は 9090 listen、Service target は manifest 上 8080、NP は 8080 のまま不整合。control.New の `ControlPlanePort` も listen から算出されない。
  - `kubernetes.io/metadata.name` ラベルは K8s 1.21+ 自動付与依存。`ControlPlaneLabels` の既定は install/base と一致しているが、control 側から値が渡されないため manifest 変更時にドリフトしやすい。
  - prune は Pod 終了前に NetworkPolicy/Secret/Service を削除 (F-09)。
- **影響**: ゼロトラストのネットワーク層の穴 (control/isolate 直通、allow-all の内部開放)、環境によって全く通信できない、設定 port 変更で不整合、削除時の一時的無防備。
- **修正案**: install/base に namespace default-deny + control/isolate 専用 NP を追加 (isolate ingress は control Pod 8082 のみ、egress は DNS/control/必要先のみ; control は外部公開経路と必要宛先を最小化)。`ControlPlanePort` は実 listen ポート/Service targetPort と一貫させ、control.New へ渡す。egress control ルールは Service 名ではなく target port を明示し、CNI の DNAT 挙動をドキュメント/テスト (k3d) で固定。allow-all ポリシーはクラスタ内 (Pod/Service CIDR) と link-local を `except` で除外できるなら除外する。prune 順は NP を最後、Pod 終了待ち。
- **テスト案**: install manifest に control/isolate NP が存在し、ラベル/ポートが一致すること。`render` で `ControlPlanePort` を変更した際に NP/ServiceURL/control env が一貫すること。k3d で `egress: allow` workload から isolate-runner へ到達できないこと、deny workload が control bootstrap できること。

### F-18 [Medium] リソース/数量検証と Pod wrapper メモリガードの不整合、Quota/GPU 欠落
- **箇所**:
  - `internal/configspec/validate.go:391-398` (`quantityRE` は先頭 `-`/`+` を許可; 正数性・ParseQuantity 検証なし)
  - `internal/configspec/validate.go:587-611` (`validateVolumes`: `-1Gi`/`0` も regex 通過、正数性検査は Render まで無い)
  - `internal/runtime/k8s/render.go:434-461` (`renderResources`: `resource.ParseQuantity` は負数を許容しそのまま limits に設定; requests は未設定; GPU は limit のみで nodeSelector/toleration/runtimeClass なし)
  - `internal/runtime/k8s/render.go:327-329,738-746` (`replicas` MaxInt32 超は render エラー; Validate 側で上限なし)
  - `internal/runtime/k8s/render.go:394-409` (`MOTHERBASE_MEMORY_LIMIT_BYTES` を設定しない)
  - `internal/runtime/pod/run.go:34-35,493-498` (wrapper のメモリ上限は既定 256MiB; container の resources.memory が 1Gi でも wrapper が 256MiB で kill)
  - `internal/runtime/k8s/render.go:450-456` (GPU extended resource)
  - `internal/install/manifest.go` / base manifests (ResourceQuota/LimitRange/requests/limits なし)
- **シナリオ**:
  - `resources.cpu: "-500m"` / `memory: "-1Gi"` を PushConfig すると config 検証・Render とも成功し、Kubernetes API が negative quantity で Deployment を拒否 → reconcile が恒久失敗 (`status error`)。
  - volume `size: "-1Gi"` は config 検証は通るが Render で初めてエラーになり、config は保存済みのまま全 reconcile が失敗する。`size: "0"` も同様。巨大/過小 quantity の上限なし。
  - CPU/memory limits のみで requests 未設定 (Kubernetes の defaulting/LimitRange 依存)、`replicas` に上限なし、ResourceQuota/LimitRange なしで単一ノードリソースを枯渇可能。CPU/memory は limit-only で QoS/スケジュール挙動が意図と違う可能性。
  - Pod wrapper は `MOTHERBASE_MEMORY_LIMIT_BYTES` 未設定のため既定 256MiB で子プロセスを監視・SIGKILL する。一方 container cgroup は `resources.memory` (例 1Gi) なので、512MiB 使う正常アプリが wrapper に 256MiB で殺される。逆に container 256MiB で OOM する。isolate は control が `resources.memory` を `MemoryLimitBytes` に渡す (`http.go:216-221`) が pod は未対応で、ランタイム間で挙動が不統一。
  - GPU は `limits` のみ設定 (Kubernetes の extended resource defaulting に依存)。GPU ノードへの scheduling (nodeSelector/toleration/device plugin/runtimeClass) や GPU 数指定、GPU 非搭載ノードでの Pending 表示がない。Quota 無しで GPU 要求を増やせる。
- **影響**: 設定保存後の恒久 reconcile 失敗、意図しない Pod kill、リソース枯渇/DoS、GPU スケジュール不能。
- **修正案**: configspec 検証で `resource.ParseQuantity` を正の有限数量か検証し、CPU/memory 上限・replicas 上限も設定。Render 側でも Sign/範囲検査を二重化。requests を設定可能にし、LimitRange/ResourceQuota を install に追加。Pod wrapper に `MOTHERBASE_MEMORY_LIMIT_BYTES` を `resources.memory` から (cgroup limit と整合) 注入し、wrapper 監視を K8s cgroup と二重 kill にならないよう調整。GPU の request/limit 両方設定、nodeSelector/toleration/runtimeClass をオプション/既定で設定。
- **テスト案**: 負/ゼロの CPU/memory/volume size/replicas が config 検証で拒否されること。Render でも負数量を拒否すること。memory=512Mi の pod に wrapper env が設定され、child が 256MiB で誤 kill されないこと。GPU の requests=limits と scheduling 設定のテスト。

### F-19 [Medium] PVC のスペック drift 無視、replicas>1 の RWO 共有、削除保護によるリーク、storageClass 不整合
- **箇所**:
  - `internal/runtime/k8s/render.go:491-510` (PVC は常に `ReadWriteOnce`; persistent には deletionProtected annotation)
  - `internal/runtime/k8s/render.go:511-527` (persistent volume は `ReadOnly:false`; 同一 PVC を全 replicas がマウント)
  - `internal/runtime/k8s/reconcile.go:485-518` (`applyPVC` は metadata 更新のみ、Spec (size/tier/accessModes) の差分を無視)
  - `internal/runtime/k8s/reconcile.go:586-604` (prune は deletionProtected annotation 付き PVC を永久に保持)
  - `internal/runtime/k8s/render.go:27-38,194-201` (`defaultFastStorageClass = "motherbase-fast"`), `internal/install/manifest.go` / `deploy/k8s/base.yaml` (StorageClass リソース無し、data PVC に storageClassName 無し)
  - `internal/runtime/k8s/render.go:394-409,469-483` (データ PVC は core 側で rw、workload 側 readOnly 共有)
  - `internal/runtime/k8s/render.go:420-432` (wrapper の Pod に fsGroup 未設定)
- **シナリオ**:
  1. 既存 PVC の `size` や `tier` を上げても、`applyPVC` は metadata のみ参照して `existing` をそのまま返す。ユーザーには成功に見えるが容量/class は変わらない (PVC spec は API 上 immutable の項目もあるため明示的エラー/再作成が必要)。
  2. `replicas: 2` の persistent volume ワークロードでは 2 Pod が同一 RWO PVC を同時 RW マウントする (単一ノードでは実際に共有可能)。ファイル破損・データ競合が起きる。複数ノードでは片方 Mount 不可。
  3. persistent PVC は初回から deletionProtected=true が付き、ワークロード/ボリュームを config から削除しても PVC は永久に残る。再作成で同名 workload/volume を使うと古い PVC を silently 再利用し、新しい size/tier 指定を無視。削除する手段が config にない。
  4. `tier: fast` は既定 `motherbase-fast` StorageClass を参照するが install/base は StorageClass を作らない。k3s の既定は `local-path` のみなので、fast PVC は未作成の StorageClass で Pending のまま。data PVC も `storageClassName` 未指定で、default StorageClass が無いクラスタでは全 Pod が PVC Pending。
  5. wrapper の Pod に `fsGroup` が無く UID 1000 で user PVC を書くため、local-path/PV のディレクトリ所有権によっては書けない。OCI も任意 UID/root で同様。
- **影響**: 容量変更が反映されない、複数レプリカでのデータ破損、ストレージの無制限リーク、fast tier 機能不全、PVC 書込み権限不足。
- **修正案**: PVC の size 変更は resize 可能なら明示サポート/不可能ならエラー、tier/class 変更は不変として明示 (recreate 手順/検証)。`replicas > 1` かつ persistent volume の場合は ReadWriteMany/共有合意が無い限り validation error にし、ReadWriteOncePod も検討。deletion protection は明示的な削除フラグ/GC ポリシーを提供。install に StorageClass (少なくとも fast 用、local-path provisioner パラメータ) を作成し、data PVC に明示 class を設定。Pod に `fsGroup: 1000`/適切な `runAsGroup` を設定し、OCI 用に securityContext を設定可能に。ephemeral の generic ephemeral volume は K8s 1.23+ 前提を明記。
- **テスト案**: PVC size/tier 変更時の挙動テスト (resize or error)。replicas>1 persistent volume が validation error になること。install manifest に motherbase-fast StorageClass が存在すること。fsGroup の存在と volume 書込みテスト。

### F-20 [Medium] Deployment ステータス/差分判定の誤り、namespace/ServiceURL の前提固定
- **箇所**:
  - `internal/runtime/k8s/reconcile.go:206-243` (`workloadStatus`: `UpdatedReplicas >= desired && ReadyReplicas >= desired && UnavailableReplicas == 0` で deployed; `AvailableReplicas`/旧 replicas/`Spec.Paused` を見ない)
  - `internal/runtime/k8s/reconcile.go:245-263` (`deploymentError`: ProgressDeadlineExceeded と ReplicaFailure のみ; ImagePullBackOff/CrashLoop は pending のまま)
  - `internal/runtime/k8s/reconcile.go:301-341` (`deploymentMatches`: Strategy/Paused/ProgressDeadlineSeconds/RevisionHistoryLimit/MinReadySeconds 等を比較しない)
  - `internal/runtime/k8s/reconcile.go:738-746` (`desiredReplicas` は <=0 を 1 に丸める; `replicas:0` 指定不可)
  - `internal/runtime/k8s/render.go:138-144` (`ServiceURL` は `.svc.cluster.local:80` 固定)
  - `internal/runtime/k8s/render.go:163-263` (Namespace/ControlPlaneURL 等の検証なし)
  - `internal/runtime/k8s/reconcile.go:54-113` (namespace 存在確認/作成なし)
  - `internal/control/control.go:245-246`, `internal/app/control.go:111-114` (Namespace env は trim のみで DNS label 検証なし; install のみ検証)
- **シナリオ**:
  - 誰かが Deployment を pause しても `deploymentMatches` が Paused を比較しないため reconcile は unpause しない。逆に paused 状態で既存 status が条件を満たすと deployed と誤報告し得る。外部で Strategy/ProgressDeadlineSeconds を変更しても (他の差分が無ければ) 検知されない。
  - scale-down 時や rollout 中に旧 Pod が残っていても `UpdatedReplicas>=desired`, `ReadyReplicas>=desired`, `UnavailableReplicas==0` なら deployed と表示し、旧バージョン Pod が Service に残る間も完了扱い。
  - ImagePullBackOff/CrashLoopBackOff は ProgressDeadlineExceeded (既定 600s) まで "waiting for pods" の pending で、原因メッセージが出ない。
  - クラスタドメインが `cluster.local` でない k3s 設定や、namespace に不正文字/存在しない場合、`ServiceURL` が解決不能/API エラー。`Render` 単体呼び出しでは namespace 未検証のまま不正 manifest を作る。
  - `replicas: 0` は canonicalize/Validate で拒否される (明示 0 は `<1` error) が、Reconciler 単体 API は <=0 を 1 に丸め、scale-to-zero 不可。
- **影響**: 誤った deployed 表示、pause/外部変更の無視、rollout 完了判定の早すぎ、ImagePull 失敗の不可視、カスタムクラスタドメイン/namespace で通信不能。
- **修正案**: `deploymentMatches` は比較対象 Spec を明示リストではなく正規化済み全 Spec (server default を除く) で比較し、少なくとも Paused/Strategy/MinReadySeconds/ProgressDeadlineSeconds を含める。status は `ObservedGeneration`、`UpdatedReplicas == desired`、`ReadyReplicas == desired`、`AvailableReplicas >= desired`、`Replicas`、旧 RS の残存 (Deployment conditions) を確認。Paused は明示的に pending/error か unpause。Pod condition/container waiting reason を観測して status message に反映。ServiceURL は cluster domain を設定可能にし namespace を DNS-1123 label 検証、Reconciler は namespace 存在確認 (または事前にエラー)。desiredReplicas は 0 を許可する仕様に合わせる。
- **テスト案**: paused deployment、ImagePullBackOff 模擬、旧 replicas 残存、scale-down、外部 Spec 変更、カスタム cluster domain、不正/不存在 namespace、replicas=0 の各テスト。

### F-21 [Medium] Secret/Binding の環境変数衝突と Binding 名検証の不足
- **箇所**:
  - `internal/configspec/validate.go:376-388` (`validateSecrets`: `[A-Z_][A-Z0-9_]*` のみ; `PATH`/`HOME`/`MOTHERBASE_*` を許可)
  - `internal/runtime/pod/run.go:544-581` (`buildChildEnv`: 最初に PATH/HOME/TMPDIR、次に `boot.Secrets` を上書き設定、その後 `MOTHERBASE_WORKLOAD`/`GATEWAY_URL`/`CAPABILITY_TOKEN` を固定上書き、最後に `MOTHERBASE_BINDING_*` を設定)
  - `internal/runtime/isolate/workerd.go:448-490` (`buildWorkerdConfig`: Env→Secrets→MOTHERBASE_WORKLOAD→Binding の順で同名上書き)
  - `internal/protocol/protocol.go:87-100` (`BindingEnvName = "MOTHERBASE_BINDING_" + name`)
  - `internal/configspec/validate.go:479-514` (`bindingKeyRE` は環境名として問題ないが予約名/Secret 名衝突は未検査)
- **シナリオ**:
  - Secret `PATH` を設定すると child プロセスの `PATH` が Secret 値で上書きされ、exec/Node の動作が壊れる。Secret `MOTHERBASE_CAPABILITY_TOKEN` / `MOTHERBASE_GATEWAY_URL` / `MOTHERBASE_WORKLOAD` は固定値で上書きされ、ユーザーが設定した秘密が無言で無視される。
  - Secret `MOTHERBASE_BINDING_DB` と Binding `DB` を併用すると、Binding URL が Secret 値を上書き (Pod/isolate とも)。Sub key が衝突するため、app が受け取る値が設定順序依存で不定になる。
  - 逆に `MOTHERBASE_DATA_DIR` は child の buildChildEnv では渡されず (Pod wrapper)、OCI には container env として渡るなど、ランタイム間で注入契約が異なる。
- **影響**: アプリの実行環境破壊、意図した秘密の無言欠落、Binding URL の誤注入、環境依存のデバッグ困難。
- **修正案**: Secret 名/Binding 名に予約 prefix (`MOTHERBASE_`) と `PATH`/`HOME`/`TMPDIR` 等の予約名を禁止 (configspec 検証時)。ランタイム env 組み立ては衝突検出時に明示エラーにし、同一キーの上書き順序に依存しない。`MOTHERBASE_DATA_DIR` 等の共通契約 env を全ランタイムで統一。
- **テスト案**: 予約名 Secret/Binding の config 検証拒否。衝突時の wrapper `buildChildEnv` エラー/優先順位固定テスト。isolate workerd config の bindings バインディング名衝突テスト。

### F-22 [Medium] Mesh Capability/Authorizer のリプレイ・失効・鍵ローテーション・ロール過剰権限
- **箇所**:
  - `internal/mesh/capability.go:17-28,50-55,60-73,77-103,106-176` (`jti` は生成するが保存/検証せず、HMAC 秘密鍵は単一、TTL 既定/最大 15 分、最小秘密 16 バイト、失効リスト無し)
  - `internal/mesh/capability.go:88-102` (TTL が 1 秒未満だと `iat==exp` の検証不能トークンを発行し得る)
  - `internal/mesh/authorizer.go:96-111` (`Can` は `p.IsAuthenticated()` のみ、`ExpiresAt` を検査しない)
  - `internal/mesh/authorizer.go:180-188` (human RBAC: operator が全 resource に対し read/write/invoke)
  - `internal/mesh/authorizer.go:82-94` (`Update` の compile は mutex 外; 並行 Update の順序は lock 取得順)
  - `internal/control/control.go:332-335` (`CapabilityManager` は起動時 1 回生成、internal secret 変更は再起動のみ)
  - `internal/control/config_server.go:430-441,473-482` (PushConfig で authorizer/gateway を state.Store より先に更新)
- **シナリオ**:
  - 盗まれた capability token (例: ログ、環境変数、メモリダンプ、MITM される内部 HTTP) は 15 分間そのまま何度でもリプレイ可能。`jti` は一意だが重複検出/失効機構がない。ワークロード削除/ACL 変更では `CanInvoke`/`Can` が最新 snapshot の workloads を参照するため拒否されるが、権限が残っている間の盗用トークンは即時失効できない。
  - 鍵ローテーション手段が無い。internal secret を変えると全 Pod の bootstrap token/capability が同時失効し、F-11 の未 rollout 問題で稼働系が壊れる。kid 無しの単一鍵検証。
  - `Authorizer.Can` は `Principal.ExpiresAt` を無視するため、`VerifyPrincipal` 通過後の long-lived context/キャッシュに載った期限切れ capability principal をそのまま `Can` に渡す呼び出し元があれば認可される (現状の control HTTP はリクエスト毎に Verify するが契約としては危険)。
  - operator は `config`/`secrets`/`workloads`/`artifacts` をすべて書き換え可能で、実質 admin に近い。viewer は logs/config/secret メタデータ等全 read。docs の「環境限定デプロイ」ロール分離は無い。
  - `UpdateSecurity`/`Authorizer.Update` は compile が lock 外のため、同時更新時に古いリクエストの完了が新しい状態を上書きし得る (control の PushConfig は `configMu` で直列化されるため通常は安全)。
- **影響**: 盗用トークンのリプレイ、ローテーション不能/全断、期限切れ principal の潜在的認可、権限過剰。
- **修正案**: `jti` を使った失効/リプレイキャッシュ (TTL 15 分の bounded store) または発行/失効可能なサーバ側セッション化、オプションで target/audience をトークンにバインド。kid 付き複数鍵検証と段階的ローテーション (新鍵で発行→旧鍵併用→旧鍵削除)。`Authorizer.Can` で `ExpiresAt` を検査 (now を渡す)。最小秘密長を 32 バイト以上にし、TTL の最小値 (例 1 秒) を保証。operator から config/secrets 書込みを分離する Fine-grained role を定義。Update に世代番号/CAS を導入。
- **テスト案**: 同一トークンのリプレイ拒否/失効 API、鍵ローテーション中の新旧トークン併用受入れ、期限切れ capability principal の `Can` 拒否、sub-second TTL の Issue 拒否、operator が Secret/Config を変更できない RBAC テスト。

### F-23 [Medium] install/base のセキュリティ硬化不足・公開 HTTP・RBAC 過剰・SA 自動マウント
- **箇所**:
  - `deploy/k8s/base.yaml:225-243`, `internal/install/manifest.go:399-401` (control Service `type: LoadBalancer`, port 80 plain HTTP; TLS Service/443 無し)
  - `internal/app/control.go:94-99,169-171` (`SecureCookies` 既定 false、PublicURL が http なら false のまま)
  - `internal/install/manifest.go:316-343` (control env に TLS/secure cookies 設定なし; readiness `/healthz` (F-06))
  - `deploy/k8s/base.yaml:245-353`, `internal/install/manifest.go:345-373` (isolate-runner: NetworkPolicy 無し、`automountServiceAccountToken:false` 未設定で default SA token がマウント、resource limits/requests 無し、seccompProfile/readOnlyRootFilesystem 無し)
  - `deploy/k8s/base.yaml:127-224`, `internal/install/manifest.go:262-303` (control も resource limits 無し、seccomp/RO rootfs 無し、Pod Security labels 無し)
  - `internal/install/manifest.go:132-162`, `deploy/k8s/base.yaml:21-77` (Role: deployments/replicasets/services/configmaps/pvcs/secrets/NP に `patch`/`watch`、configmaps/replicasets 未使用、events create/patch)
  - `internal/runtime/k8s/render.go:420-432` (wrapper: seccompProfile 無し、fsGroup 無し、readOnlyRootFilesystem 無し; OCI: root 許可、seccomp 無し)
  - `deploy/k8s/base.yaml:97-110` (`REPLACE_ME` base64 不正)
- **シナリオ**:
  - 既定 install は control API/UI を LoadBalancer の平文 HTTP 80 で公開し、`SecureCookies=false` のセッション Cookie が平文で流れる。LAN/クラスタ外からの盗聴でセッション乗っ取り・bootstrap token 入力の窃取が可能。docs の自動 TLS は install 経路で有効化されない。
  - isolate-runner は untrusted JS/Wasm を実行する Pod だが default ServiceAccount token が自動マウントされ、K8s API 認証情報を持つ。NetworkPolicy も無く外部 (cluster 内) から到達可能。resource limits 無しでノード資源を枯渇可能。
  - control の Role は `secrets` の get/list/watch/update/delete を namespace 全体で持ち、`motherbase-secrets` (master key/internal secret/bootstrap token) も読める。`configmaps`/`replicasets`/`watch`/`patch` は reconciler が使わない。control 侵害時の影響範囲が広い。
  - workload の OCI コンテナは root/任意 uid、seccomp 未設定、writable rootfs で、wrapper も seccomp/RO rootfs 無し。Pod Security restricted を適用できない。
- **影響**: 平文管理画面によるセッション窃取、isolate-runner 侵害時の K8s API 悪用、単一ノード資源枯渇、control の権限過剰、コンテナエスケープ時の防御不足。
- **修正案**: install/default で TLS (少なくとも ingress/リバースプロキシ連携 or ACME + Service 443、HTTP→HTTPS リダイレクト) を設定し、`MOTHERBASE_SECURE_COOKIES=true` を既定に。isolate-runner に `automountServiceAccountToken: false`、専用 SA (必要な権限なし)、NetworkPolicy、resource requests/limits、seccompProfile RuntimeDefault、readOnlyRootFilesystem (runtimeDir emptyDir のみ RW) を設定。control にも resources/seccomp/RO rootfs/PodSecurity labels を追加。Role を必要最小 (deployments/services/pvcs/secrets/networkpolicies の get/list/create/update/delete 程度、configmaps/replicasets/watch/patch 削除; secrets は resourceNames/unused 追加権限最小化) に縮小し、motherbase-secrets を分離 namespace/別 SA に。base.yaml の Secret はコメント/placeholder を apply 可能な形にする。
- **テスト案**: install manifest に NetworkPolicy/SA automount false/resource limits/seccomp が含まれること。Role の verb/resource が最小集合であること。TLS 有効時 SecureCookies が true になること。base.yaml が `kubectl apply --dry-run=client` でパース可能。

### F-24 [Medium] Pod/isolate のローカル Binding Proxy とストリーミング、内部プロトコル周辺
- **箇所**:
  - `internal/runtime/pod/proxy.go:126-183` (`handleProxy`: `target := gatewayURL + "/" + tail` で binding 名を検証せず任意 tail を転送; `io.Copy(w, resp.Body)` で Flush なし)
  - `internal/runtime/isolate/proxy.go:107-160` (同様; `copyResponseHeaders` は `Content-Length` を落とすが Flush 無し)
  - `internal/runtime/isolate/server.go:313-341` (`handleWorkerd`: 応答を `io.ReadAll(io.LimitReader(..., maxResponse+1))` で全バッファ; 4MiB 超で workerd kill; SSE/WebSocket/streaming 不可)
  - `internal/runtime/pod/run.go:544-571` (`MOTHERBASE_BINDING_*` は `tail` 任意; capability token 自体を child に渡す)
  - `internal/runtime/isolate/proxy.go:173-233` (リクエスト/レスポンス header の hop-by-hop 除去はあるが `X-MotherBase-*` レスポンスは剥がさない)
- **シナリオ**: Binding proxy は binding 名が存在するかだけ確認し、その binding に対応する resource/サービスへのパス制約はしない。capability token の ACL が唯一の制約であり、tail に `..` を含めると Gateway の `http.ServeMux` 正規化リダイレクト経由でパスが正規化され得る (F-04 と複合)。SSE/streaming を binding proxy 経由で使うと Flush が無くバッファされる。isolate の invoke は全応答を 4MiB までバッファし、大きなストリーミング/WebSocket をサポートしない (Gateway 側の FlushInterval/WebSocket 対応と不一致)。`COPYING` など。
- **影響**: Binding 名による粗い権限制御を期待すると破れる (capability ACL 依存)、SSE/WS が binding 経由/isolate で動かない、4MiB 超応答でプロセス kill。
- **修正案**: binding proxy は binding 名 → 許可された API prefix のマップを検証して tail を制限、または ACL に加え path 正規化を共有。SSE/stream は `http.Flusher`/ResponseController で Flush し、Content-Length/Transfer-Encoding を適切に処理。isolate はストリーミング対応 (必要なら上限付きストリーミング) と WebSocket の可否を明確化。レスポンスの `X-MotherBase-*` も剥がす。
- **テスト案**: binding 名と異なる API パスが拒否される/ACL が一貫すること。SSE が binding proxy 経由で逐次届くこと。isolate の 4MiB 超/streaming 挙動。

### F-25 [Low] その他の Gateway/ルーティング/設定の境界事項
- **箇所/内容**:
  - `internal/control/routing.go:147-183` (`MatchRoute` は `host` を無視; 任意 Host で public/protected route が match)。単一ドメイン前提なら許容だが、Host ベースの内部/外部分離はできない。
  - `internal/gateway/gateway.go:264-293` (`isReservedPath`: `/internal/invoke` (末尾 `/` なし)、`/internal`、`/s3` 等は reserved でないため workload の catch-all route にマッチし得る; 予約 prefix と重なる workload trigger を configspec が検証しない)。
  - `internal/configspec/validate.go:304-324` (trigger 重複検査は同一 route 文字列のみ; `/api/*` と `/api/v1/*` 等の重複/優先順位は未検証; `/api/*` の `/api` 一致と ACL の差 (F-04))。
  - `internal/gateway/proxy.go:74-86` (`parseTargetURL` は http/https と host のみ; userinfo/loopback/link-local を拒否しない; 現状 RouteProvider は内部生成だが将来 SSRF 防御として不十分。制御プレーンの `normalizeHTTPURL` も userinfo/内部アドレスを検証しない)。
  - `internal/gateway/proxy.go:88-115` (クライアントの `Authorization`/`Cookie`/`X-MotherBase-*` は剥がすが、上流応答の `X-MotherBase-*` は剥がさない; 上流が `X-MotherBase-Caller` 等を偽装して返せる)。
  - `internal/gateway/proxy.go:137-154` (`isBodyTooLargeError` の文字列一致フォールバックは任意エラーを 413 に誤分類し得る; `isProxyTimeoutError` の `net.Error.Timeout` も同様に広い)。
  - `internal/gateway/security.go:160-162` (`hasInvalidHeaderValue` は CR/LF/NUL のみ; 他の制御文字/カンマ等を許可)。
  - `internal/gateway/tls.go:46-132,167-179` (ACME domain validate は空白のみ; wildcard domain を許可; email 形式未検証; `Metric`/CA/staging 無し; `Serve` shutdown は 10s で graceful、hijacked WS は `server.Close` でも閉じない)。
  - `internal/control/control.go:613-646` (`Close(ctx)` は ctx を無視; SQLite close で block し得る)。
  - `internal/runtime/k8s/render.go:576-653` (DNS egress は kube-system 全 Pod port 53; `k8s-app=kube-dns` 等に狭められる; NetworkPolicy `IPBlock` は IPv4/6 を正しく処理するが IPv4-mapped は `/32` になる点は OK)。
  - `internal/control/http.go:157-238,246-317` (bootstrap/isolate config に `Cache-Control: no-store` が無く、secrets/capability token を含む JSON; `handleRuntimeLogs` はトークン検証前に 2MB body を読む)。
  - `internal/control/config_server.go:430-498` (`PushConfig`: authorizer/gateway 更新を `s.state.Store` より先に実施するため、一瞬新 ACL/security と旧 routes/spec が混在。SaveConfig 成功後に SetWorkloadActiveArtifact が失敗すると保存設定とメモリ状態が乖離。`RollbackWorkload` も同様に state.Store→reconcile でエラーを握り潰す)。
  - `internal/mesh/authorizer.go:157-165` (`compileSnapshot`: 不正 workload 名も `workloads` map に入るが policy は作らないため deny; ただし `CanInvoke` の早期チェックは true になり Enforce で deny になるだけで fail-closed)。`validMethod` は `*` を任意位置で許可; request method に `*` を含む要求を正規化/上流へ素通しする。
- **影響**: 個別には低〜中だが、設定ミスの無言失敗、DoS 補助、将来の SSRF/権限境界の綻び。
- **修正案**: Host 制約を導入/明文化。予約 prefix とルート重複/文法を configspec で検証。`parseTargetURL` で userinfo/loopback/link-local/private (ポリシーに応じ) 拒否。上流応答の `X-MotherBase-*` 剥離。エラー分類を sentinel/型ベースに。ヘッダ検証強化。TLS 設定検証/観測性/シャットダウン改善。PushConfig の状態反映順序を state-first/rollback 付きに。mTLS/ACME は設定可能に。
- **テスト案**: Host 別 route、予約 prefix 衝突の config 拒否、target URL 検証、上流 `X-MotherBase-*` 応答剥離、body/timeout error 分類、ACME domain/wildcard 検証、PushConfig 失敗時整合性。

### F-26 [Low/Info] docs と実装の乖離
- **箇所/内容**:
  - `docs/architecture.md:76` の「NetworkPolicy で Pod 間直接通信を全面遮断」→ install/base に control/isolate-runner NP なし、isolate-runner 直通可能、`egress: allow` は全許可 (F-02/F-16/F-17)。
  - `docs/architecture.md:50` の「OCI でも同等の環境変数・NetworkPolicy」→ OCI は bootstrap/secrets/binding/capability 未注入 (F-10)。
  - `docs/features.md:43` の Zero-Trust、`:15-16` の PVC 4 パターン (fast StorageClass 未提供)、`:49-50` の TCP/UDP 任意ポートプロキシ (未実装)、`:48` の自動 TLS (install 経路で無効、internal 破綻) など。
  - `docs/tech_stack.md:14` の `SharedIndexInformer` リアルタイム監視 → Reconciler は polling/同期 1 回のみ (F-09)。
  - `docs/architecture.md:8` のワンイメージ/3 ロールは概ね一致するが、isolate の workerd `globalOutbound` 制約で egress 制御が機能しない (F-16)。
- **修正案**: 実装に合わせて docs を更新するか、上記機能を実装/明示的に未実装 (configuration validation で拒否) とする。特に zero-trust と OCI/egress/TLS の記述はセキュリティ期待値を左右するため優先修正。

---

## 主要な設計上の肯定点 (誤検出防止のための確認)

- `internal/gateway/proxy.go` の hop-by-hop 除去は Go `httputil.ReverseProxy` に委譲され、Connection ヘッダ由来のヘッダも除去される。クライアントの `Authorization`/`Cookie`/`X-MotherBase-*` 剥離、`X-MotherBase-Caller` の上書き、`X-Forwarded-*` の Rewrite 後の設定は既存テストで確認され正しい。
- `responseTracker` は `Unwrap` を実装しており、ReverseProxy の SSE/WebSocket (ResponseController 経由の Flush/Hijack) は基本的に動作する (既存テスト成功)。ただし 1xx/Flush/Hijack の wroteHeader 状態、Pusher/ReaderFrom、MaxBytesReader の requestTooLarge 問題は F-12。
- Security headers の上流からの剥離 (`ModifyResponse`) は通常応答では正しく重複しない。CORS の wildcard + credentials 禁止は compile/validation の両方で拒否される。Origin の非正規化問題は別 (F-14)。
- Casbin の CSV エンコード/ロードは `encoding/csv` ベースでカンマ/引用符を正しく扱い、トピック名のドット (`topics.notes.updated` → `topic:notes.updated`) は `strings.Cut` の最初のドット分割で正しく扱われる。不正なポリシー値 (CRLF/NUL) は fail-closed に落ちる。問題は keyMatch2 の正規表現/パス正規化 (F-04)。
- Mesh のサービス Binding 対称性 (呼び出し元の invoke Binding + 対象の allow_requests_from) は compileInvokePolicies で両方要求され、削除 workload の Capability は最新 snapshot の `workloads` 検査で拒否される。`Authorizer.Update(nil)`/`NewAuthorizer(nil)` は deny-all で fail-closed。
- `NetworkPolicy` の空 Egress ルール (`IsAllowAll`) は Kubernetes 仕様通り全 Egress 許可で、`IsAllowlist` 空は DNS+control のみで外部拒否 (fail-closed)。IPv4/IPv6 IPBlock 変換は正しい (ワイルドカード/DNS 固定/443 限定の問題は F-16)。
- `Reconciler` の Service ClusterIP 保持 (`applyService` が既存をコピーして Type/Selector/Ports のみ更新) と PVC metadata 保持、Secret token の Data/StringData 双方比較は意図通り。
- `CertMagic FileStorage` 自体はディレクトリ 0700/ファイル 0600 で書くが、F-01 の共有 PVC/同一 UID のため保護にならない。
- Gateway の panic recovery は `http.ErrAbortHandler` を再 panic し、通常の panic はスタックをサーバログに出し JSON 500 を返す (ヘッダ未送信時)。ただし Flush/1xx 後の状態管理は F-12。
- インストールの生成資格情報 (`GenerateCredentials`) は crypto/rand 32 バイトで十分な強度、bootstrap token も `mbadmin_` + 32 バイト。temp kubeconfig 0600 生成・削除も適切。問題は再利用時のフォールバック (F-11)。

---

## 推奨修正優先順位

1. **F-01 (共有 PVC 暴露) / F-02 (isolate 直通)** — 即時修正。ゼロトラストと秘密鍵保護の根幹。
2. **F-03 (rate limit バイパス) / F-04 (ACL パス)** — 即時修正。無認証 DoS と認可バイパス。
3. **F-05 (probes) / F-06 (control RWO RollingUpdate) / F-07 (TLS 内部破綻)** — 稼働系の信頼性と TLS 運用。
4. **F-08 (名前衝突) / F-09 (reconcile エラー/順序)** — データ分離と反映整合性。
5. **F-10〜F-23** — OCI 機能、install 資格情報、1xx/responseTracker、body/timeout、CORS/query、egress、NP、resource、PVC、status、環境変数衝突、Capability、install 硬化。
6. **F-24〜F-26** — 追加の防御的硬化と docs 同期。
