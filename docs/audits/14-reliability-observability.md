# 監査レポート 14: 信頼性・障害回復・容量・並行性・性能・観測性

- 監査日: 2026-12-20
- 対象: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 観点: 障害モードと再起動回復 / 容量・DoS / 単一ノード性能・スケーラビリティ / 並行性 / 監視・ログ・ヘルス・診断性
- 手法: 静的コードレビュー（`internal/**`, `cmd/**`, `apps/web/src/**`, `deploy/k8s/base.yaml`, `Dockerfile`, `docs/roadmap.md` ほか）。リポジトリは読み取り専用、テスト実行・k3d/e2e・インストールは未実施。
- 表記: **確証** = コードから直接確認できる挙動。**リスク** = 設計上の懸念・環境依存・追加検証が必要な事項。深刻度は Critical / High / Medium / Low。

---

## 0. エグゼクティブサマリ（上位数件）

1. **全ワークロード Pod が制御プレーンのデータ PVC 全体を読み取り専用マウント**しており、`control.db`・全 SQLite DB・全 S3 オブジェクト・他ワークロードの成果物を直接読める（C-01）。
2. **HTTP リクエストボディの上限が実質存在しない**（gateway `MaxBodyBytes` 未設定、Connect の `WithReadMaxBytes` は Artifact 以外 0=無制限、Artifact も 256MiB 全量メモリ）。未認証の巨大リクエストだけで control を OOM させられる（C-02）。
3. **パスワードログインが Argon2id 64MiB/回を並列無制限**で実行し、control コンテナに memory/CPU limit もない。rate limit の burst 40 で理論上 2.5GiB 同時確保＋CPU 焼き切り（C-03）。
4. **isolate-runner の config 取得・pod の bootstrap/refresh/logs・`/healthz` が公開用 gateway レートリミッタ（20rps/burst40、キーは Bearer か RemoteAddr）に巻き込まれる**。isolate-runner は全 isolate 実行で control を呼ぶため、runner Pod の 1 IP バケットが全 isolate ワークロードのスループット上限 20rps となり 429→502 を返す（C-04）。
5. **isolate 実行が每 HTTP リクエストごとに control から config（全シークレット復号＋capability 発行）を HTTP fetch**。キャッシュなし・10s timeout・rate limit 対象。control の遅延/停止/レート制限がそのまま isolate 全停止に直結（C-05）。
6. **workerd プロセス/スロット/セマフォが設定・シークレット・成果物の変更ごとに蓄積し、旧プロセスを一切回収しない**。デプロイやローテーションのたびにプロセス・メモリ・空きディスクを消費し続ける（C-06）。Wasm も pinned module とコンパイルキャッシュを digest ごとに無期限保持し、さらに每リクエスト再コンパイル（C-07）。
7. **workerd 実行中にクライアントがタイムアウト/切断するだけで共有 workerd プロセスを SIGKILL**。同一プロセスで処理中の他リクエストを巻き添えにし、再起動 5 秒の連鎖を起こす（C-08）。
8. **設定 push/rollback が `configMu` を保持したまま K8s reconcile を同期実行**し、K8s の遅延/停止で全設定操作がブロック。reconcile 失敗はログのみでクライアントには成功を返し、同じ設定の再 push は「変更なし」で reconcile をスキップするため自動回復不能（C-09）。起動時 reconcile は timeout なしの `context.Background()` で、K8s ハング時に起動前停止→CrashLoop（C-10）。
9. **Readiness probe が常時 200 の `/healthz` を指し、`/readyz` は control DB Ping のみ**。DB 書込み不能・ディスク満杯・K8s/runner 障害でも Ready のまま（C-11）。`mb init` 再実行は一時的な `kubectl get secret` 失敗でも新資格情報を生成して Secret を上書きし、master-key 変更で既存シークレットを復号不能にする（C-12）。
10. **1 本の 5Gi PVC を control.db とログ・KVS・成果物・SQLite DB・S3 で共有し、いずれも上限/GC/retention なし**。1 ワークロードの書込みで PVC が満杯になり control 全体が SQLITE_FULL で機能停止（C-14）。ログは「1000 件を 1 件ずつ別 commit」、pod 側バッチは上限超過で 413 全損、Broadcaster の drop は購読者に通知されず欠落が永久化する（C-17）。
11. **観測性の基礎が欠落**: アクセスログなし（proxy 失敗も debug のみで本番 log level Info では見えない）、リクエスト ID なし、トレースなし、メトリクスエンドポイントなし、監査ログなし。isolate-runner/workerd のログは control の SQLite ログに保存されず、JS isolate の console 出力は debug で実質破棄（C-19）。起動時に bootstrap token を平文で stderr に出力（C-20）。
12. **OIDC のユーザー同定が username/email の衝突に弱く、`existing.Email == ""` 条件により既存 admin アカウントへ別 OIDC 主体がログインし得る**（C-21、観点外だが重大な認証欠陥のため併記）。OIDC/Passkey の未認証開始エンドポイントはメモリ map を無制限に膨らませ、insert ごとに全件走査する O(n²) 処理（C-21）。

---

## 1. 確証された問題（Confirmed）

### C-01 [Critical] 全ワークロード Pod に制御プレーン PVC 全体が RO マウントされる

- 分類: 隔離・機密性・テナンシ／障害影響
- 該当箇所: `internal/runtime/k8s/render.go:469-483`（`opts.dataPVC` を `ReadOnly: true` で `/var/lib/motherbase` にマウント）、`deploy/k8s/base.yaml:113-126,211-223`（PVC `motherbase-data`）、`internal/install/manifest.go:201-213,337-339,363-366`
- 証拠: すべての pod/OCI ワークロードの `renderWorkloadVolumes` が無条件に `dataVolumeName` = 制御プレーンの `motherbase-data` を読み取り専用でマウントする。同 PVC 直下には `control.db`（users/sessions/api_tokens/passkey_credentials/secret ciphertext/config/artifacts metadata/logs）、`databases/*.db`（他ワークロードの平文 Shared SQLite）、`s3/meta` + `s3/objects`（全バケットの平文オブジェクトとキー）、`artifacts/<workload>/...`（他ワークロードのコード）が同居する。OCI ワークロードも同じ。
- 影響: 任意のワークロード（その気になれば OCI 脱出ハッチや JS/Go アプリ）が SQLite サービスや S3 認可を迂回して他テナントのデータ・コード・資格情報ハッシュを直接読める。制御プレーンの DB を直接開いて WAL/ロック競合を起こすことも可能。単一障害ドメインとして PVC を共有している点でも、書込み側は API 経由のみだが読み取り隔離はゼロ。
- 修正案: ワークロード Pod には PVC 全体を渡さず、(a) 成果物だけを `subPath: artifacts/<workload>` の専用 Projected/ConfigMap/Secret か read-only volume で渡す、(b) 制御 DB・databases・s3・logs を別 PVC（または制御専用領域）へ分離、(c) `control.db` と `databases/`・`s3/` を Pod から一切マウントしない。isolate-runner も `artifacts/` のみ read-only subPath にする。`dataPVC` 既定を廃止し workload 専用 artifact volume を導入する。
- テスト案: 偽の go-pod/OCI ワークロードで `/var/lib/motherbase/control.db`・`databases/other.db`・`s3/objects/...` が開けないこと、および生成 Deployment に `motherbase-data` claim が含まれないことを manifest 単体テストで検証する。隔離 E2E で他ワークロードの DB 内容が取得不能であることを確認。

### C-02 [Critical] API リクエストボディ上限なし（未認証 OOM/DoS）

- 分類: 容量・DoS
- 該当箇所: `internal/control/control.go:432-440`（`gateway.New` に `MaxBodyBytes` 未指定 → 0）、`internal/gateway/gateway.go:193-201`（0 なら MaxBytesReader なし）、`internal/control/http.go:27-46`（`WithReadMaxBytes` は Artifact のみ 256MiB、他の Connect ハンドラは既定 0=無制限）
- 証拠: `/home/taikun/go/pkg/mod/connectrpc.com/connect@v1.21.1/option.go:274-288` に「Setting WithReadMaxBytes to zero allows any message size」。`/internal/runtime/logs` だけが 2MiB の `http.MaxBytesReader` を持つ。ゲートウェイの rate limiter は認証/ハンドラ実行前だが、リクエストボディは認証前の Connect デコードで読み切られる。
- 影響: 未認証でも `/motherbase.v1.*Service/*` に巨大 protobuf を POST すれば Auth handler 到達前にプロトコルデコードでメモリ確保。burst 40 で容易に control を OOM。Artifact のみ 256MiB/request を全量メモリで受け、並列度制限もない。KV Set / Secret Set / SQLite Query / S3 PutObject / PushConfig YAML も同様に非有界。
- 修正案: gateway に既定 `MaxBodyBytes`（例: API 4–16MiB、Artifact は別途上限）を設定し、各 Connect ハンドラに `WithReadMaxBytes`（Artifact はストリーミングまたは小さめ上限＋並列制限）を設定。認証前に超大型 Content-Length を拒否し、`http.MaxBytesReader` を全経路へ適用。Artifact は 256MiB を許すなら並列 1–2 のセマフォとディスク直書き（メモリバッファ廃止）にする。
- テスト案: 各 RPC に `WithReadMaxBytes+1` のボディを送り 413/InvalidArgument を確認（未認証でもメモリが増えないこと）。100 並列の巨大 PUT を送り peak RSS が上限内であることをテスト/ベンチで確認。

### C-03 [Critical] Argon2id 64MiB/attempt を無制限並列実行、control に resource limit なし

- 分類: 容量・DoS
- 該当箇所: `internal/auth/passwords.go:16-20,39,58`（m=65536KiB, t=3）、`internal/auth/service.go:406-450`（PasswordLogin 未認証で Argon2 実行）、`internal/gateway/security.go:48-52`（既定 20rps/burst40、IP キー）、`deploy/k8s/base.yaml:149-223`（resources なし）、`internal/install/manifest.go:316-342`（resources なし）
- 証拠: 失敗時もダミーハッシュ検証で 64MiB を確保。`password login` は未認証エンドポイントで、1 接続あたり 1 回のみレート制限。バースト 40 で 40 本の並列ログインが同時に 64MiB をアロケート（約 2.5GiB）。control コンテナに memory limit がないためホスト OOM killer が他コンポーネントを巻き込む。持続 20req/s でも CPU を飽和。
- 修正案: KDF 検証にグローバル/ユーザー単位のセマフォ（例: 同時 2–4）を置く、ログイン専用の厳しいレート制限（IP+ユーザー）、Argon2 パラメータ（メモリ/反復）の再検討、control/isolate-runner コンテナに resources requests/limits を設定。`SetupAdmin` も同様。
- テスト案: 並列 64 ログインを流し、同時 Argon2 実行数が上限以下・peak RSS が設定上限内であることを確認。レート超過が 429 になること。

### C-04 [Critical] 内部制御エンドポイントが公開用 rate limiter に掛かり、isolate 全体が 20rps に制限される

- 分類: 可用性・容量・設定相互作用
- 該当箇所: `internal/gateway/gateway.go:176-189`（rate limit 実行が reserved/internal 判定 `203-211` より前）、`internal/gateway/security.go:48-52,250-264`（キーは Bearer トークン SHA-256、なければ RemoteAddr IP）、`internal/runtime/isolate/server.go:320,376-402`（worker 実行ごとに control の `/internal/runtime/isolate/{w}` を HTTP GET）、`internal/control/http.go:157-239`
- 証拠: isolate-runner は `InternalSecretHeader` のみで control を呼び Authorization を持たないため、レート制限キーは `ip:<isolate-runner Pod IP>` の 1 バケット。既定 `RequestsPerSecond=20, Burst=40`。全 isolate ワークロードの HTTP リクエストが実行のたびにこの GET を 1 回発行するため、合計 20rps を超えると 429、isolate 側は非 200 を 502 `runtime configuration unavailable` に変換。`/healthz`・`/readyz`・`/internal/runtime/pod/*`・`/internal/runtime/logs` も同じ limiter の対象（kubelet probe や pod ログ送出、bootstrap/refresh も巻き込まれる）。capability Bearer トークンはリクエスト/セッションごとに新規発行され、キーが安定しないためレート制限が実質効かない側面もある。
- 修正案: reserved path（`/internal/`・`/healthz`・`/readyz`・`/s3/` は用途別）を rate limit の対象外にし、内部は mTLS/内部シークレット＋専用上限に分離。capability はトークンではなく workload 単位でキー化。isolate の config fetch をキャッシュ（C-05）すれば内部呼び出しも削減。
- テスト案: 既定設定で isolate 実行 100 並列（/ 高 rps）を流し 429/502 が出ないこと、internal endpoint が IP バケット枯渇の影響を受けないこと。リミッタ単体テストで reserved path 除外を確認。

### C-05 [Critical] isolate 実行が每リクエスト control から config（全 secret 復号＋capability 発行）を取得

- 分類: 性能・可用性・障害波及・機密露出面
- 該当箇所: `internal/runtime/isolate/server.go:313-355,376-402`、`internal/control/http.go:190-238`（`secretStore.ForRuntime`、`capabilities.Issue`）、`internal/runtime/isolate/server.go:404-444`（`semaphoreKey` が全 Secrets を JSON marshal + SHA-256 每リクエスト）
- 証拠: `serveInvocation` が毎回 `fetchIsolateConfig` を 10s timeout の HTTP クライアントで実行。control は毎回、成果物メタデータ 1 クエリ、要求シークレット全部の復号（秘匿値ごとに `SecretVersions` クエリ）、HMAC capability 発行、JSON シリアライズを行う。isolate 側は受け取った Secrets を含めて毎回 JSON marshal して semaphore キーを計算。結果:
  - control が遅い/落ちている/レート制限（C-04）→ 全 isolate リクエストが 502。依存が強すぎる。
  - control の単一 SQLite 接続（C-18）に、ワークロード流量に比例した secret 復号クエリが殺到。
  - secret 値が同一 cluster 内 HTTP（`http://motherbase-control`、TLS off 既定）で毎回流れる。
  - secret ローテーションのたびに semaphore キーが変わり、C-06 の slot 蓄積を誘発。
- 修正案: `IsolateRuntimeConfig` を `(workload, digest, configVersion/secret generation)` でキャッシュ（TTL と明示 invalidation、例: 30–60s または control への軽量 ETag 問い合わせのみ）。capability token は runner 側で workerd 起動/セッション単位に保持し、必要時のみ `/refresh` 相当で更新。semaphore キーは `workload+digest+configHash` の安定 ID（秘密値を含めない）にする。control 側も内部取得を専用の安価なエンドポイントにし、mTLS を推奨。
- テスト案: control を停止した状態で cached isolate が動く/明示 TTL で失敗する挙動、連続実行時の control QPS と復号回数が O(1)/キャッシュ期間になること、secret ローテーション時のキー安定性。

### C-06 [Critical] workerd プロセス・スロット・セマフォの無制限蓄積（回収なし）

- 分類: 容量・プロセス/FD 枯渇
- 該当箇所: `internal/runtime/isolate/server.go:75-87`（`sems`/`slots` map）、`404-418`（キーごとに semaphore 作成、削除なし）、`internal/runtime/isolate/workerd.go:73-82`（`slotFor` が map に永続登録）、`112-130`（`ensureWorkerd` は同じ key の既存プロセスが生存していれば再利用）、`278-301`（monitor は kill 時のみ slot.proc=nil）、`93-110`（`killAllWorkerd` は Close 時のみ）
- 証拠: slot/semaphore の key は `semaphoreKey` = workload + digest + 全 config（Secrets/Env/Bindings/GatewayURL）の hash。成果物の再デプロイ（digest 変化）、シークレット更新、binding 変更のたびに新 key になり、新しい workerd プロセスが起動。旧 key の workerd プロセスは `slot.proc` に残ったまま誰にも kill されず、`slots`/`sems` の map エントリも残る。`discardWorkerd` でも slot エントリ自体は map に残る。1 プロセスあたり既定 256MiB の RSS 監視上限まで使い得るため、デプロイ 10 回で数 GB／プロセス多数。runtimeDir（emptyDir）の `workerd-*` ディレクトリもプロセス生存中は残る。
- 修正案: slot に最終利用時刻を持たせ、idle TTL（例: 60–300s）でプロセス kill と map 削除を行う reaper を実装。新 digest のデプロイ時に旧 digest の slot を即時退役（graceful drain 後 kill）。`sems` は slot と一体管理/削除。最大プロセス数（FG 数）とメモリ合計の上限を設ける。
- テスト案: 同一ワークロードを digest/secret を変えて N 回 push 相当し、生存 workerd PGID 数と `slots` 長が 1（または上限）に収まり、旧プロセスの `exited` が閉じることをテスト。pprof/goroutine/proc 数と runtimeDir のサイズ確認。

### C-07 [Critical] Wasm: digest ごとの無期限 pin/cache と每リクエスト再コンパイル

- 分類: 容量・性能
- 該当箇所: `internal/runtime/isolate/wasm.go:25`（グローバル `sharedWasmCompilationCache`）、`98-104`（毎回 `os.ReadFile`）、`161-170`（毎回新 `wazero.Runtime` 生成）、`194-203`（pinned を使わず `rt.CompileModule` を再実行）、`282-302`（`ensureWasmPinned` は `wasmPinned` map に digest を無期限追加、`wasmPinRT` は Close まで保持）、`267-278`（Close で pin は閉じるがグローバル cache は閉じない）
- 証拠: `wasmPinned[key]` は削除経路なし。`sharedWasmCompilationCache` は in-memory cache で engine がコンパイル済みモジュールを保持（`wazero` の cache.go は eviction を持たず `Close` 時まで保持）。デプロイごとに新しい digest が pin され、呼び出しごとに Runtime 作成＋WASI インスタンス化＋`CompileModule`＋`InstantiateModule` を実行。Wasm artifact は最大 256MiB を毎回読み込む。
- 修正案: `ensureWasmPinned` で得た `CompiledModule` をそのまま Instantiate に使う（再 `CompileModule` しない）。Runtime/Instance をプールまたは per-invocation を維持しつつ、pinned module は LRU（サイズ/件数上限）で evict、グローバル cache を Server スコープまたは上限付きに。artifact はメモリマップ/サイズ上限。
- テスト案: 同一 wasm を連続実行しコンパイル回数が 1 回であること（計測 hook/ベンチ）。N 個別 digest をデプロイし pinned メモリと cache が上限内で evict されること。`go test -bench` で p50/p99 を確認。

### C-08 [Critical] workerd のクライアントタイムアウト/切断で共有プロセスを SIGKILL

- 分類: 障害波及・並行性
- 該当箇所: `internal/runtime/isolate/workerd.go:303-323`（reqCtx を timeout 付きで生成）、`340-343`（`forwardClient.Do` エラーで `handleWorkerdTransportFailure`）、`369-385`（`reqCtx.Err() != nil` なら無条件 `discardWorkerd(slot, proc)`）、`58-65,84-91`（discard は `proc.kill()`）
- 証拠: `reqCtx` は `context.WithTimeout(ctx, timeout)` で `ctx` は `r.Context()` 由来。クライアントが接続を切る/30 秒 timeout になると `reqCtx.Err() != nil` となり、1 リクエストの失敗で同一 slot を共有する workerd プロセス全体を SIGKILL。同時処理中の他の正規リクエストも失敗し、次リクエストはプロセス再起動（最大 5s readiness）になる。悪意ある/不安定なクライアントが timeout を繰り返すだけで対象ワークロードを再起動ループにできる。
- 修正案: クライアントキャンセル/タイムアウトはそのリクエストの ctx だけを終了し、プロセスは kill しない。プロセス kill は workerd が実際に死んだ/プロトコル応答不能で health 確認に失敗した場合のみ。必要なら per-request の接続 abort と workerd 側の isolation を検討。timeout 超過時の kill はオプション設定＋レート制限付きに。
- テスト案: 同一 workerd に並列 2 リクエストを送り、1 つをクライアント切断/短命 timeout させ、もう 1 つが 200 で完了し、workerd PID が変わらないことを検証。timeout 連発で PGID が安定していること。

### C-09 [Critical] Push/Rollback のロック・非事務的保存・reconcile 失敗の握り潰しと再試行不能

- 分類: 障害回復・整合性・並行性
- 該当箇所: `internal/control/config_server.go:353-354,360-505`（`configMu` を defer unlock、443-462 で SaveConfig、464-471 で workload_states active を 1 件ずつ更新、485-490 で in-memory 差し替え、496-498 reconcile は失敗しても log のみで成功レスポンス）、`420-428`（変更なしなら reconcile せず返却）、`537-688`（reconcile の本体）、`857-915`（Rollback も configMu 保持＋reconcile 同期）
- 証拠:
  1. `s.reconcile(ctx)` が `configMu` 保持中に K8s API Get/Create/Update/Delete を順次実行。K8s が遅い/ハングすると（timeout なし）その間すべての `PushConfig`/`RollbackWorkload` がロック待ち。クライアントが切断すると ctx cancel で reconcile が途中失敗。
  2. `PushConfig` は先に `SaveConfig`→`SetWorkloadActiveArtifact` を別々の SQLite 文で永続化し、その後に in-memory 更新・reconcile を行う。途中でプロセスが落ちる/文が失敗すると config_revisions は新、active は旧/一部のみという不整合が残り、再起動でその不整合をそのまま復元する。トランザクションなし。
  3. reconcile が K8s エラー/削除済み Pod/DNS 解決失敗などで失敗しても、`PushConfig` は `Changed: true` で正常レスポンスを返す。workload_states には error が入ることがあるが、クライアントには push 成功に見える。
  4. 同じ設定をもう一度 push しても `specChanged=false, activeChanged=false` で即 return（422-428）し reconcile を再実行しない。一度失敗した reconcile を回復するには設定を変える/rollback するしかなく、自動修復がない。
  5. `reconcile` は `SetWorkloadActiveArtifact` 後、最初の K8s エラーで全体を中断し、以降の workload や prune は未処理（部分適用）。
- 修正案: (a) config_revisions + 全 workload active 更新を 1 トランザクションにする（store に複合メソッド）。(b) reconcile は configMu 外で、永続化した desired state を背景ワーカ（単一 writer、指数 backoff、タイムアウト、context.WithTimeout）で実行し、reconcile 失敗/部分適用は永続化した pending/error 状態で再試行する。(c) Push レスポンスに accepted vs reconciled 状態を含め、クライアントに失敗を伝えるか少なくとも status を明示。no-change push でも reconcile が必要なら再実行。(d) K8s 呼び出しに個別 timeout と context を設定。(e) Rollback も同様。部分適用は idempotent apply で再試行として扱う。
- テスト案: fake K8s の reactor で Get/Update を遅延・エラーさせ、PushConfig がブロックしない/タイムアウトする、エラーがレスポンスと状態に現れる、同一設定の再 push で reconcile が再試行される、Push 中にプロセス kill→再起動で config と active が一致することをテスト。

### C-10 [Critical] 起動時 reconcile が無期限ブロックし得る＋K8s client の timeout/QPS 未調整

- 分類: 起動障害・可用性
- 該当箇所: `internal/control/control.go:450-452`（`srv.reconcile(context.Background())`）、`internal/runtime/k8s/reconcile.go:54-113`（各 object を逐次 Get/Create/Update）、`117-153`（Observe は 1 workload ずつ Get）、`internal/app/control.go:263-293`（`kubernetes.NewForConfig` に Timeout/QPS/Burst 未設定）
- 証拠: `reconcile` は context の deadline を持たない。client-go の既定 rest.Config は HTTP タイムアウト 0 かつ rate limiter QPS 5/Burst 10。起動時に `control.New` が HTTP listen 前に reconcile を完了まで待つ。API サーバが接続ハング/高遅延だと `RunControl` が `gateway.Serve` に到達せず、liveness probe は接続拒否 → Pod 再起動の CrashLoop。逆に API が即エラーで起動しても、reconcile は再試行されず、初期状態のまま（C-09 の no-change 問題と相乗）。`Observe` は `ListWorkloads`/`GetWorkload` 每回に全 pod/OCI workload 分の Get を行うため、client-go QPS 5 では 5 workload 超で UI ポーリングが深刻に遅延し、他 reconcile と競合する。`gateway.Serve` の ACME `ManageSync(ctx, domains)` も起動時に無期限で外部 ACME サーバへ接続し、同様に listen 遅延→CrashLoopになり得る（`internal/gateway/tls.go:78-89`）。
- 修正案: 起動時は短い timeout（例 10s）で reconcile を試み、失敗しても serve を開始して背景 reconciler goroutine で backoff 再試行（C-09 と統合）。`rest.Config` に `Timeout`・必要なら `QPS`/`Burst` を明示設定。Observe は informer/watch またはキャッシュ + 単一 refresher に置き換え、每 API リクエストで K8s を呼ばない。ACME も timeout 付きで非同期化または起動を妨げない設計に。
- テスト案: fake clientset の Get をブロックする reactor で `RunControl`/`control.New` が定時内に ready になること、background reconcile が解放後に完了すること。client-go rate limiter の呼び出し回数を計測し ListWorkloads 1 回で K8s GET が 0–1 回になること（キャッシュ化後）。

### C-11 [Critical] Readiness/Liveness が実状態を反映しない（`/healthz` 固定、`/readyz` 浅い、workload probe なし、status も実疎通を反映しない）

- 分類: 観測性・運用・可用性
- 該当箇所: `deploy/k8s/base.yaml:181-203,287-309`（control/isolate-runner とも liveness/readiness が `/healthz`）、`internal/install/manifest.go:231-243,335-336,361-362`、`internal/control/http.go:128-146`（healthz 常時 200、readyz は `store.Ping` のみ）、`internal/runtime/isolate/server.go:290-298`（healthz 常時 200）、`internal/runtime/pod/proxy.go:120-140`（wrapper に `/readyz` があるが kubelet probe なし）、`internal/runtime/k8s/render.go:311-355`（Deployment に probe 一切なし）、`internal/control/config_server.go:549-554`（isolate は active digest があれば `deployed`）
- 証拠: manifest は readiness も `/healthz` を指すため `/readyz` は本番で未使用。`/readyz` は `s.store.Ping` のみで、K8s API/artifact dir/S3/SQLite サービス/isolate runner/ディスク空き/書込み可能性を確認しない。起動時の `ensurePrivateDataDir` は書込み probe するが実行中の read-only/disk full 変化は検知不能。Pod workload の Deployment には readiness/liveness/startup probe がなく、Service は child 起動前からトラフィックを流す。isolate runner の healthz は workerd バイナリ不在/起動不能/空き容量 0 でも 200。isolate の WorkloadStatus は control が active digest を見て `deployed` にするだけで、runner 到達性を確認しない。
- 修正案: manifest の readinessProbe を `/readyz` に変更し、liveness は `/healthz` のまま（または軽量健全性）。`/readyz` に DB 書込みプローブ（`PRAGMA` か一時テーブル軽量 INSERT/DELETE）、artifact/S3/databases ディレクトリの書込み可能性、WAL/ディスク状態、K8s API の軽量疎通（オプション）を含める。isolate-runner の `/readyz` は workerd 実行可能性（バイナリ存在/実行テスト）と runtimeDir 書込みを確認。Pod Deployment に `/readyz` 相当の probe を追加（wrapper が child 起動後に ready、app ポートは child 起動前は接続拒否になるため startup/readiness を wrapper 管理またはアプリ側で）。isolate の status は runner の heartbeat/観測と結合し、`deployed` の意味を明確化（例: `active` と `ready` 分離）。
- テスト案: 実行中に data dir を read-only に / DB を破損 / ディスクを満杯にして `/readyz` が 503 になること。workerd バイナリを外して isolate `/readyz` が失敗すること。manifest 検証テストで probe path が `/readyz` であること。

### C-12 [Critical] `mb init` 再実行が一時エラーで資格情報を再生成し既存データを破壊し得る

- 分類: 障害回復・冪等性・データ損失
- 該当箇所: `internal/install/install.go:264-280`（`GenerateCredentials()` を先に呼ぶ、`kubectl get secret` の `outputErr != nil` を一様に新規扱い）、`283-293`（値が空/復号失敗なら fallback の新規値）、`295-304`（apply で既存 Secret を上書き）、`155-240`（実行フロー）
- 証拠: `resolveCredentials` は既存 Secret 取得の任意エラー（APIServer 一時停止、権限、タイムアウト、JSON 破損）を「初回インストール」と同じ扱いにする。新規生成した `master-key`/`internal-secret`/`bootstrap-token` を `kubectl apply` で `motherbase-secrets` に上書きする。master-key が変わると PVC 上の既存暗号化シークレット（`secret_versions`）は全て復号不能。internal-secret が変わると全 workload の bootstrap token（HMAC 派生）が変わり、isolate-runner/control と実行中 Pod の env（Secret 参照は起動時注入、Deployment spec 不変なので既存 Pod は再起動されない）が不整合になる。bootstrap-token も新しくなり、起動中の control が古い値を保持していると `mb init` が出力する token でセットアップ不能。`reuseSecretValue` は欠落/復号失敗時のみ個別に fallback するため、Secret が部分的に欠けた場合も同様。
- 修正案: 既存 Secret の取得で `NotFound` だけを新規作成扱い、それ以外のエラーは即失敗して再試行を促す。既存 PVC / control DB が存在するのに master-key が変わるときは絶対に上書きせず、明示的な `--force-rotate`/エラーにする。Secret 不変なら apply の差分なしを確認。internal-secret 変更時は control/runner/workload の再起動（Deployment annotation による rollout）まで含めて一貫させる。出力する bootstrap token は実際に適用される Secret と一致することを確認。
- テスト案: fake CommandRunner で `kubectl get secret` が一時エラーを返すケース→既存 Secret を保持しコマンド失敗。`NotFound` のみ新規生成。master-key 部分欠損時に失敗すること。Secret 変更後に rollout されること。

### C-13 [Critical] 成果物・シークレット・master.key のファイル永続化が非原子的（fsync なし、クラッシュで恒久破損）

- 分類: 障害回復・データ整合性
- 該当箇所: `internal/artifacts/artifacts.go:128-159`（`writeFileAtomic`: Temp→Write→Chmod→Close→Rename、Sync なし）、`92-102`（既存レコードがあれば `os.Stat` だけ確認しサイズ/hash 検証せず再書込みしない）、`internal/app/control.go:295-335`（secret file: O_EXCL で作成し直接 Write、Sync なし、失敗時 Remove）、`338-351`（空ファイルは恒久エラー）、`internal/secrets/secrets.go:99-131`（master.key も同様）、`internal/control/config_server.go:464-471`（active 更新はメタデータのみ）、`internal/runtime/k8s/reconcile.go` の PVC 保護と独立
- 証拠:
  - `writeFileAtomic` は `fsync`（ファイル/ディレクトリ）をしないので電源断・カーネルクラッシュ後に rename 済みでも 0 バイト/部分内容のファイルが残り得る。`Upload` の既存 digest 経路は `os.Stat` 成功だけでスキップするため、破損した成果物を再アップロードしても修復されない。`RegisterArtifact` 前にファイルを書き、DB 登録が失敗すると孤立ファイルが残る（逆順クラッシュも整合しない）。`Rollback`/`PushConfig` はファイル存在・digest 一致を検証せずメタデータだけで active 化する（isolate `resolveArtifact` は存在のみ、pod は digest 検証するが失敗する）。
  - 初回起動直後、O_EXCL 作成後 Write/Close 前にクラッシュすると空の `master.key`/`internal-secret`/`bootstrap-token` が残り、次回起動は `ParseKey`/`readSecretFile` の「空」エラーで恒久起動不能（自動回復なし、手動削除が必要）。`master.key` は env 未設定時のみだが、ローカル/非 K8s や file モードで影響。
- 修正案: 全ファイル書込みを `O_CREATE|O_EXCL` temp → write → `Sync()` → `Close()` → `Rename()` → ディレクトリ `Sync()` に。secret/master.key は `create+fsync+rename`（既存ファイル存在時は fsync のみ）にし、空/破損ファイルは起動時にバックアップ退避＋再生成の可否を明示（master.key は既存 DB がある場合は再生成せずエラー）。成果物は書き込んだバイトを hash 再計算して検証し、起動時/選択時にサイズ/hash を検証。active 化・rollback 時にファイル存在＋digest 一致を確認し、欠損は 409 等で拒否。`Upload` の既存 digest 経路もサイズ/hash 不一致なら再書込み。メタデータ登録失敗時はファイル削除。
- テスト案: 書き込み途中で停止させる fault injection（書き込み後 rename 前、同期前）、空 master.key/secret ファイルでの起動、0 バイト成果物を登録後の再アップロード＋activate、ファイル削除後の rollback。fsync 呼び出しの単体検証（抽象化 wrapper）。

### C-14 [Critical] 単一 5Gi PVC の共有と無制限成長（ログ・KVS・成果物・S3・SQLite）、KV janitor 無効、削除不能な孤立データ

- 分類: 容量・ディスク満杯・障害分離
- 該当箇所: `deploy/k8s/base.yaml:113-126`（motherbase-data 5Gi）、`internal/install/manifest.go:201-213`、`internal/control/control.go:380-393`（`kv.New` に `JanitorInterval` 未指定）、`internal/data/kv/kv.go:74-101,190-262,288-311`、`internal/store/store.go:115-195`（logs テーブル index/上限なし）、`internal/artifacts/artifacts.go`（GC なし）、`internal/data/s3/storage.go`（容量上限なし）、`internal/data/sqlitedb/sqlitedb.go`（DB サイズ上限なし）、`internal/control/config_server.go` の reconcile（spec から消えた DB/bucket は削除不能）
- 証拠:
  - 制御 DB（control.db + WAL）、成果物、Shared SQLite DB、S3 objects/meta、ログ、acme、secret file が同じ `/var/lib/motherbase` 上。`renderWorkloadVolumes` は別途ワークロード PVC を作るが、S3/SQLite/ログの書込み先は常に control データ PVC。いずれにも quota がない。1 ワークロード（write 権限の KV/S3/SQLite/ログ）が 5Gi を埋めると SQLite の INSERT/UPDATE が `SQLITE_FULL` を返し、control の認証・設定・ログ・UI が一斉に失敗。ホスト監視も PVC 5Gi しか見ない（C-25）。
  - ログは `AppendLog` で追記のみ、retention/prune/rotate なし。`ListLogs` は `message LIKE '%query%'` で全件走査（`internal/store/logs.go:78-143`）。
  - KV は control の生成時に `JanitorInterval: 0` のため janitor goroutine が起動していない（`kv.New` は `interval > 0` のみ起動）。TTL 期限切れ item/lease はその key に再アクセスされるまで残存、`fences` map/lease 名は触れられなくても永続的に残る（`s.fences` 削除なし、`sweep` は leases だけ削除）。KV 値サイズ/キー数/TTL 下限（ttl=0 で無期限）の上限なし。lease の TTL は int64 秒上限まで（実質 292 年）で保持可能。
  - 成果物は世代ごとに無期限蓄積し、workload を設定から削除してもファイル/メタデータを GC しない。Shared SQLite は `DeleteDatabase` が spec に宣言されている DB のみ対象（`databaseSpec` チェック）なので、spec から外した瞬間に API から削除不能になりファイルは残る。S3 も bucket 削除 API なしで spec から外すとオブジェクトは残る。`ListBuckets`/`ListObjects` は全件を走査・返却。設定から削除したリソースのデータが永続的に孤児化。
- 修正案: データ種別ごとの容量クォータ（workload/namespace/全体）と使用量集計、90% 等での警告・書込み拒否／自動退避（M2 housekeeping）。ログ retention（件数/日数/サイズ）と日次パーティション/削除、FTS または少なくとも LIKE の誤用防止。KV に janitor（例 30s–1m）を設定し、キー数・値サイズ・TTL 上限、無期限キーの件数上限を設定。成果物は N 世代/最大サイズ/日数で GC（active/直前は保持）、ワークロード削除時のオプション GC。Shared SQLite/S3 は spec 削除後も管理 API（管理者の明示削除/エクスポート）へ到達可能にし、または GC 方針を決める。なお、control DB をワークロードデータと別 PVC に分離するのが望ましい。
- テスト案: 容量上限を低く設定した環境で S3/SQLite/KV/ログを満杯にし、control の設定・認証が引き続き動作（別ボリューム/クォータ拒否）すること。KV TTL 期限切れが janitor で消えること、leases/fences の境界。ログ retention と削除。成果物世代 GC。

### C-15 [Critical] S3 の全量メモリ処理・二重読み・グローバルロック・無制限リスト

- 分類: 容量・性能・DoS
- 該当箇所: `internal/data/s3/storage.go:46-73`（fsync なし atomic write）、`75-99`（`storePut` が `s.mu.Lock()` で全書込みを直列化、object→meta を別ファイルで書く）、`101-123`（`storeGet` が meta/object を `os.ReadFile` 全量）、`137-172`（`storeListLocked` がディレクトリ全 metadata を ReadFile+Unmarshal+sort）、`internal/data/s3/http.go:123-156`（List 全件生成、MaxKeys=1000 表示だが打切なし/IsTruncated=false 固定）、`158-177`（HEAD でも `storeGet` が全 object を読む）、`179-193`（PUT body 全量）、`internal/data/s3/sigv4.go:28,389-430`（`maxObjectBytes=512MiB`、`verifyHeaderAuth` が body を `readLimitedBody` で読み戻し、`X-Amz-Content-Sha256` ありならもう一度読む。ハンドラの `handlePutObject` でも再度 `readLimitedBody`）、`internal/data/s3/s3.go:187-237,259-283`（Connect Put/Get も全量、ListBuckets が各 bucket 全 metadata 読込）
- 証拠: HTTP PUT は 512MiB を最大 2 回メモリに読み（未署名なら初回＋ハンドラ、署名ありなら検証用＋ハンドラ）、`writeFileAtomic` が書込み中も `s.mu` を保持するため全ユーザーの S3 PUT/DELETE/LIST(RLock 競合) が待たされる。GET/HEAD は object 全体を読み、HEAD でも 512MiB を読み捨て。Connect GetObject は content を protobuf に載せるのでさらに複製。List はオブジェクト数に比例したファイル読み込み＋XML 生成で無制限。認可上 viewer でも ListObjects 可能で、多数オブジェクトで control メモリ/CPU を逼迫可能。
- 修正案: ストリーミング IO（`io.LimitReader` + temp file + `io.Copy`、hash/sig は単一パス、`X-Amz-Content-Sha256` 検証はストリーミングハッシュ）、HEAD は metadata のみ（stat）、PUT/DELETE はバケット単位のロックまたは atomic rename のみ同期、metadata は SQLite/インデックスにしてページネーション（`max-keys`/`continuation-token`）実装、Connect の GetObject/PutObject はサイズ上限とストリーミング化または presigned URL 推奨、ListBuckets は集計カウンタ/オンデマンド計算。fsync/整合性（C-13 同様）。
- テスト案: 100MiB PUT の peak RSS とレイテンシ（ベンチ）、HEAD の読込バイト数 0（object 未読）、10 万オブジェクトで List のメモリ/時間が上限内、並列 PUT のスループット。署名検証で body を何回読むかの計測テスト。

### C-16 [Critical] Shared SQLite のクエリ実行時間・結果サイズ・PRAGMA 制限が不十分＋単一書込み接続ブロック

- 分類: 容量・DoS・データ整合性
- 該当箇所: `internal/data/sqlitedb/sqlitedb.go:213-255`（RW `MaxOpenConns(1)`、RO 4、busy_timeout 10s）、`257-293`（authorizer は ATTACH/DETACH/load_extension と 5 つの PRAGMA のみ拒否）、`369-447`（Query: maxRows 既定 500/上限 1000 だが行数だけ、セルサイズ/レスポンスサイズ/実行時間に上限なし、`validateStatement` 後に `conn.QueryContext` に deadline なし）、`449-491`（Exec も期限なし）、`493-534`（DeleteDatabase と同時実行中のクエリの競合）、`internal/data/sqlitedb/sql.go:18-40`（単一ステートメント検査のみ）
- 証拠:
  - リクエスト ctx は HTTP サーバのタイムアウト（gateway/proxy の route.Timeout=0）を持たず、クライアントが切断しない限り無限実行。`SELECT randomblob(1000000000)` や 1GB BLOB を含む 1000 行、再帰 CTE の無限ループ、巨大クロスジョイン、LIKE 爆発で CPU/メモリを枯渇させる。maxRows によるループ break は `rows.Next` 前にクエリが全計画を実行し得る。
  - authorizer が許可する PRAGMA（`journal_mode=OFF`/`temp_store=MEMORY`/`cache_size`/`locking_mode=EXCLUSIVE` など）や DDL/DML を Exec 実行可能。`PRAGMA journal_mode=OFF` は耐久性/並行性を壊し、`VACUUM` 等は長時間ロック。`VACUUM INTO` のようなファイル出力の可否も制限されていない。
  - RW pool は接続 1。1 つの重い Exec が走ると他の全書込み/`getPools` 呼び出しが無期限に接続待ち（database/sql は ctx deadline なしで待つ）。`getPools` は `s.mu` を保持したまま `openPools`（Ping で busy 待ち）を行うため他 DB の利用もブロック。spec から DB を消しても pools は evict されず FD が残る。DeleteDatabase は in-flight クエリが掴んだ `*dbPools` を Close してファイル削除する競合がある。
- 修正案: Query/Exec にサーバー側 timeout（例: 5–10s）を必須設定し、SQLite progress handler で中断；結果の 1 セル/合計バイト上限（例: 1MiB/16MiB）を設け、超過は 413；`validateStatement`/authorizer で PRAGMA を allowlist 化（user_version/table_info 等のみ）、`VACUUM INTO`/`journal_mode`/`locking_mode` 等を拒否；接続取得を ctx 期限付きにし、`getPools` のロックを open 中に保持しない；pool を spec 変更で evict；DeleteDatabase は active reference/クエリを quiesce してから削除。書込みは単一 writer キュー＋待ち時間上限に。
- テスト案: `WITH RECURSIVE` 無限/`randomblob(1e9)` を timeout で中断できること、セル上限超過拒否、危険 PRAGMA 拒否、並列 Exec 1 本が詰まっても他 DB/読取が応答すること、DB 削除中の in-flight で panic/データ破損しないこと。

### C-17 [Critical] ログ経路のサイレント欠落・大量小 commit・購読者 drop 不可視・無制限リプレイ／購読

- 分類: 観測性・データ損失・容量
- 該当箇所: `internal/control/http.go:355-427`（`limit` 2MiB、`maxRuntimeLogEntries=1000`、各 entry を別 `AppendLog`＝別 commit、途中失敗は部分保存）、`internal/runtime/pod/logs.go:18-24`（`maxLogLineBytes=64KiB`、`logQueueSize=256`、`logBatchMax=100`、`logSendTimeout=5s`）、`57-70`（queue full で最古を暗黙 drop）、`125-150`（送信失敗/非 2xx は debug のみ、再試行なし）、`internal/logging/broadcaster.go:13-14,39-72,84-101`（buffer 256、満杯 drop、Dropped 集計のみ、subscriber には通知せず）、`internal/logging/service.go:107-203`（Subscribe→backlog 再生、1000 件ループの無制限リプレイ、live は lastSentID より小さい/同じを skip するだけでギャップ検出なし）、`internal/store/logs.go`（retention なし）、`apps/web/src/_log-buffer.ts:261-285`（1 件ずつ `onEntries([entry])`、`logs-page.tsx:62-65` で毎回 merge）、`logs-page.tsx:49-66,79-88,230-243`（live 開始で afterId=0 から全履歴リプレイ、level FATAL を選択肢に出すが server は拒否）
- 証拠:
  - `maxLogLineBytes 64KiB × logBatchMax 100 = 6.4MiB` は control の `runtimeLogBodyMaxBytes 2MiB` を超える。大きな行が混ざったバッチは 413 で全体破棄（pod 側は debug ログのみ、運用 logger は Info で不可視）。
  - pod 側 queue 256 満杯で最新を入れるため最古を黙って捨てる。送信失敗時もバッチ全体を捨てる。再送/バックオフ/ディスクバッファなし。control 側の 1000 件が 1 件ずつ別 fsync commit なので、実際に 1000 行のバッチが届いても完了前に 5s timeout になりやすい（pod 側も破棄）。途中エラーで一部のみ保存され、冪等キー/offset なし。
  - Broadcaster の drop はグローバル `Dropped()` に増えるが API/UI/メトリクスに露出せず、WatchLogs は drop を検知しない。backlog 再生中に live バッファが溢れたエントリは ID ギャップのまま永久欠落。WatchLogs に合計件数/上限がなく、`AfterId=0`（UI の live 開始既定）で全履歴を 1000 件ずつ無制限に再生するので、巨大ログ DB で長時間 DB/CPU/ネットワークを消費。購読数/stream 数の上限なしで、各購読は 256×最大 64KiB ≈ 16MiB を保持し得るため、viewer でも多数 stream で OOM。
  - UI は 1 件受信ごとに 500 件の Map 再構築＋sort（O(N·500 log 500)）。履歴は 200 件固定で `before_id` ページング未使用。検索は履歴が `message LIKE` のみ、live は client 側で attrs も検索するため不一致。UI の FATAL 選択は `normalizeLevel` が DEBUG/INFO/WARN/ERROR のみ許可するため毎回エラー。
- 修正案: (a) runtime logs は 1 リクエスト分を単一 TX でバッチ INSERT（`AppendLogs`）、件数上限に加え合計バイト上限で batch を分割可能にし、部分失敗の扱いを明示。pod 側送信はバイト予算でバッチ分割、queue pressure/drop のカウンタとログ、再試行（指数 backoff、次バッチで欠落を補えるようキュー保持）、非 2xx を warning 以上で記録、送信順序保証。(b) control の body 上限を送信側と一致させるか送信側を上限内に分割。(c) Broadcaster は購読者ごとの drop 数/欠落開始 ID を返し、WatchLogs は gap を検知したら DB から再クエリ（racy な live のみに頼らない）または drop をストリーム内イベントとして通知。buffer あふれ時はブロックせず最古を落として cursor を通知可能に。購読数上限（例 per user / global）、WatchLogs に件数/時間上限または AfterId=0 の最大リプレイ件数制限。(d) ログ retention + `LIKE` の cost 対策（FTS5）。
- テスト案: 64KiB 行を含むバッチ（100 件）が受け入れられること、pod queue overflow/送信失敗で drop メトリクスとログが出ること、control が 500 を返す間の再送で欠落が可視化されること。Broadcaster buffer 256 を超えて Publish し WatchLogs が欠落を再取得/gap 通知できること。1000 件 post の SQLite コミット回数が 1 であること。FATAL 選択の 400 修正。

### C-18 [Critical] control SQLite `MaxOpenConns(1)` と每リクエスト書込み・同期ログ INSERT による直列化／ヘッドオブラインブロック

- 分類: 性能・可用性
- 該当箇所: `internal/store/store.go:55-56`（`SetMaxOpenConns(1)`、`SetMaxIdleConns(1)`）、`internal/auth/service.go:481-528`（Cookie 認証も Bearer 認証も毎リクエスト DB 参照、`authenticateBearer` は `UpdateTokenLastUsed` を毎回 UPDATE）、`internal/gateway/gateway.go:191,223-234` と `internal/control/http.go:61-80`（gateway と apiHandler の両方で認証経路）、`internal/store/sessions.go:24-49`（期限切れセッションを read パスで DELETE）、`internal/logging/handler.go:74-122`（slog 1 件ごとに同期 `AppendLog`）、`internal/control/control.go:321-330`（control logger は stderr+store の tee で全 INFO 以上が SQLite 書込み）
- 証拠: 全 API リクエストが認証の SELECT/UPDATE（トークン使用時は UPDATE の書込み）と 1 接続の SQLite を奪い合う。ハンドラのクエリ、`logging.Handler` の同期 INSERT（commit/fsync）、`/internal/runtime/logs` の 1 件 1 commit、`/readyz` の `Ping` も同じ 1 接続。長い `ListLogs LIKE` や巨大 YAML/artifact メタ処理、`WatchLogs` のバックログクエリが走ると、認証・設定・ヘルスチェック・ログ保存すべてが待たされる。WAL 設定はあるが読み取りも含めて接続 1 なので WAL の並行読取を活かせていない。busy_timeout 10s は接続待ちではなくロック待ちの上限で、`database/sql` の接続取得は ctx deadline がなければ無期限。セッション期限切れ掃除の定期ジョブは存在せず `DeleteExpiredSessions` は未使用（`internal/store/sessions.go:58-62`）、API token 使用時刻 UPDATE は取りこぼしも無視。
- 修正案: control.db に read pool（複数接続、WAL 前提）と単一 writer キュー/接続を分けるか、`MaxOpenConns` を適切に増やし WAL 読取並行性を使う。`last_used_at` はメモリ集約して数秒–分間隔でバッチ UPDATE（または接続ごと/間引き）、認証結果の短 TTL キャッシュ（revoke は明示 purge）。ログは非同期バッチ INSERT＋リングバッファ＋drop カウンタにし、ハンドラの同期書込みを廃止（または最小レベル）。クエリ/接続取得に ctx 期限。セッション期限切れの周期削除（index は既存）。`/readyz` の Ping も writer が詰まると失敗する点を理解し、別接続/専用 probe に。
- テスト案: 100 並列認証 API + ログ大量発生時の p95/p99 レイテンシと待ち時間分布（ベンチ）。`ListLogs` の大テーブル検索中に `/readyz` と認証が応答すること。`last_used_at` 更新回数が N 秒で 1 回程度に間引かれること。期限切れセッション件数が増えないこと。

### C-19 [Critical] 観測性の基礎欠落（アクセスログ・request ID・metrics・trace・audit・runner ログ集約）

- 分類: 観測性・診断・運用
- 該当箇所:
  - `internal/gateway/gateway.go:143-169,223-233`（panic 以外のアクセスログなし、認証失敗は Debug）、`internal/gateway/proxy.go:117-135`（proxy 失敗・timeout は `logger.Debug`、本番 logger は control の `MinLevel: Info` で捨てられる）
  - `internal/control/control.go:202-204,321-330`（app logger は stderr LevelInfo、control は tee。log level を変える設定/フラグなし）
  - `internal/app/isolate.go:92`（isolate-runner は stderr テキストロガーのみで logging.Handler 不使用→SQLite ログ/UI に出ない）、`internal/runtime/isolate/workerd.go:193-203`（workerd stdout は Debug、stderr は Warn、minimalWorkerdEnv で workerd 側ログが runner stderr へ）、`internal/runtime/isolate/wasm.go:240,304-310`（失敗時 stderr のみ）
  - `internal/logging/handler.go:28-33`（シークレット redaction なし）、`internal/auth/service.go:441-450`（ログイン失敗の監査ログなし）
  - メトリクス/トレース/request-id/access-log の実装ファイルなし（`grep` で該当なし）
  - `internal/hostmonitor/collector.go:82-169,140-147`（初回 CPU=0、前回サンプルとの差のみ）、`deploy/k8s/base.yaml`/`manifest.go`（cgroup metrics 収集なし）
  - `apps/web/src/screens/overview-page.tsx:129-148`（3 秒ごとに host metrics をポーリングするのみ、workload 状態は mount/手動 refresh のみで stale）
- 証拠/影響:
  - 5xx の proxy 失敗、認証失敗、timeout が本番レベルで記録されない（Debug は `storeHandler.MinLevel=Info`、app logger LevelInfo）。リクエスト ID がないため、エラーログ・proxy ログ・control ログ・runner ログを相関できない。HTTP メソッド/パス/ステータス/レイテンシの structured access log もない。
  - isolate ワークロード（JS/Wasm）の `console.log` は workerd stdout の Debug で実質破棄。isolate runner/workerd の警告・起動失敗・OOM kill は runner の stderr（Pod container log）にしか出ず、Web UI のログ画面・SQLite 履歴・CLI からは見えない。Pod の wrapper 自身のログも control に送られない（送るのは child の stdout/stderr のみ）。
  - 監査: 秘密設定/削除、API token 作成/失効、ログイン成功/失敗、設定 push/rollback の操作主体・結果の構造化監査ログが存在しない（一部の成功 INFO だけ）。異常通知・アラート・メトリクスエンドポイントもなし（M2 予定だが M1 の「運用」として診断性が不足）。
  - hostmonitor は呼び出し時の点サンプルのみで、初回 CPU は常に 0%（`havePrevCPU` false）。CPU 差分は呼び出し間隔に依存（複数 UI クライアント/API 呼び出しで間隔が変動）。履歴は UI 側 60 点のみでリロード消失。`readDisk` は `Bfree` を使用し `Bavail` でないため非 root が使えない root 予約分を空き容量に含み使用率を過小表示（`collector.go:311-327`）。`DiskPath` は data dir（PVC 5Gi）でノード root/emptyDir/container log は監視外。`CPUCount` は `runtime.NumCPU()` で cgroup quota 非対応。コンテナに resource limit がないため現状「host」値と混在するが、limits 導入後は不一致になる。
- 修正案: 共通 HTTP middleware で structured access log（request_id 生成/伝播、method/path/status/latency/principal kind/bytes、5xx は Error、4xx は Warn 等）と panic の request_id 付与。`X-Request-Id` を gateway→proxy→runner→control へ伝播。ログに redaction 層（key 名 token/secret/password/authorization/cookie 等を伏字）。isolate-runner と pod-wrapper も control の logging batch endpoint へ構造化ログを送信（source=runner/workload-wrapper、workerd console を INFO で取り込む、overflow も記録）。監査用 `audit_logs`（actor/action/resource/result/reason/request_id/at）を store に追加し、認証・秘密・トークン・設定・成果物・rollback を必ず記録。`/metrics`（Prometheus 形式、できれば内部限定）で HTTP 件数/レイテンシ、Broadcaster dropped、subscriber 数、workerd プロセス数/RSS/kill 数、SQLite WAL/DB サイズ、K8s reconcile 時間/結果、キュー深度を露出。hostmonitor はサーバー側の一定間隔 sampler（例 5s）＋リング履歴にし、cgroup v2（CPU/memory/io）とノードファイルシステム（dataDir の mount 元、emptyDir の backing）を分けて収集。UI の Overview は workload 状態も指数 backoff でポーリング/SSE 化。
- テスト案: request_id がアクセスログ・下流ログ・プロキシエラーログに同一値で出ること、5xx/timeout が Info/Warn 以上で出ること、logger に secret 値を渡しても出力に含まれないこと、Workload console 出力がログ API に出ること、`/metrics` のカウンタ増加、hostmonitor の初回/差分/履歴/disk 計算単体テスト。

### C-20 [High] bootstrap token の平文ログ出力と redaction 欠如

- 分類: 秘密管理・観測性
- 該当箇所: `internal/app/control.go:209-211`（`logger.Info("bootstrap token loaded from file", "token", opts.BootstrapToken, "path", ...)`）、`internal/app/control.go:202`（logger は stderr）、`internal/logging/handler.go:28-33`（caller 責任、redaction なし）
- 証拠: secret ファイルモード（`MOTHERBASE_BOOTSTRAP_TOKEN` 未設定、K8s 以外の既定）で起動すると bootstrap token 全文が stderr/container log に出る。bootstrap token は初回 admin 作成権限を持つ。container log は K8s の log API/ノード上のログファイルに残る。`internal-secret` はファイルロード時に Warn でパスのみ（値は出さない）だが、他の logger 呼び出しで token/secret 属性を追加すれば store handler がそのまま永続化する。
- 修正案: token 値は絶対に出力しない（path のみ、または token は prefix/マスク）。`logging.Handler` に属性名ベースの redaction（token/secret/password/authorization/cookie/key 等）を入れ、テストで保証。stderr 側 app logger にも同様のラッパー。
- テスト案: bootstrap token ファイル起動時の stderr と SQLite logs に token 全文が含まれないこと。redaction 対象属性が伏字になること。

### C-21 [Critical] OIDC/Passkey 未認証フローのメモリ増幅・O(N²) purge・IdP 每回接続、および OIDC ユーザー同定の乗っ取り

- 分類: 認証・容量・DoS（一部観点外だが重大）
- 該当箇所: `internal/auth/oidc.go:25,99-124,126-190`（`oidcStates` map、purge は insert/consume 時のみ、OIDC login URL 每回 `oidc.NewProvider(ctx, issuerURL)` で discovery 外部 HTTP）、`192-307`（callback で token exchange 外部 HTTP を r.Context のみで実行、サーバー timeout なし）、`309-361`（provisionOIDCUser）、`internal/auth/passkey.go:86-124,187-240,289-357`（`passkeySessions` 同様、LoginBegin は未認証）、`internal/auth/perimeter.go:28-78`（CF Access 每リクエストで `oidc.NewRemoteKeySet` + Verifier 生成→JWKS 取得キャッシュなし）、`internal/auth/service.go:353-401,406-450`
- 証拠:
  - PasskeyLoginBegin / OIDCLoginURL は未認証で呼べる。insert 前に `purge...Locked` が map 全件を走査し、その後要素追加。TTL 5 分/10 分の間に大量の開始リクエストを送ると、map サイズ増大＋1 回ごとの全走査で O(N²) CPU、メモリも無制限（上限件数なし、定期掃除なし）。OIDCLoginURL は每リクエストで IdP の discovery を外部 HTTP（timeout はリクエスト ctx のみ）で行い、IdP 障害/遅延が未認証エンドポイント経由で control の goroutine/接続を占有する。Cloudflare Access は JWT 検証のたびに new RemoteKeySet を作るため JWKS をキャッシュできず、認証済み全リクエストが CF certs エンドポイントに依存（遅延/障害・レート）。
  - `provisionOIDCUser`: 候補 username が既存ユーザーと一致するとき `email == "" || existing.Email == "" || strings.EqualFold(existing.Email, email)` ならその既存ユーザーを返す（`oidc.go:338-343,355-358`）。`SetupAdmin` が作る admin は email が空（`auth/service.go:385`）なので、`allowed_emails` 未設定の OIDC モードでは、IdP 側で `preferred_username=admin` かつ email なし/空の主体がログインすると既存 admin としてセッションが発行される。email が既存ユーザーと空の場合も同様。OIDC subject を保存・照合していないため、IdP 内の別主体・username 再利用でアカウント混同が起こる。allowed_emails 設定時でも role=Admin になる仕様上、既存 admin との identity merge は危険。
  - PasswordLogin は失敗が監査ログに残らず、ロックアウト/ユーザー単位制限なし（C-03 と併せて）。
- 修正案: (a) OIDC/Passkey state map に最大件数（例 1000–10000）と定期 cleanup goroutine、purge は挿入時全走査ではなく期限順キュー/遅延削除、更に `OIDCLoginURL` に専用レート制限（IP 毎）。(b) `oidc.Provider`/JWKS verifier を issuer URL 単位でキャッシュ（key rotation は RemoteKeySet に任せる）、discovery と token exchange に短い timeout（例 5–10s）、Cloudflare Access verifier を設定変更時のみ再生成。(c) OIDC は `(issuer, subject)` をユーザーに永続保存して照合（新規ユーザーは一意な username を生成）、email 空/不一致による既存ユーザー返却を禁止、allowed_emails の役割付与ルールを再確認。既存 admin へのログイン試行は拒否/別ユーザー作成。
- テスト案: 未認証で 1 万回 LoginBegin/OIDCLoginURL を送りメモリ/CPU が上限内、定期掃除で map が縮むこと。IdP discovery が呼ばれないキャッシュテスト。OIDC subject が異なるが username=admin, email="" の主体が admin としてログインできないこと（重大回帰テスト）。CF JWKS 取得回数がリクエスト数に比例しないこと。

### C-22 [High] Workload リソース制限・暴走防止ガードの穴（既定なし・Pod wrapper 固定 256MiB・CPU なし・cgroup 不使用・RSS ポーリング）

- 分類: 容量・暴走防止
- 該当箇所: `internal/runtime/k8s/render.go:434-461`（`Resources.CPU/Memory` が空なら Limits なし、Requests 未設定、GPU のみ）、`internal/configspec/validate.go:391-398`（quantityRE のみ、負値もマッチし正値検証なし）、`internal/runtime/pod/run.go:34,383-411,496-498`（wrapper が `MOTHERBASE_MEMORY_LIMIT_BYTES` 未注入のため既定 256MiB を適用、RSS を `/proc` 全走査で 100ms 毎）、`internal/runtime/isolate/workerd.go:218-226,278-301`（RSS ポーリング 100ms、kill は pgrp）、`internal/runtime/isolate/wasm.go:84-96,157-164`（linear memory pages 上限のみ、wazero memory limit）、`deploy/k8s/base.yaml`・`manifest.go`（control/isolate-runner に resources なし）、`internal/runtime/isolate/proc_linux.go:25-74`、`internal/runtime/pod/proc_linux.go:25-74`
- 証拠:
  - 設定で resources を書かなければ Pod は CPU/Memory limits なし・requests なし（QoS BestEffort）、OCI Pod も同じ。設定しても `limits` のみで `requests` なし。control/isolate-runner はそもそも limits なし。
  - `renderContainerEnv` は wrapper に MemoryLimitBytes を渡さないため、wrapper は常に既定 256MiB で child を kill する。workload が `resources.memory: 512Mi` を指定しても Pod container OOM より先に wrapper が 256MiB で殺す（逆に 64Mi 指定でも wrapper 上限は 256MiB のまま）。CPU guard は pod wrapper/workerd/wasm 本体にはなく、K8s CPU limit を設定しない限り無制限。
  - メモリ監視は RSS の 100ms ポーリングのみで、cgroup の memory.current/swap、OOM score、CPU throttling は見ない。100ms 間の急激な確保でホスト OOM を許す。RSS 計算は `/proc` 全 PID を走査するため、ローカル実行や /proc 共有時は負荷が高く、プロセス数×10/秒で増幅。スワップ使用は RSS に出ない。
  - Wasm は linear memory のページ上限（最大 4096 ページ=256MiB、設定メモリがそれより大でも頭打ち）のみで、host 側の table/imports/コンパイルメモリは別。workerd は `MemoryLimitBytes` の RSS 上限のみ。
  - config の負の quantity（`-1` 等）は `quantityRE` を通り、`PushConfig` の保存後 reconcile の `renderResources` で `ParseQuantity` 失敗（または負の limit）となり、設定は保存済みで push は成功、K8s には適用されない（C-09 と相乗）。
- 修正案: ワークロードに既定の requests/limits（例: cpu 100m/1, memory 128Mi/512Mi、OCI は必須または明示的 unlimited opt-in）を設定し、`resources.memory` を wrapper の `MOTHERBASE_MEMORY_LIMIT_BYTES` に反映（または wrapper ガードを廃止し cgroup に一本化）。control/isolate-runner にも requests/limits。validation で ParseQuantity＋正値チェック、limits≥requests、CPU 妥当性。暴走防止は cgroup v2 の memory.max/memory.swap.max/cpu.max を基本にし、RSS ポーリングは補助・cgroup 单位読み取りに。isolate runner の合計メモリ/プロセス数上限を設定。`proc_linux.go` の走査を cgroup.procs/自 pgrp の限定列挙＋statm 定期サンプリングに。
- テスト案: 各 runtime の不正/負/過大 resources の検証テスト（PushConfig 前 400）。wrapper が設定 memory に従うこと（64Mi/512Mi）。cgroup 制限下で memory/Cpu 上限が効くこと（E2E）。proc 走査のベンチ。

### C-23 [High] 停止・クラッシュ時の孤児プロセス／タイムアウト整合／PID1 ゾンビ

- 分類: 障害回復・プロセス管理
- 該当箇所: `internal/runtime/isolate/workerd.go:165-170`（`SysProcAttr{Setpgid: true}` のみ、Pdeathsig なし）、`internal/runtime/pod/run.go:221-226`（同）、`internal/app/isolate.go:132-162`（`httpServer.Shutdown` 15s → `closeIsolateServer` 15s を直列、Pod terminationGrace 30s と同じ）、`internal/runtime/isolate/server.go:236-264`（ctx timeout 後も `<-drained` を無期限に待つ構造、`timedOut` でも Drain 完了を待ってから返る）、`internal/runtime/pod/run.go:343-356`（logs flush を ShutdownTimeout まで）、`internal/runtime/isolate/server.go:216-265`、`Dockerfile:34-44`（PID1=motherbase、tini/init なし）
- 証拠:
  - workerd/pod child は独立プロセスグループ（Setpgid）で、親が SIGKILL/OOM で死んだ場合の `Pdeathsig` がない。ローカル実行（`motherbase isolate-runner` / pod-wrapper）やコンテナ外では親死後も子が残存し得る。コンテナ内では runtime が cgroup 全体を殺すが、停止猶予超過で SIGKILL されると workerd の cleanup（temp dir 削除/子 kill）は走らない。
  - isolate-runner の停止は `httpServer.Shutdown(15s)` 完了後に `Server.Close(15s)` を別タイムアウトで直列実行するため最大約 30s+ で Pod の `terminationGracePeriodSeconds: 30` を超え得る。`Server.Close` は ctx タイムアウト後も `<-drained` を待つため、ハンドラが ctx を無視/遅延すると Close が返らず SIGKILL へ。
  - Dockerfile は PID1 に motherbase を直接起動（`--init`/tini なし）。GO ランタイムは自分の `exec.Cmd` 子だけ reaps し、workload が fork した孤児（pod/oci/js-pod）は PID1 に reparent されるが wait されず、長時間稼働でゾンビが蓄積する。
  - `stageArtifact` は起動毎に `/tmp`（`os.MkdirTemp("")`、コンテナ root FS/ノード ephemeral）へ成果物全体をコピーする。最大 256MiB×レプリカ×再起動で root FS/ephemeral を圧迫し、SIGKILL 時は `defer RemoveAll` が走らず残る（コンテナ再作成で消えるが、同一容器内で再起動しない場合やローカルでは残留）。
- 修正案: `SysProcAttr` に `Pdeathsig: SIGKILL`（Linux）を設定（親死で子を殺す）、または専用 init を挟む。entrypoint に tini/dumb-init を入れ PID1 ゾンビ回収とシグナル転送を保証。isolate の停止は単一の共有期限（例: terminationGrace の 80%）で Shutdown と Close を同時進行/共有コンテキストにし、Close は ctx 期限で必ず返る（`<-drained` 無期限待ちをやめ、期限後は kill して強制終了）。stageArtifact は PVC/専用空きボリュームまたは direct exec/read-only bind でコピーを廃止、サイズ上限・ephemeral-storage limit を設定。
- テスト案: 親プロセスを SIGKILL して workerd/child が生存しないこと（Pdeathsig）。孤立 fork を発生させる Pod で PID1 がゾンビを回収すること（tini 導入テスト）。Close をブロックするハンドラを注入し ctx 期限内に返ること。再起動 N 回で stageArtifact 一時ファイルが残らないこと。

### C-24 [High] クライアント側の全量メモリ・全件再送・UI 性能/整合性

- 分類: 性能・容量・UI 観測性
- 該当箇所: `internal/cli/cli.go:359-390`（`collectArtifacts` が全ワークロードの成果物を `os.ReadFile` で同時にメモリ保持）、`403-466`（`runPush` が毎回全成果物をアップロード、変更なしでも再送、push 失敗でアップロード済みが孤立）、`178`（HTTP client 2 分タイムアウトのみ、リトライ/分割/進捗なし）、`587-627`（secret set が stdin 全量 `io.ReadAll`）、`internal/cli/format.go:53-81`（writeFileAtomic fsync なし）、`internal/control/http.go:33` + `artifactReadMaxBytes=256MiB`（サーバーも全量メモリ）、`apps/web/src/screens/s3-page.tsx:195-225`（ファイルを `arrayBuffer()` 全量読みして protobuf PUT、進捗/キャンセル/分割なし、presigned URL 未使用）、`apps/web/src/screens/overview-page.tsx:86-148`（host 3s 無限ポーリング、workload 状態は初期/手動取得のみ）、`apps/web/src/screens/logs-page.tsx`/`_log-buffer.ts`（C-17 の 1 件毎 merge、履歴 200 固定、FATAL 選択不可）、`internal/webui/webui.go:29-52,55-78`（`lookupRegularFile` が每アセット要求で embed FS 全体を WalkDir、ハッシュ付きアセットに Cache-Control/ETag なし、eager import で初期 JS 293K + CSS 33K、code-editor 343K は lazy）
- 証拠/影響:
  - CLI push は全 artifact をメモリに読んでから順次 1 つずつ protobuf 送信するため、合計サイズ分のピークメモリ（例: 256MiB×5=1.28GiB）＋HTTP ボディ複製。毎回全成果物を再アップロードする（digest 比較なし）ので変更なし push でも大転送。把握している HTTP タイムアウト 2 分で大きなアップロードが途中失敗しやすく、再試行の resume なし。サーバーも 256MiB を全量受信し、並列アップロード制限なし。
  - S3 UI は 512MiB 近いファイルをブラウザで ArrayBuffer 化＋protobuf 化するためタブ OOM。Web UI のログ live は C-17 の通り 1 件ごとの O(500 log 500) 更新。Overview は host メトリクスのみ 3 秒毎、workload 状態は stale のまま。ログ履歴は最新 200 件固定で古いログへ遡れない（サーバーの `before_id` 未使用）。`lookupRegularFile` はリクエスト每に全埋め込みファイルを WalkDir しており無駄。
- 修正案: CLI はストリーミングアップロード（client streaming/チャンク、ファイル単位で逐次読み、全体を同時保持しない）、サーバー側で digest 既存ならスキップ（ListArtifacts/HEAD 相当）、ローカルで SHA-256 計算して同一 digest を POST しない、size 上限事前チェック、リトライ/レジューム、push 失敗時の孤児成果物 GC。UI は、ログをチャンク受信キュー＋差分 append＋仮想化し、Web Worker でフィルタ、表示件数/レート制御、履歴ページングを行う。Overview は workload 状態も一定間隔（指数 backoff、visibility 時のみ）で更新。asset は起動時にハッシュ→ファイル対応を事前構築し、`Cache-Control: public, max-age=31536000, immutable` をハッシュ付き assets に付与、ルート/重要でない画面を lazy 化、gzip/br 配信。
- テスト案: CLI push で 5×100MiB 模擬成果物の peak RSS（ストリーミング化後はファイルサイズ非依存）と、変更なし再 push のアップロード 0 回。S3 500MB ファイルを UI/presign 経由で扱えること。ログバースト 1000 件の UI フレーム/レンダリング時間ベンチ。WebUI 静的ファイル応答で WalkDir が 1 回であること、Cache-Control/ETag の単体テスト。

### C-25 [High] hostmonitor の精度・対象範囲・履歴・アラート欠如

- 分類: 観測性・容量監視
- 該当箇所: `internal/hostmonitor/collector.go:80-169`（初回 CPU=0、呼び出し間隔依存の差分）、`218-261`（MemTotal−MemAvailable、ホスト /proc 基準）、`311-327`（`Bfree` 使用）、`internal/control/control.go:413-417`（`DiskPath: DataDir`）、`internal/control/services.go:94-124`（API 每回 Sample）、`apps/web/src/screens/overview-page.tsx:129-148`（3s クライアントポーリング）、`apps/web/src/_metrics.ts:52-58`（60 点で丸め）、`deploy/k8s/base.yaml`/`manifest.go`（cgroup/limit なし、アラートなし）
- 証拠: 上記 C-19 の通り。`Bfree` は root 予約ブロックを含むため非 root（UID 1000）の実書込み可能容量より大きく見える。ディスクは PVC 5Gi のみで、ノードの root FS / emptyDir（isolate runtimeDir）/ container log / stageArtifact `/tmp` を監視しない。CPU は `/proc/stat`（ホスト全体）で cgroup quota を反映せず、メモリはホスト `/proc/meminfo`。`CPUCount` も cgroup 非対応。メトリクス API を UI が 3 秒毎に叩くため、複数クライアント/タブがあると Sample ロックと procfs 読取が頻発し、サンプル間隔もクライアントごとに独立（サーバー側系列がない）。容量逼迫の警告/通知/自動退避は未実装（M2 予定）だが、M1 の「ホスト監視・保護」として現状は限定的。
- 修正案: サーバー側で一定間隔サンプリング（例 5s）＋リングバッファ（例 15 分/1 時間）を保持し、履歴 API を提供。`Bavail` を使用し、dataDir のマウント元とノード root/emptydir の fs を分けて報告。cgroup v2 の CPU（cpu.stat usage/throttling）と memory（memory.current/max/events）を `self`/Pod cgroup で読み、ホスト値とコンテナ値を区別。初回サンプルは短い差分（例 100ms–1s の2回読み）で埋めるか `unknown` 表示。閾値超過（ディスク 85/90%、メモリ、CPU throttling）でログ/通知、自動退避フックを設計。UI は visibility に応じてポーリング停止（Page Visibility API）。
- テスト案: 初回 Sample の CPU が 0 固定でないこと、Bavail 切替の単体テスト、cgroup v2 疑似ファイルでコンテナ limit/使用量を正しく読むこと、履歴保持・API 上限、ディスク逼迫時の警告イベント。

### C-26 [High] K8s 構成検証と reconcile 適用順・フィールド差分の穴

- 分類: 構成検証・障害回復
- 該当箇所: `internal/configspec/validate.go:391-398`（resource quantity の正値検証なし）、`669-690`（egress wildcard `*.example.com` を許可）、`internal/runtime/k8s/render.go:655-697`（`resolveAllowlist` が wildcard をそのまま DNS lookup→失敗）、`internal/runtime/k8s/reconcile.go:274-299`（Deployment 適用）、`76-112`（sortObjects 後の順序で適用）、`766-775`（Deployment→NetworkPolicy→PVC→Secret→Service の辞書順）、`internal/runtime/k8s/reconcile.go:301-341`（`deploymentMatches` は一部フィールドのみ比較）、`485-518`（PVC はサイズ/ストレージクラス変更を無視）、`internal/control/config_server.go`（保存後に render エラー）
- 証拠:
  - 新規ワークロード作成時、`sortObjects` により Deployment が Secret（トークン）・NetworkPolicy・PVC より先に apply される。Pod は Secret/PVC 不在で起動失敗し、NetworkPolicy 適用前に通信可能な短い窓ができる。K8s が kubelet の再試行で回復してもイベント/起動遅延/セキュリティギャップが生じる。失敗時は途中で中断し後続オブジェクトが未適用。
  - `deploymentMatches` は Replicas/TerminationGrace/AutomountSAToken/Container の一部（Name/Image/Command/Args/Env/VolumeMounts/Ports/Resources/SecurityContext/Lifecycle）/Volumes を比較するが、PodSpec の他の未来フィールドや Template の一部などは比較外（現状 Render が触る範囲は概ねカバーだが、変更追加時の見落としリスク）。`applyPVC` は metadata 以外を無視し、宣言した容量増減/StorageClass 変更を適用せずエラー/警告も出さない。
  - `validEgressEntry` は `*.domain` を許容するが `resolveAllowlist` は `resolveHost(ctx, "*.example.com")` を呼び DNS エラー/解決不能で render 全体が失敗。しかも保存後に render/reconcile するため Push は成功したように見える（C-09）。ECS の DNS 解決結果を静的に CIDR 化するため、CDN の IP 変更で egress が壊れ、定期 reconcile もないので自動追従しない。
  - 負/不正 quantity は validation を通り、保存後の render で失敗。Push 時点で 400 にならない。
- 修正案: 適用順を依存関係順（Namespace/Secret/PVC/Service/NetworkPolicy→Deployment など）に明示。全オブジェクト適用を可能な限り idempotent 継続（1 つ失敗しても他を試し、エラーを集約）し、次回 reconcile で再試行。`deploymentMatches` は PodSpec 全体の正規化比較（または SSA/desired-state hash）で重要フィールドの漏れを防ぐ。PVC はサイズ拡張（allowed）を適用し、縮小/SC 変更は明示エラー/status に。egress allowlist の wildcard は validation で拒否するか実装（または CIDR のみ）し、DNS 解決は reconcile/保存前に検証＋解決結果変化に定期 reconcile。quantity は `resource.ParseQuantity` で正値/上限検証、CPU/memory の整合。render で失敗し得る条件はすべて PushConfig の validation フェーズで検証。
- テスト案: 新規ワークロード reconcile の適用順（Secret/PVC/NP が Deployment より先）、wildcard egress が validation で拒否されること、負の resource が 400、PVC 拡張の適用、deploymentMatches のフィールド差分テスト（PodSpec の全関連フィールド変更で Update が走る）。

### C-27 [Medium] KVS/リースの再起動消失と fencing token リセット

- 分類: 永続性・並行性
- 該当箇所: `internal/data/kv/kv.go:19-21,72,103-128,138-159,236-311`、`internal/control/control.go:380-393`
- 証拠: KVS/リースはプロセス内メモリのみ。control 再起動で全 item/lease が消え、`fences` map も空になるため同じ lease 名の fencing token が 1 から再発行される。再起動前に fencing token N を保持していた古い holder と、再起動後に token 1 で取得した新 holder が同時に有効になり得る（分散ロック/冪等性の前提が崩れる）。Janitor 無効（C-14）で期限切れ item/lease は触られるまで残存。lease TTL 上限なし（最大約 292 年）。無期限 TTL の item は意図通りだが件数/サイズ上限なし。
- 修正案: fencing token を永続化（SQLite カウンタ）または再起動で epoch/generation を更新し token を単調増加（例: `epoch<<32 | seq`）にする。起動時に janitor を有効化し、TTL 上限（例 24h）と item 数/サイズ上限、無期限 item 上限を設定。または仕様として揮発性を明記し、fencing を使う用途を M2 永続 CRDT/ロックへ誘導する。
- テスト案: control 再起動を模擬して lease 再取得の fencing token が旧 token より必ず大きいこと、janitor で期限切れが消えること、TTL 上限検証。

### C-28 [Medium] S3 metadata/object と Secret ファイル等のクラッシュ整合・削除競合、API エラー診断性

- 分類: 障害回復・診断性
- 該当箇所: `internal/data/s3/storage.go:75-99`（object と meta を別 atomic write、途中クラッシュで新 object+旧 meta または孤立 object/.tmp-* 残存、整合チェック/修復なし）、`internal/data/s3/storage.go:101-123`（meta と object の存在のみ、サイズ/ETag 検証なし）、`internal/data/sqlitedb/sqlitedb.go:493-534`（DeleteDatabase と in-flight クエリの Close/削除競合）、`internal/control/services.go:58-66,80-90`（SetSecret/DeleteSecret の Internal エラーを generic message に畳み、原因がログにも残らないケース）、`internal/control/workload_service.go:71-77`（upload エラーは `%w` で内部パス露出）、`internal/control/http.go:136-146`（readyz/healthz が JSON error detail なし）
- 証拠: S3 の上書き PUT 中にクラッシュすると、`meta.json` は旧 ETag/サイズ、`objects/<hash>` は新内容のまま GET され、Content-Length/ETag が実体と不一致。`.tmp-*` は成功 rename 以外でプロセス kill されると残留（defer はエラーreturn時のみ削除、SIGKILL では走らない）。`storeGet` は meta.Size/ETag を実体と照合しない。Secret の Set 失敗は内部ログにも残らず（`s.logger` 未使用）、運用者が原因を追えない一方、artifact upload エラーは filesystem path を含む詳細を返す。エラー方針が統一されていない。
- 修正案: S3 も object/meta を単一メタデータ DB（or 同一 TX 相当のジャーナル）にし、起動時/取得時にサイズ/ETag を検証して不整合を検出・修復（または 500 で明示）。一時ファイルは起動時 GC（`.tmp-*` 走査）。DeleteDatabase は参照カウント/quiesce または削除後 pool の再作成禁止、in-flight の ctx cancel を待つ。エラーは「利用者向けコード＋内部詳細は構造化ログに request_id 付きで」の方針に統一（秘密/パス露出は避ける）。
- テスト案: S3 上書き途中で meta 書込みを失敗させ GET の整合検証、起動時 tmp 掃除、DeleteDatabase と同時 Query のレース検出（`-race`）、エラー応答/ログの突合テスト。

### C-29 [Medium] 設定変更・データ削除の反映漏れ（削除不能データ、スキーマ移行・SQLite 破損からの起動不能）

- 分類: 障害回復・運用
- 該当箇所: `internal/store/store.go:43-63,113-201`（起動時 `migrate(context.Background())`、`quick_check`/バックアップなし、ALTER 相当のバージョン管理なし）、`internal/control/control.go:277-310,479-557`（`loadInitialState`/`hydrateActive` も ctx.Background、ctx cancel なし）、`internal/control/control.go:613-646`（`Close` が ctx を無視）、`internal/data/sqlitedb/sqlitedb.go`（spec 外 DB の削除不能）、`internal/data/s3/s3.go`（bucket 削除 API なし）
- 証拠: control SQLite が破損/ディスク満杯/ロック競合で migrate に失敗すると control は起動しない（バックアップ/復旧導線なし、M2 計画のバックアップ未実装）。migrate は `CREATE TABLE IF NOT EXISTS` の列挙のみでスキーマバージョン/移行履歴がなく、将来の列追加で既存 DB が起動できなくなるリスク。`/readyz` の Ping は読取可能なら成功するため、書込み不能な状態を検知できない（C-11）。設定から外した DB/S3 bucket は管理 API から到達不能になりデータが孤児化（C-14）。
- 修正案: 起動時マイグレーションに timeout とスキーマ版番号管理、`PRAGMA quick_check`、破損時の退避/復元手順/バックアップ（M2 でも最低限の手動バックアップ導線と起動手順ドキュメント）。読み取り専用モードまたは degraded 起動を検討。管理 API で宣言外データの一覧/削除を管理者に許可（明示 force）。書込み probe を readyz に追加。
- テスト案: 破損 SQLite ファイルで起動失敗が明確・復旧手順がテストされていること、ディスク満杯で readyz 503、宣言外 DB の削除/エクスポート。

### C-30 [Medium] Dockerfile/デプロイの運用基本（resources/healthcheck/scan）と設定同期の競合

- 分類: 運用・デプロイ
- 該当箇所: `Dockerfile:34-44`（PID1=motherbase、tini なし、HEALTHCHECK なし、node:24-bookworm-slim + workerd バイナリのみ同梱、イメージサイズ/脆弱性スキャンなし）、`deploy/k8s/base.yaml:149-223,267-332`（control/isolate-runner resources なし、securityContext は non-root/caps drop のみ）、`internal/cli/cli.go:68,444-450`・`internal/control/config_server.go:360-362`・`apps/web/src/screens/config-page.tsx:160-171`（CLI の base_revision 既定 0 は競合検出を素通り、Web は loaded revision を送る）
- 証拠: `PushConfig` の楽観的並行性チェックは `msg.BaseRevision > 0` のときだけ。CLI の既定値 0 のため、明示指定しない通常の `mb push` は Web UI の並行編集を検出せず上書きする（README の「衝突なく共存」と乖離）。`mb init --dry-run` は資格情報を生成するが破棄する（出力マニフェストには REPLACE_ME ではなく生成値が埋まる点は意図通りだが、token は表示されない）。Dockerfile に `--init`/`tini`、ヘルスチェック、image ラベル/バージョン、依存スキャン方針がない（供給網監査は別レポート）。
- 修正案: CLI push は既定でサーバーから current revision を取得して base_revision を設定（または `--base-revision` 必須に近い挙動）、差分競合時は diff 提示。Deployment に resources/requests/limits、必要なら PDB/startupProbe を追加。Dockerfile に tini か `--init`、HEALTHCHECK（readiness 相当）、非 root 実行の維持、image スキャン/署名手順。
- テスト案: Web で rev 更新後に CLI が base 未指定で push すると Aborted になること（新仕様）、manifest に resources/probe があること。

### C-31 [Medium] 内部・外部の可用性依存とタイムアウト不足（proxy/binding/OIDC/S3/ACME）

- 分類: 可用性・障害波及
- 該当箇所: `internal/gateway/proxy.go:35-71`（`Route.Timeout` は全経路で 0、ReverseProxy にタイムアウトなし、每個生成）、`internal/gateway/tls.go:102-107`（ReadHeaderTimeout 10s/Idle 120s のみ、Read/Write timeout なし、MaxHeaderBytes 既定）、`internal/runtime/isolate/proxy.go:161`・`internal/runtime/pod/proxy.go:176`（`forwardClient.Timeout=0`、r.Context 依存）、`internal/runtime/isolate/proxy.go:60-78`・`pod/proxy.go:58-79`（token 更新 mutex を HTTP 呼び出し中保持し全 binding 呼び出しをブロック、更新失敗時は旧 token 継続→期限切れで 401 固定）、`internal/auth/oidc.go`/`perimeter.go`（外部 IdP 依赖、每回 discovery/JWKS）、`internal/gateway/tls.go:83-89`（ACME ManageSync 起動ブロック）
- 証拠: 外部ルート/内部 invoke の ReverseProxy はレスポンスヘッダ待ちタイムアウトもなく、バックエンドがハングすると goroutine/接続を無期限保持（クライアント切断まで）。isolate/pod の binding proxy も同様で、control が落ちると token 更新がタイムアウトまでブロックされ、全 binding 呼び出しが直列待ち。isolate workerd forward は reqCtx 30s があるが、binding proxy と外部 proxy は無期限。control/isolate の HTTP サーバはリクエストボディの ReadTimeout がなく slowloris で接続を保持可能。S3 presign/署名検証は 15 分の時計ずれで拒否（C-32）、認証は IdP 依存。
- 修正案: 経路別の妥当なデフォルトタイムアウト（外部 proxy 例 30–60s、binding/INTERNAL は短め、response header timeout 設定）とストリーミング/SSE 用の明示的例外、HTTP サーバの ReadTimeout/WriteTimeout（ストリームは Idle とレスポンスコントローラで延長）/MaxHeaderBytes 設定、接続数上限。token 更新は singleflight＋既存 token が有効な間は非同期更新、失敗時は backoff＋キャッシュ、mutex をネットワーク呼び出し中に保持しない。IdP キャッシュ/timeout、ACME は background 化。
- テスト案: 遅延バックエンド（10s+）に対する gateway/binding のタイムアウト応答と goroutine 回収、token 更新中の他 binding 呼び出しがブロックしないこと、slowloris 接続のサーバ timeout、IdP 停止時の認証失敗時間上限。

### C-32 [Low–Medium] 時計変更・レート制限の前提・設定/運用の細部

- 分類: 時刻依存・運用
- 該当箇所: `internal/mesh/capability.go:155-176`（iat が now+5s より未来なら拒否）、`internal/runtime/pod/proxy.go:58-79`（更新判定 `time.Until` が壁時計で、iat 未来トークンを再取得しない）、`internal/gateway/security.go:318-327`（負差分は補充なし）、`internal/gateway/security.go:250-264`（リバースプロキシ背後で全ブラウザが同一 IP バケット、X-Forwarded-For 不使用）、`internal/data/s3/sigv4.go:374-381`（15 分 skew）、`internal/auth/oidc.go:238`（Now 注入）、`internal/store/sessions.go`（expiry ナノ秒壁時計）、`internal/hostmonitor` uptime は /proc/uptime
- 証拠: NTP で時刻を戻した場合、pod wrapper が保持する capability token は iat が現在より未来になり最大 15 分（または修正まで）gateway が拒否し、更新判定は期限までまだ余裕と判断するため更新されない。時計を進めた場合はトークン早期失効・セッション早期失効。レート制限は Authorization Bearer 以外（ブラウザ Cookie）を IP キーにするため、Cloudflare/Tailscale・外部リバースプロキシ配下では全ユーザーが 1 バケット（20rps）を共有し、攻撃/多数タブで全員 429。capability token は呼び出し元セッション/リクエストごとに変わるため、トークンキーも安定しない。
- 修正案: capability 検証で iat 未来の許容幅を時計戻りに合わせて再検討するか、runner 側で時刻ずれ検知時に強制更新。セッション/トークンの有効期限は単調時計との併用または許容幅を明確化。レート制限キーは認証済み主体（user/session/token/workload）を優先し、信頼できるプロキシの X-Forwarded-For を設定で解釈、あるいは per-principal と IP の二段。S3 skew 運用を文書化。
- テスト案: 時刻を戻した際の capability 再発行/拒否のシナリオテスト、プロキシ配下レート制限のキー単体テスト、XFF 設定。

---

## 2. リスク・要検証事項（設計上・環境依存・未確認）

- R-01 [High] K8s API が遅い/一時障害の間、`ListWorkloads`/`GetWorkload` 每回の Observe（workload 数分の GET）が UI ポーリングと競合し、クライアントのリクエスト ctx がサーバー側でキャンセルされるまで goroutine を保持する。`refreshObservedWorkloads` はエラーを Warn にして古い状態を返す（`internal/control/config_server.go:690-739,781-815`）。K8s が遅い場合の UI タイムアウト/キュー蓄積は実測が必要。→ informer/watch キャッシュ＋単一 refresher＋タイムアウトに。
- R-02 [High] `reconcile` は逐次 apply でクライアント切断 ctx に依存しているが、K8s 側の部分適用（例: Deployment 更新成功・Service 更新失敗）で旧新混在の瞬間が生じる。Deployment rolling update の Pod が新 artifact を読むためには PVC 共有が必要だが、C-01 の分離と整合する artifact 配信ボリューム設計が必要。要設計。
- R-03 [High] workerd `buildWorkerdConfig` はシークレットを `config.capnp`（0600, runtimeDir）に展開し、isolate-runner の同一 UID 1000 で全 workerd プロセスが動作する。プロセスの compromise や co-tenant の runtimeDir 読取（ファイルシステム権限はオーナーのみだが同一 UID なので所有者一致）で他ワークロードのシークレットに到達し得る。runtimeDir の per-process 権限分離（別 UID/user namespace）とシークレットの fd/環境渡しを検討。`internal/runtime/isolate/workerd.go:146-168,448-500`。
- R-04 [Medium] `reconcile` の Deployment/PVC 状態: 既存 PVC の容量拡大未適用（C-26）と deletion protection annotation の扱い。`Observe` は Deployment のみで Service/NetworkPolicy/Secret/Pod イベントを見ないため、CrashLoopBackOff の原因（ImagePullBackOff/secret 不在/OOM）が status に出ない（`k8s/reconcile.go:117-153,245-264`）。K8s Event 収集と pod status 反映を検討。
- R-05 [Medium] `mb init --dry-run` は `RenderManifests` が生成した資格情報を出力せず破棄する（`internal/install/install.go:138-147`）。生成マニフェスト内の Secret はランダム値で埋まるが、利用者が token を知る手段がない。dry-run の仕様確認。`RenderManifests` を直接使う呼び出しは creds を返す。
- R-06 [Medium] `RunControl` の初期化で `ensurePrivateDataDir` は書込み probe するが、`newKubeClient` が service account token 不在時に nil を返し reconciler を静かに noop にする（ログ Info のみ）。K8s 環境でトークンが一時的に読めない場合、恒久的に pending のまま。`internal/app/control.go:278-283`、`internal/control/control.go:217-219,427-429`。
- R-07 [Medium] `logging.Handler` は slog の `record.Time` をそのまま保存する。`slog` 既定時間は wall clock で、複数ソース（pod wrapper 時刻、control 時刻、workload 時刻）の混在と時計ずれでログの時系列/保持が歪む。`store/logs.go` は timestamp を文字列で保存し ORDER BY id のみ。クライアント供給 timestamp の範囲/形式検証なし（`control/http.go:392-418`）。
- R-08 [Medium] `WatchLogs` は特定フィルタ（query）を受けない（proto 依存）ため、UI の検索中 live も client 側フィルタ。履歴検索（`LIKE`）と live 検索（client、attrs 含む）の挙動差は UX/運用の誤解を生む。また `ListLogs` は `workload` と `level` の複合インデックスを利用できるが `message LIKE '%..%'` は全走査（C-14/C-17）。
- R-09 [Medium] `store.Open` の `_txlock=immediate` + WAL + busy_timeout 10s は、複数 control プロセス（誤って同一 dataDir を二重起動した場合）や `sqlitedb` の別プロセス書込みとは独立。`database/sql` の単一接続待ちには busy_timeout が効かず、ctx 期限なしで待ち続ける（C-16/C-18）。`sqlitedb` の RO pool 4 接続は WAL 読取の並行性を活かすが、RW は 1 接続。ベンチで読取並行性の不足を定量化要。
- R-10 [Medium] バックアップ/PITR/VACUUM/GC/異常通知/メンテナンスモード/監査ログはロードマップ M2 に明記されており M1 未実装は計画通り。ただし M1 の README 機能一覧・アーキテクチャ図は監査ログ・トレース・自動ハウスキーピング・バックアップを現在形で記載しており、実装状況とのギャップが運用期待を誤らせる（docs/architecture.md:45-46, docs/features.md 6 章）。
- R-11 [Low–Medium] `logSender` の `emitLogLine` は child stdout/stderr を wrapper 自身の stdout/stderr にもそのまま書く（`internal/runtime/pod/run.go:374-381`）。K8s 側の container log と control SQLite の二重保存になり、クラスタ log が無制限に node disk を消費し得る（log rotation は kubelet 依存）。isolate runner は stderr のみで rotation なし。
- R-12 [Low] `s3.Page`/UI の一覧は全件返却のため、オブジェクト多数環境で UI と control のメモリ・レンダリングが悪化（C-15/C-24）。UI の S3 signed URL は `CreateSignedURL` を都度発行し、PUT には使わない（アップロードは protobuf 全量）。ブラウザの `arrayBuffer` 上限/メモリは実測要。
- R-13 [Low] `hostmonitor` は procfs ファイルを `os.ReadFile` で毎回全読みし、Sample は mutex で直列化（`collector.go:82-138`）。複数クライアントの 3 秒ポーリングで問題になるほどではないが、サーバー側 sampler 化を推奨。`readCPUStat` はフィールド上限 9 で guest 時間等を切り捨てる（Linux `/proc/stat` の列数は 10 以上）ため CPU% の算出に軽微な系統誤差（`collector.go:191-209`）。
- R-14 [Low] `cli secret set --stdin` は改行を含む全 stdin を secret 値にする（末尾改行含む）。意図しない値混入の可能性。`runSecretSet` の値サイズ上限なし（C-02 の RPC 上限で一部緩和されるが、メモリ・render config への展開コスト）。`docs`/テストで仕様確認。
- R-15 [Low] Docker イメージは `node:24-bookworm-slim` ベースに workerd バイナリを追加し、`js-pod` 用 node と `workerd` を同梱する。イメージサイズ（node base + workerd + Go バイナリ）は未計測。`Dockerfile` のビルド段は `COPY . .` を2回行い、`.dockerignore` は `dist`/`internal/webui/dist`/`node_modules` を除外しているが、ビルドコンテキスト/レイヤキャッシュ・イメージサイズのベンチマークがない。CI で `docker image ls` と起動時間を記録すべき。

---

## 3. 横断評価

### 3.1 障害モード別サマリ

| 障害 | 現状の挙動 | 深刻度 / 根拠 |
| --- | --- | --- |
| control プロセスが push 途中でクラッシュ | config_revisions と workload_states active が別 TX。再起動で不一致のまま復元、reconcile 未実行/部分適用。 | Critical C-09 |
| artifact アップロード途中でクラッシュ/電源断 | fsync なし、既存 digest 経路は Stat のみで破損を再書込みしない。0 バイト成果物が恒久化。 | Critical C-13 |
| secret rotation 途中でクラッシュ | `RotateKey` は DB 全置換後に in-memory ring 更新、新鍵永続化 API なし。旧 master.key と新暗号文で全復号不能。 | High C-13（未公開 API） |
| SQLite 破損/ディスク満杯/read-only | migrate 失敗で起動不能。ディスク満杯は書込み失敗だが `/readyz` は Ping 成功し Ready のまま。復旧/バックアップ導線なし。 | Critical C-14, High C-29 |
| SQLite ロック/多接続 | `MaxOpenConns(1)` で直列化、busy_timeout 10s。接続待ちは無期限。KV/SQLite の別プールは独立ロック。 | Critical C-16/C-18 |
| K8s API 起動時停止/遅延 | initial reconcile が timeout なし Background で listen 前ブロック→CrashLoop。即エラーなら起動するが再試行なし。 | Critical C-10 |
| K8s API push 時停止/遅延 | configMu 保持中に同期 reconcile で全 push/rollback ブロック、失敗は成功応答＋非再試行。 | Critical C-09 |
| K8s observe/status 時停止 | ListWorkloads/GetWorkload 每回 GET、遅延で UI/CLI 遅延、エラーは古い状態を返す。 | High R-01 |
| rollback | artifactStore が DB active を更新後に snapshot 更新、メタのみでファイル存在/digest 検証なし。config revision は増えない。reconcile は configMu 下で同期。 | High C-09/C-13 |
| OOM/SIGTERM（control） | gateway Serve 10s shutdown + control Close（ctx 無視で即時 DB close）。goroutine 自体は概ね回収。bootstrap token は stderr に平文。 | High C-20 |
| SIGTERM/SIGKILL（isolate-runner） | HTTP shutdown 15s + Close 15s 直列 = grace 30s 境界。Close は期限後も drain 待ち。workerd に Pdeathsig なし。 | High C-23 |
| SIGTERM/SIGKILL（pod-wrapper） | wrapper が child に SIGTERM→ShutdownTimeout→SIGKILL、logs flush。Pdeathsig なし、PID1 ゾンビ。 | High C-23 |
| workerd プロセス異常終了/クラッシュ | 次リクエストで `ensureWorkerd` が検知して再起動（最大 5s readiness）。クライアント切断でも kill される（過剰）。 | Critical C-08 |
| リスナーエラー | gateway Serve はエラー返却、isolate runner は serveErr を返し close。起動時の ACME ManageSync は無期限ブロックし得る。 | Medium C-31 |
| 時計変更 | capability iat 未来拒否で pod binding が 15 分拒否、セッション/レート/S3 skew に影響。 | Low–Medium C-32 |

### 3.2 容量/DoS 一覧（無制限・上限なしのもの）

| 対象 | 上限/回収 | 参照 |
| --- | --- | --- |
| API リクエストボディ（gateway/Connect） | なし（Artifact 256MiB 全量のみ） | C-02 |
| Argon2 同時実行 | なし（64MiB/回、rate 20rps/burst40） | C-03 |
| workerd プロセス/スロット/semaphore/temp ディレクトリ | なし（旧世代永久残留） | C-06 |
| Wasm pinned module / コンパイルキャッシュ | なし | C-07 |
| ログテーブル | 件数/期間上限なし、retention なし | C-14/C-17 |
| Broadcaster 購読者/バッファ | 購読数上限なし、buffer 256、drop 不可視 | C-17 |
| WatchLogs リプレイ | 件数/時間上限なし | C-17 |
| KV item/lease/fences | janitor 無効、件数/サイズ/TTL 上限なし | C-14/C-27 |
| KVS/lease | メモリのみ、再起動消失 | C-27 |
| 成果物世代/ファイル | GC/件数/容量上限なし、孤立データ削除不能 | C-14/C-13 |
| S3 オブジェクト/meta | quota なし、List 全件、PUT 512MiB 全量×最大2回 | C-14/C-15 |
| Shared SQLite DB | quota なし、Query/Exec 時間・結果サイズ上限なし | C-14/C-16 |
| passkey/OIDC 状態 map | TTL のみ（5/10 分）、件数上限なし、O(N) purge | C-21 |
| API token/session rows | 期限切れ session の定期削除なし（token 行は永続） | C-18 |
| リクエスト/接続 | HTTP 接続数/サーバー ReadTimeout なし、プロキシ timeout なし | C-31 |
| ワークロード CPU/Memory | 既定なし、wrapper 固定 256MiB、cgroup 不使用 | C-22 |
| Pod プロセス/ゾンビ | Pdeathsig なし、PID1 reap なし | C-23 |
| ノードディスク（root/emptyDir/tmp/container log） | hostmonitor 対象外、上限なし | C-25/R-11 |

### 3.3 性能/スケーラビリティ（単一ノード）

- control SQLite 単一接続 + 每リクエスト認証 SELECT/UPDATE + 全 INFO 同期ログ INSERT + runtime log 1 件 1 commit: スループットの律速。`MaxOpenConns(1)` で WAL の読取並行性を使えていない。→ C-18。
- `ListWorkloads`/`GetWorkload` 每リクエストで K8s Observe（O(workloads) GET、client-go 既定 QPS 5/burst10）。UI Overview が呼べば 3s ポーリングではないが手動更新每に全 GET。→ C-10/R-01。
- `MatchRoute` は每リクエスト全ワークロード×全トリガーの線形走査＋名前 sort アロケーション（`internal/control/routing.go:147-183`）。100 workload/数百 trigger で有意。→ trie/prefix index＋snapshot 事前構築。
- task route lookup は外部リクエスト每回 `sortedWorkloadNames` を sort。control `authorize` は Casbin Enforce をキャッシュなしで呼ぶ（`mesh/authorizer.go:97-134`）；認可ポリシー数が増えると線形。ベンチ要。
- S3 全量 read/write/list と `s.mu` グローバルロック。→ C-15。
- `logging.Handler` の `attrValue` は Any を JSON marshal→unmarshal で正規化し、每ログで map 構築＋JSON marshal（`handler.go:84-106,213-248`）。高頻度ログで CPU/GC。→ 構造化の軽量化/非同期化。
- isolate: 每リクエスト config HTTP/秘密復号/HMAC/JSON、workerd slot 起動・5s readiness、wasm 每リクエスト Runtime/Compile、binding proxy の token mutex。→ C-05/C-06/C-07/C-31。
- プロセス監視: `/proc` 全 PID 走査を 100ms 每（`proc_linux.go`）— ホスト実行時 O(PIDs)×監視対象数×10/s。→ cgroup 読み取り＋自 pgrp 限定。
- UI: 初期バンドル 293K JS+33K CSS（`internal/webui/dist/assets/index-*.js`）、code-editor 343K lazy、埋め込み asset 每回 WalkDir、ハッシュ付き asset の Cache-Control なし、ログ 1 件每 merge、履歴 200 固定。→ C-24/R-12。
- startup: `control.New` で SQLite migrate/初期状態/K8s reconcile を直列、`secrets.LoadOrCreateMasterKey`、artifacts/S3/sqlite dirs。K8s reconcile と ACME が最も遅い。startup/イメージサイズの計測なし。
- ベンチマーク: リポジトリに Go/TS の `Benchmark*` が存在しない（`grep` 0 件）。負荷試験（同時 API/KV/S3/SQLite、isolate スループット、大成果物、ログバースト、UI 初回ロード）と回帰予算が未整備。→ 5 章。

### 3.4 観測性/運用（ギャップ一覧）

| 項目 | 現状 | 期待/修正 |
| --- | --- | --- |
| アクセスログ | なし（panic のみ Error） | request ID 付き structured access log、5xx Error |
| リクエスト ID/相関 | なし | `X-Request-Id` 生成・全コンポーネント伝播 |
| トレース | なし（M3 予定） | OpenTelemetry 等の計装、M1 は少なくとも request ID |
| エラーログレベル | proxy/auth 失敗が Debug、本番 Info で不可視 | 4xx Warn/5xx Error、timeout Error |
| シークレット redaction | なし、bootstrap token 平文出力 | 属性 redaction 層、token 非ログ |
| runner/isolate ログ | stderr のみ、SQLite/UI に出ない | control ログ集約、source=runner/workload |
| JS isolate console ログ | workerd stdout が Debug で実質破棄 | workerd console を INFO で収集 |
| ログ配送の信頼性 | queue drop/413 全損/1 件 1 commit/Broadcaster drop 不可視 | バッチ TX、drop 計測/通知、ギャップ再取得、retention |
| 監査ログ | なし | 認証/トークン/秘密/設定/成果物/rollback の監査テーブル |
| メトリクス | なし（HostMetrics 点のみ、Dropped 非公開） | `/metrics`（内部限定）＋主要カウンタ/ゲージ |
| ヘルス/readiness | `/healthz` 固定、`/readyz` 浅い、probes 未使用 | readiness 実チェック、workload probes |
| ワークロード状態 | Deployment Status のみ、isolate は deployed 固定、イベント未収集 | Pod/Event/runner heartbeat 反映、原因表示 |
| ホスト監視 | 点のみ、初回 CPU 0、Bfree、PVC のみ、履歴 UI のみ | サーバー series、cgroup+node fs、Bavail、warning |
| アラート/通知 | なし（M2 予定） | 閾値通知、監査/異常検知、M2 で実装 |
| エラー診断性 | generic 折り畳みと内部詳細露出が混在 | code＋request_id＋構造化ログの統一 |

---

## 4. M1 ロードマップ・ドキュメントとの差分

- M1 記載（`docs/roadmap.md:7-15`）:
  - **導入・ホスト監視**: `mb init` はあるが再実行の資格情報破壊バグ（C-12）、監視は点/限定的（C-25）、control/runner resources なし（C-22/C-30）。
  - **Gateway/セキュリティ**: ACME/TLS/CORS/rate limit はあるが、レート制限が内部エンドポイントを巻き込み（C-04）、reverseproxy 背後で全員同一バケット（C-32）、OIDC 同定欠陥（C-21）、body 上限なし（C-02）。
  - **ワークロード実行**: workerd/wazero/Go/JS/OCI/GPU は実装済みだが、暴走防止ガードは固定 256MiB RSS ポーリングで CPU/cgroup なし（C-22）、Graceful shutdown は Pdeathsig/ゾンビ/timeout 境界に穴（C-23）、isolate プロセス蓄積（C-06）、Wasm 再コンパイル（C-07）。
  - **データ基盤**: Shared SQLite/KV/S3 はあるが、クエリ制限・容量制限・janitor・GC・fencing 永続化・S3 streaming が不足（C-14/C-15/C-16/C-27）。
  - **Zero-Trust メッシュ**: NetworkPolicy と capability はあるが、全ワークロードへの PVC 全量マウント（C-01）がデータ認可を根本から迂回させる。K8s 適用順（C-26）。
  - **設定・運用**: push/pull/diff/schema、シークレット 2 世代、artifact 世代/rollback、ログはあるが、reconcile 失敗回復（C-09/C-10）、rollback の整合性（C-13）、ログ信頼性（C-17）、観測性基礎（C-19/C-20）が M1 の「運用可能」水準に達していない。
- M2 予定項目（`docs/roadmap.md:19-24`）との関係: バックアップ、PITR、自動ハウスキーピング（VACUUM/GC）、異常通知、監査ログ、一時停止は未実装で計画通りだが、**これらが無い前提で M1 のデータ無制限成長・監視・監査・破損復旧を「動く最小基地」として許容するなら、少なくとも明示的な上限（ログ/KV/成果物/タイムアウト）と起動手順/注意書きが必要**。アーキテクチャ図（`docs/architecture.md:45-46`）や機能一覧（`docs/features.md`）は監査ログ・トレース・バックアップ等を現在形で列挙しており、実装とのギャップを明記すべき。
- スコープ外（マルチノード/PostgreSQL等）は妥当。単一ノード前提でも、単一 PVC 障害ドメインと control/isolate の resource limits は M1 で対処可能。

---

## 5. 優先修正ロードマップとテスト/ベンチマーク計画

### 優先度 P0（最初に修正。データ損失・全体停止・認証乗っ取り直結）

1. C-01 PVC マウント分離（全ワークロードから control DB/data を不可視化）。
2. C-02 全経路の body 上限＋認証前拒否＋Artifact ストリーミング/並列制限。
3. C-03 Argon2 同時実行セマフォ＋ログイン専用 rate limit＋control/runner resources。
4. C-04/C-05 内部 rate limit 除外と isolate 設定キャッシュ（secret 復号/capability 発行を毎リクエストから分離）。
5. C-06/C-07/C-08 workerd/wasm のリソース回収・再コンパイル廃止・クライアント切断でのプロセス kill 廃止。
6. C-09/C-10 reconcile の非同期化・永続再試行・トランザクション・起動 timeout・client-go timeout/QPS。
7. C-11 readiness 実装と probe 切替。
8. C-12 init 資格情報保護、C-13 ファイル fsync/検証/原子性。
9. C-21 OIDC 同定（subject 保存、既存空 email 一致禁止）＋状態 map 上限/掃除/IdP キャッシュ。
10. C-20 bootstrap token ログ除去＋redaction。

### 優先度 P1（負荷・データ保全・復旧）

11. C-14 容量 quota/retention/GC/janitor/孤立データ管理、PVC 分離。
12. C-15 S3 streaming/HEAD/pagination/per-bucket lock/fsync 整合。
13. C-16 SQLite query timeout/progress/response 上限/PRAGMA allowlist/pool 改善。
14. C-17 ログ pipeline のバッチ TX・上限整合・drop 可視化・gap 再取得・購読上限。
15. C-18 SQLite read/write 分離、last_used バッチ、ログ非同期化、セッション cleanup。
16. C-22 resources 既定/wrapper 上限連動/cgroup 監視。C-23 Pdeathsig/tini/停止期限/artifact staging。
17. C-19/C-25 アクセスログ/request ID/runner ログ集約/metr ics/監査/hostmonitor サーバー化。
18. C-26/C-28 K8s 適用順・検証統一・S3/DB クラッシュ整合・エラー方針。

### 優先度 P2（性能・UX・運用細部）

19. C-24/C-30 CLI ストリーミング/digest スキップ、UI ログ性能/ページング/S3 UI/presign、asset cache、base_revision 既定、manifest resources。
20. C-27 KV fencing 永続化/上限、C-29 スキーマ版/破損復旧、C-31 タイムアウト/IdP/ACME、C-32 時計/レートキー。

### テスト計画（追加すべきテスト）

- **障害注入**: fake K8s reactor（遅延/エラー/ハング）、SQLite 破損/read-only/ディスク満杯/ロック、ファイル書込み途中 kill（fsync/rename 前後）、Secret/artifact 再アップロード修復、Push 途中 kill→再起動整合、S3 meta/object 部分書込み。
- **再起動/冪等性**: control/isolate/pod 再起動、`mb init` 再実行（一時 kubectl エラー/NotFound/部分 Secret）、workerd 再起動、reconcile 再適用、lease fencing token の再起動単調性。
- **容量/DoS**: body 上限（未認証含む）、Argon2 並列上限、KV/S3/SQLite/ログ/quota 上限、Broadcaster overflow/drop/gap、WatchLogs 大量リプレイ/購読数上限、workerd/wasm 複数デプロイ後のプロセス/メモリ/ディスク、`/proc` 走査負荷。
- **並行性**: `go test -race` で Push/ListWorkloads/Observe/KV/S3/SQLite/DeleteDatabase/logs の競合、1 クライアントキャンセル時の workerd 巻き添えなし、binding token refresh と並列呼び出し。
- **可用性**: K8s/control/IdP 停止時のタイムアウトと回復、readiness 実状態、slowloris/proxy タイムアウト、graceful shutdown 期限（20s 以内に exit）。
- **観測性**: request ID 相関、5xx/timeout の log level、redaction、isolate/workload console ログ取得、`/metrics` 値、監査ログ記録、hostmonitor 精度（Bavail/cgroup/初回差分）。
- **ベンチマーク（新規）**:
  - control: 認証/設定/ListWorkloads の p50/p95/p99、1 接続 SQLite  vs 分離後、ログ 1000 行バッチ、K8s observe 負荷、bf. `go test -bench=BenchmarkControl -benchmem` と k6/vegeta シナリオ。
  - data: KV set/get/lease 並列、S3 1MiB/100MiB PUT/GET/HEAD/List、SQLite 1000 行 Query/大 BLOB/timeout、Wasm 再コンパイル前後のレイテンシ/メモリ。
  - runtime: workerd 起動時間/常駐 RSS/デプロイ N 回のプロセス数、wasm レイテンシ、isolate 20/100/500 rps の 429/502 率。
  - UI: 初期バンドルサイズ/ロード時間（Lighthouse）、ログ 1000 件/秒のフレーム時間、S3 100MiB アップロード。
  - 起動時間/イメージサイズ: `time` で control/isolate-runner 起動、`docker image inspect` サイズを CI 記録。

---

## 6. 付録: 監査対象・未検証・メモ

- 主に精読したファイル: `internal/app/{app,control,isolate,pod}.go`, `internal/control/*.go`, `internal/gateway/*.go`, `internal/store/*.go`, `internal/secrets/secrets.go`, `internal/artifacts/artifacts.go`, `internal/logging/*.go`, `internal/hostmonitor/collector.go`, `internal/data/{kv,s3,sqlitedb}/*.go`, `internal/auth/*.go`, `internal/mesh/*.go`, `internal/principal/principal.go`, `internal/configspec/validate.go`, `internal/runtime/{k8s,isolate,pod,protocol}/*.go`, `internal/install/*.go`, `internal/cli/{cli,client,format}.go`, `internal/webui/webui.go`, `apps/web/src/screens/{overview,logs,workloads,sqlite,s3,config,secrets,shell}.tsx`, `_log-buffer.ts`, `cmd/*/main.go`, `deploy/k8s/base.yaml`, `Dockerfile`, `.dockerignore`, `docs/roadmap.md`, `docs/architecture.md`, `docs/features.md`。
- 未実行/未検証: テスト実行、負荷試験、k3d/e2e、実 SQLite/WAL 破損試験、/proc 実測、ブラウザ計測、コンテナ実行、wazero 内部キャッシュの厳密なメモリ計測。C-29 の SQLite 移行/破損、R-09 の WAL 挙動、R-15 のイメージサイズは追加実測が必要。
- 参考: Connect の `WithReadMaxBytes(0)` が無制限であることは `connectrpc.com/connect@v1.21.1/option.go:274-288` で確認。wazero の `NewCompilationCache` は in-memory engine を `Close` まで保持する実装（`wazero@v1.12.0/cache.go:40-52,88-108`）。
- 既存の他監査レポート（01–11, 15）とは独立に本観点で作成。観点外の重大事項（C-01/C-21）は影響が大きいため併記した。
