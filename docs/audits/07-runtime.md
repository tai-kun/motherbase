# 07 Runtime 監査レポート（workerd / wazero / pod-wrapper / protocol / k8s）

- 対象: `/home/taikun/Documents/GitHub/tai-kun/motherbase`（読み取り専用、リポジトリ変更なし）
- 観点: Workload Execution Runtime（workerd JS isolate、wazero WASI、pod-wrapper、runtime protocol、control の runtime HTTP endpoint、app のロール配線、Dockerfile、deploy manifests、k8s reconciler、実テスト）
- 実施: コード静的レビュー、`go.mod`/wazero キャッシュ実装確認、`/tmp/opencode/research-workerd/node_modules/@cloudflare/workerd-linux-64/bin/workerd` による最小設定の起動プローブ（`workerd.capnp` 埋め込み確認）。`k3d`/e2e/install/実テスト実行は行っていない。

## 重大度サマリ

| ID | 重大度 | 件名 |
|---|---|---|
| R-01 | Critical | Pod/OCI ワークロードが control の全データ PVC（control.db・全成果物・ログ）を read-only マウントで読める |
| R-02 | High | isolate-runner の invoke エンドポイントが無認証・NetworkPolicy なしでクラスタ内全 Pod から到達可能（visibility/auth バイパス） |
| R-03 | High | workerd プロセス・slot・semaphore の無期限リーク（secret/env/digest 変更で旧プロセスが残留、map も未削除） |
| R-04 | High | 単一リクエストの cancel/timeout/ oversized response が共有 workerd プロセスを kill し、同時実行中の全リクエストを巻き込む |
| R-05 | High | isolate 応答が全バッファリングで SSE/WebSocket/ストリーミング不可、リクエスト body 無制限、MaxResponseBytes 超過でプロセス kill |
| R-06 | High | wasm-isolate は WASI preview1 にソケットがなく Binding/egress が全く使えない（環境変数だけ注入する機能欠落） |
| R-07 | High | oci-pod に wrapper/secrets/capability/binding がなく docs の「同等適用」と乖離、未使用の長期 token を注入 |
| R-08 | High | Workload bootstrap token が internal secret 由来の静的長期 credential、平文 HTTP で secrets/capability を配布 |
| R-09 | High | pod-wrapper が PID 1 として孤児を reap せず、setsid 子プロセスで kill/メモリ監視を回避可能、pipe 継承で reaper が停止 |
| R-10 | Medium | ログ batch の 2MiB 上限不一致・非同期 drop・二重収集・stream/timestamp 未検証・64KiB 切り詰め |
| R-11 | Medium | workerd `freePort()` の TOCTOU と TCP 接続だけの readiness 偽陽性、loopback workerd ポートが無認証 |
| R-12 | Medium | メモリガードは `/proc` RSS ポーリングのみで setsid/共有ページ/cgroup/CPU 制限に不正確、pod 仕様の memory と未連携、非 Linux ビルド不可 |
| R-13 | Medium | wazero の CompiledModule 永久 pin＋共有キャッシュ未解放、毎リクエストの runtime 生成/再コンパイル/成果物再読込 |
| R-14 | Medium | `AllowEgress` が完全未使用、env/secret/binding 名の衝突、semaphore key が Timeout/MaxResponse/Memory/AllowEgress を無視 |
| R-15 | Medium | pod-wrapper の env 契約（秘密名衝突、PATH/HOME/TMPDIR 上書き、PORT 不在、Node module 解決不能）、staging の noexec/サイズ/クラッシュ残留 |
| R-16 | Medium | k8s の readiness/liveness が実態と不一致、workload に probe なし、resources requests なし、fsGroup/OCI securityContext 不備 |
| R-17 | Medium | isolate runner の Close が timeout 後も `<-drained` / `procWG.Wait()` で無期限待機、grace period 超過 |
| R-18 | Medium | control runtime endpoint の毎リクエスト秘密復号・capability 発行・semaphore 前の config fetch、logs endpoint の DoS/検証不足 |
| R-19 | Medium | binding proxy の無制限並列・タイムアウト/body/response 上限なし・tail 任意パス・isolate の期限切れ token 転送 |
| R-20 | Medium | Secret 更新が実行中 pod に反映されない（reconcile/configHash 非連動）、token Secret 変更も rollout 非トリガ |
| R-21 | Low | isolate の console/worker ログが control workload logs に入らず、stderr 由来の秘密が runner ログに出る可能性 |
| R-22 | Low | Dockerfile の workerd 取得工程が lockfile/ignore-scripts なし、healthcheck なし（ただし binary 単体で schema 解決は確認） |
| R-23 | Medium | テスト: `mise run test` では実 workerd テストが既定で skip、リーク/並列/ストリーミング/OCI/PVC 等の回帰テスト欠落 |

---

## 詳細

### R-01 [Critical] Pod/OCI ワークロードが control データ PVC 全体を読める

- 場所: `internal/runtime/k8s/render.go:469-483`（`motherbase-data` PVC を read-only で `/var/lib/motherbase` にマウント）、`deploy/k8s/base.yaml:113-126`, `internal/install/manifest.go:201-213`
- シナリオ: 任意の `go-pod` / `js-pod` / `oci-pod` コンテナは UID 1000（OCI はイメージ既定、root もあり得る）で起動し、control と同じ `motherbase-data` PVC を read-only マウントされる。この PVC には `<DataDir>/control.db`（ユーザー、password_hash、session/api token hash、config YAML、全 secret 暗号文、全ログ、全 workload 状態）、`artifacts/<全workload>/<digest>/<file>`、環境次第で `master.key`/`internal-secret`/`bootstrap-token` ファイルが含まれる。artifact 実行コードは任意コードなので、単に `/var/lib/motherbase/control.db` や他 workload の成果物・ログを読むだけで済む。
- 影響: クロステナントの成果物・ログ・設定・認証情報メタデータの漏洩。`MOTHERBASE_MASTER_KEY` を env で渡していない構成では `master.key` から secret が復号可能。password/token hash のオフライン攻撃材料にもなる。R-02 と組み合わせると深刻。
- 修正案: workload pod には control data PVC をマウントしない。親が自分の artifact だけを bootstrap API 経由で取得するか、workload 専用の subPath/専用 PVC/emptyDir に stage する。wrapper は control から署名付きまたは token 認証付きで artifact を取得し、secrets は既存の bootstrap/bootstrap wrapper 経由に限定する。OCI には data dir env を渡さない。
- テスト案: render テストで workload Deployment が `motherbase-data` PVC を持たないこと、E2E で workload コンテナから `control.db`/他 workload artifact にアクセスできないことを検証。

### R-02 [High] isolate-runner が無認証・NetworkPolicy なしでクラスタ内に公開

- 場所: `internal/runtime/isolate/server.go:290-374`（`handleInvoke` は `X-MotherBase-Workload` / `X-MotherBase-Artifact-Digest` の存在だけ確認）、`internal/control/routing.go:128-138`（gateway が同ヘッダを付与）、`deploy/k8s/base.yaml:335-353`、`internal/install/manifest.go:345-406`
- シナリオ: isolate-runner Service（ClusterIP `motherbase-isolate-runner:8082`）に Workload 用 NetworkPolicy がなく、control 以外の任意 Pod が直接アクセスできる。invoke ハンドラは caller 認証を行わず、渡された workload 名/digest で control の `/internal/runtime/isolate/{workload}` を内部 secret 付きで取得し、そのまま worker を実行する。visibility=`protected`/`internal` のゲートウェイ認証・ルーティングを完全に迂回できる。digest は active のみ control が許すため任意世代は無理だが、全 active isolate ワークロードを呼べる。
- 影響: 認可バイパス（internal ワークロードの機能実行、protected の人間認証回避）、および並列/メモリ消費による isolate-runner の DoS。control 側 gateway の rate limit も回避できる。worker が `/env` 等で secret を返す実装なら secret 漏洩にも直結。
- 修正案: isolate invocation を内部認証必須にする（gateway が専用の internal header/nonce を付与し、runner は constant-time で検証。あるいは mTLS）。isolate-runner を選択する NetworkPolicy で ingress を control Pod のポート 8082（必要なら control 側のみ）に限定。gateway 側で既存の client `X-MotherBase-*` を strip している点と整合させる。
- テスト案: 認証ヘッダなしの直接 invoke が 401、正しい内部ヘッダでは 200。render テストで isolate-runner 用 NetworkPolicy が生成されること。

### R-03 [High] workerd プロセス・slot・semaphore の無期限リーク

- 場所: `internal/runtime/isolate/workerd.go:73-82`（`slotFor`）、`84-110`（`discardWorkerd`/`killAllWorkerd`）、`112-130`（`ensureWorkerd`）、`internal/runtime/isolate/server.go:404-444`（`sems`/`semaphoreKey`）
- シナリオ: `semaphoreKey` は workload/digest/runtime/artifactRelPath/secrets/env/bindingNames/gatewayURL を含むため、secret ローテーション・環境変更・binding 追加・artifact 新世代でキーが変わる。新しいキー用に別 workerd プロセスを起動するが、旧キーの `workerdSlot` は `slots` map に残り、旧プロセスは kill/evict されず稼働し続ける。`sems` map の旧キーも削除されない。workerd は `MemoryLimitBytes`（既定 256MiB）まで使用可能で、isolate-runner には resources limit もない。Server.Close まで蓄積する。
- 影響: deploy/secret 更新のたびにプロセス・port・temp dir・メモリがリーク。長時間運用で isolate-runner が OOM/port/資源枯渇し、全 isolate が停止。旧 secret/env を保持した旧プロセスが残ることは運用上の混乱にもなる。semaphore 古キーで無制限に並列化される（キーごとに MaxConcurrent 16）。
- 修正案: slot に lastUsed/refcount を持たせ、新キー作成時に旧キーを drain 後に kill、または idle TTL で evict。同時に起動できる workerd 総数/メモリ総量の上限を設け、sems map も参照ゼロで削除。`Close` と同様に旧セッションも unregister。
- テスト案: secret/env 変更または artifact push 後に旧 PID が死亡し runtime dir が削除されること、キーを多数作ってもプロセス数が上限内であること、`sems` が GC されること。

### R-04 [High] 単一リクエストの cancel/timeout/oversize が共有 workerd を kill

- 場所: `internal/runtime/isolate/workerd.go:303-367`、`369-386`、`112-130`
- シナリオ: workerd プロセスは同一設定キーのリクエストで共有される。`handleWorkerdTransportFailure` は `reqCtx.Err() != nil` の場合（クライアント切断による context.Canceled、リクエスト timeout）に無条件 `s.discardWorkerd(slot, proc)` を呼び、共有プロセスグループを SIGKILL する。`MaxResponseBytes` 超過時も `discardWorkerd` で kill する（`workerd.go:358-362`）。同じ slot で同時実行されていた正常なリクエストもすべて transport failure/502 になる。次のリクエストは cold start で新しい workerd を起動し、クライアントが切断を繰り返すだけで再起動ストームを起こせる。
- 影響: 可用性低下・DoS（1 クライアントの abort で全同時リクエストが巻き添え）、レイテンシ増大（5s readiness + 設定ファイル書込/プロセス起動）。`handleWorkerd` の timeout は `context.WithTimeout(ctx, timeout)` で `ctx` は `r.Context()` 由来なのでクライアント切断でも発火する。
- 修正案: クライアント cancel だけでは workerd を kill しない（isolate 内の処理継続は timeout で個別制御）。ハング等は workerd のリクエスト cancel/isolate リサイクルを計画的に行い、全同時リクエストを巻き込むなら世代交代として slot を差し替え新リクエストは新プロセスへ。少なくとも cancel 理由とプロセス生死を分離し、refcount 付きで drain してから kill。
- テスト案: 同じ key で 1 本を timeout/cancel させ、並行中のもう 1 本が成功すること。oversize response 後に同一 slot の他リクエストが生き残ること。

### R-05 [High] isolate のストリーミング/SSE/WebSocket 不可、response 全バッファ、body 無制限

- 場所: `internal/runtime/isolate/workerd.go:349-366`（`io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))`）、`internal/runtime/isolate/proxy.go:177-233`（hop-by-hop/upgrade を削除）、`internal/runtime/isolate/server.go:290-311`、`internal/control/control.go:432-440`（gateway `MaxBodyBytes` 未設定＝0）
- シナリオ: workerd から返る SSE やチャンクストリームを最後まで読み切ってから一括 `w.Write(data)` するため、SSE はイベントが逐次届かず完了（または timeout）まで何も見えない。WebSocket は `Upgrade`/`Connection` が hop-by-hop として削除され、workerd への Upgrade 転送もレスポンス転送もできない。レスポンスが `MaxResponseBytes`（control 固定 4MiB）を超えると `discardWorkerd` でプロセス kill し 502 "response too large"。リクエスト body は runner で `http.MaxBytesReader` 等がなく、gateway も `MaxBodyBytes` 未設定のため無制限に workerd/wazero に流れ込む。wasm/stdout も同様に全バッファ。timeout は 30s 固定（control）。
- 影響: docs の「gateway で WebSocket/SSE 終端」「ストリーム対応」と実行層が不一致。長時間ストリーム/大容量レスポンスが異常終了し、単一リクエストの body で runner のメモリ/ディスク/セマフォを占有できる。エラーマッピングも 413 ではなく 502 で原因が分かりにくい。
- 修正案: ストリーミング可能な経路（http.Flusher / reverse proxy / `io.Copy` + limited writer）で上限を超えたらそのレスポンスだけ中断（接続切断、プロセスは kill しない）。SSE/WebSocket は Upgrade を許可して workerd まで透過し、上流と下流でタイムアウトを分離。リクエスト body 上限を gateway/runner 双方に設定し 413 を返す。MaxResponseBytes はストリーム累計に適用。
- テスト案: SSE が初回イベントをタイムアウト前に受信できる、WebSocket echo が通る、body 上限超過が 413、response 上限超過後に他リクエストが成功する。

### R-06 [High] wasm-isolate に host Binding 機能がなく完全に利用不能

- 場所: `internal/runtime/isolate/wasm.go:120-141`、`internal/runtime/protocol/protocol.go:87-100`
- シナリオ: wasm 実行は Go の `wasi_snapshot_preview1` だけで、WASI preview1 にはソケット API がない。`MOTHERBASE_BINDING_<NAME>` に `http://127.0.0.1:<port>/bindings/<nonce>/<name>` を入れているが guest は HTTP 接続できず、`MOTHERBASE_GATEWAY_URL`/`MOTHERBASE_CAPABILITY_TOKEN` も注入されない。コメントは「契約パリティのためだけ」「host-side WASI bindings ができるまで」と認めている。wasm 用の WASI import（host function で HTTP/Binding を提供）も、egress プロキシもない。
- 影響: `wasm-isolate` ワークロードは DB/KV/S3/他サービス Binding、egress が一切使えない。configspec は `bindings` を許可するため設定は成功し、実行時に環境変数の URL だけ見えて動かない（silent functional failure）。テストも URL 文字列の suffix 確認だけで実際の呼び出しを検証していない。
- 修正案: WASI 向け host module（import）で Binding 呼び出しを提供し、内部で binding proxy/セッション token を使う。あるいは少なくとも現段階では wasm-isolate への bindings/egress 設定を validation で明示エラーにし、docs/API 契約を修正。egress allow の扱いも統一。
- テスト案: WASI guest から host Binding import 経由で gateway へリクエストし認証ヘッダ・トークン更新を検証。未実装なら config validation テスト。

### R-07 [High] oci-pod は wrapper/secrets/capability/binding なし、未使用 token を注入

- 場所: `internal/runtime/k8s/render.go:292-325`、`394-409`、`internal/control/http.go:265-269`、`339-341`、`internal/control/workload_service.go:68-70`、`docs/architecture.md:50`
- シナリオ: docs は OCI 脱出ハッチでも「同等の環境変数・NetworkPolicy を適用する」としているが、実装は `container.Command` を上書きせず wrapper も走らせない。`renderContainerEnv` は OCI にも `MOTHERBASE_WORKLOAD` / `MOTHERBASE_CONTROL_URL` / `MOTHERBASE_DATA_DIR` / `MOTHERBASE_WORKLOAD_TOKEN`（K8s Secret 由来の静的 bootstrap token）を注入するが、control の bootstrap/refresh endpoint は `runtime != go-pod && != js-pod` を 404 にする（`http.go:265-268`, `338-341`）。したがって OCI コンテナは secrets・capability token・binding proxy・Binding URL・graceful shutdown/drain・artifact digest 検証を何も得られず、渡された token は `/internal/runtime/logs` にしか使えない（ログ偽造は可能）。OCI は `securityContext` に RunAsNonRoot/User 未設定（`render.go:420-431`）、`ReadOnlyRootFilesystem` も false、`Lifecycle` なし。
- 影響: OCI ワークロードが secrets/Binding/Zero-Trust mesh 契約を利用できない仕様乖離。長時間 token が不要にコンテナ env に露出し、悪用可能な静的 credential になる。OCI イメージが期待する env（PORT 等）もなく、アプリが 8080 以外なら Service/NetworkPolicy と不一致。
- 修正案: OCI 向けに wrapper 相当の sidecar/init もしくは bootstrap/refresh の明示的サポートを設計し、secret/capability/binding URL を wrapper 経由で注入。使わない `MOTHERBASE_WORKLOAD_TOKEN` は OCI から外す（logs を分離認証）。OCI の securityContext と termination/drain 契約を明文化。PORT/appPort の設定フィールドを追加。
- テスト案: OCI workload の bootstrap が意図通り成功/拒否されること、render が secrets/capability 契約と securityContext を満たすこと、OCI が token で unauthorized 操作できないこと。

### R-08 [High] 静的長期 Workload bootstrap token と平文内部通信

- 場所: `internal/control/control.go:121-127`（`WorkloadBootstrapToken` = HMAC(internalSecret, "motherbase-workload:"+workload)）、`internal/control/control.go:332`（同じ internalSecret を capability token の HMAC key に使用）、`internal/runtime/k8s/render.go:378-409`、`internal/control/http.go:241-244, 384`、`internal/app/control.go:124-162`（既定 `http://motherbase-control`）
- シナリオ: Pod ごとの bootstrap token は global internal secret から決定的に導出され、期限・ローテーション・失効機構がない。K8s Secret `mb-<workload>-token` として各 pod に env 注入され、wrapper の `MOTHERBASE_WORKLOAD_TOKEN` は pod 存続中ずっと有効。pod が侵害されると refresh endpoint を叩き続けて capability token（15m TTL）を無期限に再取得でき、capability の短命性が封じ込めに寄与しない。同一 internal secret を capability 署名 key と bootstrap token 導出 key に流用している。さらに bootstrap 応答（全 secrets 平文・capability token）、refresh、logs、isolate config への internal secret header が既定 HTTP（k8s 内は `http://motherbase-control`）で流れる。NetworkPolicy は平文通信を暗号化しない。
- 影響: Pod 侵害時の永続的な権限保持、internal secret 漏洩時の全 capability 偽造・全 workload bootstrap 偽造。クラスタネットワーク上の盗聴で secrets/capability/internal secret が取得可能。
- 修正案: domain separation（HKDF 等で用途別 key を派生）、workload bootstrap token の短命化/ローテーション（k8s Secret 更新＋wrapper 再取得）または mTLS/SPIFFE、内部通信 TLS 化、token 失効リスト。少なくとも capability key と bootstrap key は分離。
- テスト案: key 分離のテスト、bootstrap token 期限切れ/ローテーションで旧 token が 401、平文 HTTP を拒否する設定。

### R-09 [High] pod-wrapper の PID 1/プロセスグループ/シグナル処理の欠陥

- 場所: `internal/runtime/pod/run.go:248-268`（`readersWG.Wait()` → `cmd.Wait()`）、`279-281`（SIGTERM/SIGINT のみ Notify、ループなし）、`383-411`（メモリ監視/kill）、`internal/runtime/pod/proc_linux.go:14-23`、`internal/runtime/pod/run.go:301-356`
- シナリオ: (a) wrapper はコンテナの PID 1 だが孤児・孫プロセスの reap（`waitpid(-1)`/subreaper）をせず、direct child のみ `cmd.Wait()` する。子が daemon を fork して exit すると zombie が溜まる。(b) 子・孫は `setsid()`/`setpgid()` で別プロセスグループへ移動でき、`killProcessGroup(pid, ...)` と `processGroupRSS(pid)` の対象から外れるため、SIGTERM/SIGKILL の対象外・メモリ制限の対象外になる。親が exit して `setsid` 孫が stdout/stderr pipe を保持すると、`readersWG.Wait()` が永遠に戻らず `cmd.Wait()`/`exitCh` 到達不能。wrapper は子死亡を検知できず、wrapper プロセスも停止したままになる（zombie の親も残る）。(c) shutdown 中の 2 回目 SIGTERM/SIGINT は `select` を抜けた後なので無視され、強制終了要求が効かない。(d) 子が正常終了しても残存プロセスグループは kill されない（`close(stopMonitor)` のみ）。`cmd` に `Pdeathsig` もない。
- 影響: 悪意ある/バグのある成果物がラッパーの監視・kill・終了検知を回避でき、DoS/プロセスリーク/zombie 蓄積/コンテナ停止不能。シグナル 2 回目の forced shutdown 不能。
- 修正案: 子を `PR_SET_PDEATHSIG`、wrapper を subreaper（`PR_SET_CHILD_SUBREAPER`）にして孤児を waitpid ループで reap。プロセスグループだけでなく cgroup v2 で管理（kill/メモリ監視を cgroup に統一）。`cmd.Wait` と pipe reader を並行にし、stdout/stderr を直接 `io.Copy` ではなく監視付きにする。全 exit 経路で残存 pgrp/cgroup を kill。2 回目シグナルで即 SIGKILL。
- テスト案: 子が `setsid` で逃げて daemon を残すケース、孫が pipe を継承して親が exit するケース、2 回 SIGTERM で即終了するケース、孤児が zombie にならないケース。

### R-10 [Medium] ログ転送の上限不一致・drop・重複・検証不足

- 場所: `internal/runtime/pod/logs.go:18-24`（`maxLogLineBytes=64KiB`, `logQueueSize=256`, `logBatchMax=100`, `logSendTimeout=5s`）、`57-70`（enqueue で drop）、`125-150`（send 単発・リトライなし）、`internal/control/control.go:53`（`runtimeLogBodyMaxBytes=2MiB`）、`internal/control/http.go:364-425`
- シナリオ: 1 行最大 64KiB × 100 件 = 最大 ~6.5MiB の batch を送るが、control は 2MiB を超えると 413 を返し、sender は debug ログを残して batch 全体を破棄する。child が長い行を出すほどログが消える。channel 256 件満杯時は古い行/新しい行を silent drop。control 不可能時は batch ごとに 5s ブロックし、リトライ・スプールなし。さらに wrapper は `emitLogLine` で同じ行をコンテナ stdout/stderr にも書くため、K8s container logs と control logs の二重収集になる。control 側は `Timestamp` をクライアント値のまま保存し、`Stream` を検証せず `attrs_json` に無制限長で入れる（body 2MiB 上限までは 1 エントリの attrs が肥大可能）。message は bytes 切り詰め（`http.go:404-406`）で UTF-8 を壊す。AppendLog を 1 件ずつループし、途中失敗で部分保存のまま 500 を返す。stderr は一律 WARN、stdout は INFO 固定で ERROR/DEBUG 等を表現できない。
- 影響: 障害調査時にログ欠落・順序/時刻偽装・部分保存・ストレージ肥大。batch 拒否は通常の長いスタックトレースでも起こり得る。
- 修正案: sender の batch を control の 2MiB 上限に合わせて byte ベースで分割、overflow 時は件数/ドロップ数を明示ログ、リトライ/バックオフまたはローカル spool。control 側は timestamp を RFC3339 検証（不正ならサーバ時刻）、stream を enum （stdout/stderr）に制限し attrs 長上限、message は rune 境界切り詰め、トランザクション一括 insert。重複收集を避けるならどちらか一方に集約。
- テスト案: 64KiB 行 100 件の batch が分割され全件保存されること、control 停止中の drop 通知、timestamp/stream 不正値の 400、DB 書込途中失敗のロールバック。

### R-11 [Medium] workerd port TOCTOU・readiness 偽陽性・loopback 無認証

- 場所: `internal/runtime/isolate/workerd.go:433-446`（`freePort` は bind→close）、`137-140`、`228-259`（TCP dial だけで ready）、`buildWorkerdConfig`（`448-499`）で 127.0.0.1 の workerd socket を認証なしで公開
- シナリオ: `freePort()` が 0 番ポートを bind して閉じた後の空きポートを推測するため、并行起動や同一ホストの他プロセスが同じポートを取得できる（TOCTOU）。また readiness は `net.DialTimeout` 成功だけで判定し、その相手が workerd 自身か、まだ生存しているか（dial 直後の exit）を確認しない。ポートを奪った別プロセスが accept すると ready と誤認してリクエストを転送する。さらに workerd の HTTP socket は 127.0.0.1 に認証なしで立つので、ローカル共有環境では同一ユーザー/ホストの任意プロセスが workerd にリクエストを送り、worker の env secrets や Binding を使える（nonce は binding proxy のみ保護し workerd 直アクセスは保護しない）。
- 影響: 誤ったプロセスへのリクエスト転送（機密漏洩/誤応答）、起動失敗・フレーク、ローカルでの cross-process 機密アクセス。
- 修正案: 事前に bind した socket を workerd に渡せるなら渡す、無理なら bind 失敗/起動失敗をリトライし、起動後に子プロセス生死と /workerd の起動ログ/HTTP 応答を検証。workerd への全リクエストに per-process ランダムヘッダ（nonce）を付与し、worker 側（または workerd 前段）で検証できないなら loopback の Unix socket/専用 netns を使う。可能なら unix socket 配下に置く。
- テスト案: port 占有を再現する並行起動テスト、起動直後に exit する偽 workerd バイナリで readiness が成功しないこと、認証ヘッダなしでは worker が応答しないこと。

### R-12 [Medium] メモリ/CPU ガードの不正確さ・仕様との不整合・非 Linux

- 場所: `internal/runtime/isolate/workerd.go:278-301`（100ms ポーリング `processGroupRSS`）、`internal/runtime/pod/run.go:383-411`、`internal/runtime/pod/proc_linux.go` / `internal/runtime/isolate/proc_linux.go:25-73`、`internal/control/http.go:216-221,235`、`internal/runtime/k8s/render.go:434-461`、`internal/runtime/k8s/render.go:394-409`、`internal/app/pod.go:93-97`
- シナリオ: RSS は `/proc/<pid>/statm` の resident を pgrp ごとに 100ms 毎に合算する実装で、(1) setsid/setpgid で逃げた子孫を監視・kill できない、(2) shared pages を重複計上し RSS が実使用より大きく出て早すぎる kill になり得る、(3) cgroup memory.current/memory.events、swap、CPU quota/CPU 時間は一切見ていない（timeout まで CPU を使い切れる）。100ms 間で数十 MB〜GB のバースト割当は検出前にホスト OOM を起こす。監視対象ごとに `/proc` 全走査するため workerd プロセス数 N で O(N×P) の CPU 負荷。(4) pod-wrapper の `MemoryLimitBytes` は K8s の workload `resources.memory` から導出されず（render は `MOTHERBASE_MEMORY_LIMIT_BYTES` を渡さない）、常に既定 256MiB で監視。仕様が 1Gi なら 256MiB で早期 kill、仕様が 128Mi なら cgroup OOM と二重管理で挙動不一致。(5) CPU limit は K8s pod のみで、isolate-runner には per-workload CPU 制限が存在しない（docs の「CPU/メモリ/壁時計タイムアウトを厳格強制」と乖離）。(6) `proc_linux.go` は `//go:build linux` のみで他プラットフォームのスタブがなく、非 Linux ではビルドが壊れる。
- 修正案: cgroup v2（memory.max/current、memory.events の oom、cpu.max、psi）ベースの監視と kill に統一。x86/arm 共通に cgroup を利用できない場合は rusage/rlimit/周期的な厳密監視に加え setsid 検知。K8s manifest に resources requests/limits を必ず設定し、pod bootstrap に `memory_limit_bytes`/`cpu_limit` を追加して wrapper と共有。非 Linux スタブ追加または platform を明示。
- テスト案: 子が setsid してメモリ確保するケースで kill されること、pod bootstrap の memory が wrapper に反映されること、render が `MOTHERBASE_MEMORY_LIMIT_BYTES` を設定すること、CPU 使用時間上限のテスト。

### R-13 [Medium] wazero の永久 pin・キャッシュリーク・毎リクエスト高コスト

- 場所: `internal/runtime/isolate/wasm.go:25`（`sharedWasmCompilationCache` グローバル）、`98-208`、`282-302`（`wasmPinned` と `wasmPinRT`）、`internal/runtime/isolate/server.go:267-278`（Close）
- シナリオ: `ensureWasmPinned` は wasm の sha256 ごとに `CompiledModule` を `wasmPinned` map に追加し、`Server.Close` まで削除しない。artifact をアップロード/ロールバック/世代更新するたびに新しい sha256 のコンパイル済みモジュールがメモリに残留し、共有 `sharedWasmCompilationCache` もプロセス終了まで閉じられない。さらに毎リクエストで `os.ReadFile(wasmBytes)`、sha256、`wazero.NewRuntimeWithConfig`、`wasi_snapshot_preview1.Instantiate`、`rt.CompileModule`、`rt.InstantiateModule` を実行し、`ensureWasmPinned` は mutex を保持したままコンパイルするため、1 回の巨大 wasm コンパイルが全 wasm リクエストをブロックし、timeout 付きで失敗すると後続も待たされる。config を毎リクエスト control から取得して secrets 復号・capability 発行も行う（`server.go:320`）。
- 影響: 長時間運用で isolate-runner のメモリが単調増加（artifact 世代数に比例）。wasm のレイテンシ/スループットが低く、コンパイル競合で tail latency が悪化。
- 修正案: digest キーの LRU/参照カウントで pin を evict し、サイズ/モジュール数上限を設定。共有キャッシュのライフサイクルを明示（Server ごと/プロセス全体、Close でクリーンアップ）。コンパイルは単一 goroutine/単一 flight で行い、リクエスト処理はコンパイル済みモジュールを再利用（呼び出しごとに新しい instance のみ）。artifact は digest キャッシュ/メモリマップで再読込回避。
- テスト案: 異なる wasm digest を多数実行しても pin 数/メモリが上限で抑えられること、同時リクエストでコンパイルが重複しないこと、`Close` 後にキャッシュ/モジュールが解放されること。

### R-14 [Medium] `AllowEgress` 無視・名前衝突・semaphore key の設定漏れ

- 場所: `internal/runtime/isolate/workerd.go:448-499`、`internal/runtime/protocol/protocol.go:37-52`、`internal/control/http.go:236`、`internal/runtime/isolate/server.go:420-444`
- シナリオ: (a) control は `AllowEgress: !workload.Egress.IsDeny()` を返すが、isolate 側で `AllowEgress` を参照するコードが存在しない。workerd の `globalOutbound` は常に `bindingsProxy` 固定で、proxy は `/bindings/<nonce>/<name>/...` 以外 404 を返す。よって `egress: allow` / allowlist を設定しても外部 fetch は常に失敗し、deny と同じ挙動（仕様不一致）。WASM も同様。(b) `buildWorkerdConfig` は env → secrets → `MOTHERBASE_WORKLOAD` → binding env の順で map に格納するため、secret/env に `MOTHERBASE_WORKLOAD` や `MOTHERBASE_BINDING_DB` 等があると built-in が silent override（`MOTHERBASE_BINDING_*` は binding 名と衝突し得る）。`MOTHERBASE_WORKLOAD` と env 名/secret 名の予約語検証もない。(c) `semaphoreKey` は TimeoutMs / MaxResponseBytes / MemoryLimitBytes / AllowEgress を含まないので、これらが変わっても既存 workerd プロセスとメモリ監視値（monitorWorkerd 起動時引数）は古いまま。特に `Resources.Memory` の変更が効かない。
- 影響: egress 設定が機能しない（機能欠落）、設定値が古いまま適用されず予期しない kill/無制限動作、予約変数との silent な競合。
- 修正案: egress を実装する（許可ホスト/CIDR を検証する outbound proxy を経由）か、未対応を validation で拒否。予約 env 名と binding 名衝突を validation でエラー。semaphore/slot key はプロセス設定に影響する全フィールド（timeout/max response/memory/egress 等）を含め、変更時は再構成。
- テスト案: egress allow/allowlist の実 fetch（モック outbound）と deny の 404、予約名衝突の設定拒否、MemoryLimitBytes 変更で新しい制限が適用されること。

### R-15 [Medium] pod-wrapper の env 契約・PORT・Node 解決・staging

- 場所: `internal/runtime/pod/run.go:544-586`（`buildChildEnv`/`validEnvName`）、`218-224`、`130-181`（`stageArtifact`）、`internal/runtime/k8s/render.go:32, 311-325, 394-409`、`internal/control/configspec`（app port/env フィールドなし）
- シナリオ: (a) `buildChildEnv` はホストから PATH/HOME/TMPDIR のみ継承し boot.Secrets を先に入れた後に built-in を上書きするため、secret 名 `PATH`/`HOME`/`TMPDIR` が許可されている（secrets 正規表現 `^[A-Z_][A-Z0-9_]*$`）と child の PATH 等を書き換え、`MOTHERBASE_BINDING_*`/`MOTHERBASE_GATEWAY_URL`/`MOTHERBASE_CAPABILITY_TOKEN` と衝突した secret は silent に消える。`validEnvName` は `=` と NUL しか拒否せず POSIX 名検証や予約 prefix 拒否をしない。(b) wrapper は app port を子へ渡さず（`PORT` 等）、wrapper 自身も app の HTTP をプロキシしない。K8s は containerPort/Service targetPort/NetworkPolicy を 8080 固定（AppPort RenderOptions はコード API のみで configspec から設定不能）。子アプリが `PORT` を見て待ち受ける慣習や 8080 以外ポート設定は動かず、アプリは暗黙に 0.0.0.0:8080 で listen する必要がある。(c) `js-pod` は `node <artifactPath>` のみで、artifact は単一ファイル staging され package.json/node_modules を持たない。`.js` は package.json がないため ESM `import` が動かず（CJS か .mjs 必須）、相対 import も解決できない。`cmd.Dir` 未指定で cwd は image WORKDIR `/var/lib/motherbase`（read-only PVC マウント）。(d) `stageArtifact` は `os.MkdirTemp("", ...)` で `/tmp` にコピーし、go-pod 0700/js-pod 0644、サイズ上限なし（アップロード上限 256MiB を pod ごとに複製）、`/tmp` が noexec のノードでは go-pod が実行不能、wrapper SIGKILL/クラッシュで tmp dir が残留。`src.Stat()` エラーを無視してサイズ検証をスキップする（`run.go:157-172`、ただし digest 検証は後段で実施）。
- 影響: 設定された secret が反映されない/child 環境を壊す、アプリが起動しても Service から到達不能、JS アプリの互換性失敗、ディスク/権限による起動失敗と残留機密。
- 修正案: env 名を POSIX regex で検証し、予約名（`MOTHERBASE_*`, `PATH`, `HOME`, `TMPDIR`）と binding 名の衝突を validation エラーに。`PORT=<appPort>`（および listen address 契約）を render から注入し、configspec に app port を追加。js-pod は bundle/エントリファイル/deps の staging 契約を定義（または package を含む artifact 形式）。staging は書き込み可能な emptyDir（`MOTHERBASE_RUNTIME_DIR`）を明示、サイズ上限、起動時 stale 掃除、noexec 対応方針。stat error は失敗扱い。
- テスト案: secret 名 `PATH`/予約名の拒否、PORT 注入と 8080 以外のアプリ、ESM `.js`/相対 import ケース、/tmp noexec と容量超過の起動失敗、クラッシュ後 clean-up の再現。

### R-16 [Medium] K8s の probe・resources・securityContext・fsGroup 不備

- 場所: `internal/runtime/k8s/render.go:311-355`（workload Deployment; probe なし、pod SecurityContext なし）、`420-431`、`434-461`、`deploy/k8s/base.yaml:181-203, 287-309, 317-333`、`internal/install/manifest.go:231-242, 316-373`
- シナリオ: (a) control の readinessProbe/livenessProbe は `/healthz`（store ping しない）で `/readyz` を使わず、DB/ストア異常でも Ready のまま。isolate-runner の probe も `/healthz` 固定で control 不通・workerd バイナリ欠落・runtime dir 書込不能でも 200。workload/OCI には probe が一切なく、wrapper の `/readyz` は `127.0.0.1:<ランダムポート>` で外部から到達不能、しかも `ready.Store(true)` は `cmd.Start()` 直後（`pod/run.go:238-246`）でアプリの listen 完了を待たない。子が起動時に hang しても liveness で再起動されず、K8s は Ready と誤認してトラフィックを流す。(b) workload Deployment の resources は `Limits` のみで `Requests` なし（render.go:434-461）、CPU/memory 未指定なら無制限 BestEffort。control/isolate-runner manifests は resources 自体なし。GPU は `nvidia.com/gpu: 1` の limit のみで node affinity/toleration/device plugin 前提の検証なし。負の quantity 等は k8s API まで素通し。(c) workload pod の `SecurityContext`（pod-level）が nil で `fsGroup` なし。container は UID 1000 だが、writable volume `/data/<name>`（ephemeral/PVC）は root 所有のままになる可能性があり、書き込み不能になり得る。OCI は RunAsNonRoot/User/ReadOnlyRootFilesystem 未設定、wrapper も ReadOnlyRootFilesystem 未設定（`/tmp` staging のため要 emptyDir 化）。(d) isolate-runner の `terminationGracePeriodSeconds: 30` に対し app の shutdown は 15s（HTTP Shutdown）+ 15s（Server.Close、さらに後述の無期限待ち）でグレースを超え SIGKILL される。wrapper の terminationGrace 35 vs preStop 2s + graceful 10s + kill待ち5s + log flush 10s はギリギリ。
- 影響: 異常インスタンスへのルーティング、ハングの自動復旧なし、OOM/CPU 競合、GPU Pending、非 root 権限での書込失敗、シャットダウン中の強制 kill とリソース残留。
- 修正案: control readiness を `/readyz` に、isolate-runner に依存先/バイナリ確認を含む readyz 追加（起動失敗時 503）、workload は wrapper が固定/既知 port で app readiness をチェックし probe を設定、NetworkPolicy の probe 許可も考慮。requests を limits と同値または明示設定、control/isolate にも必ず resources を設定。workload pod に fsGroup/RunAsGroup と initContainer chown または volume 所有設定、OCI に非 root 既定/検証。grace period を合計タイムアウトより大きく調整。
- テスト案: render テストで `/readyz` probe、requests、pod fsGroup、resources の存在、OCI non-root、terminationGrace > app timeout を検証。E2E で child 未 listen 時の NotReady とハング時の liveness 再起動。

### R-17 [Medium] isolate runner の Close が timeout 後も無期限待機し得る

- 場所: `internal/runtime/isolate/server.go:216-265`（特に 230-254 行）、`internal/app/isolate.go:135-142, 159-163`
- シナリオ: `Close(ctx)` は drain を ctx タイムアウトまで待った後 `baseCancel()` と `killAllWorkerd()` を呼ぶが、その直後に `<-drained` を無条件で待ち、`s.procWG.Wait()` も無条件、`s.proxySrv.Close(); <-proxyDone; <-proxyShutdown` も待つ。wazero の `WithStdin(r.Body)` はホスト関数 `fd_read` で client の slow body を読む間ブロックし得、`CloseOnContextDone` はホスト関数ブロックを中断できないため、`reqCtx` がキャンセルされても handler が戻らないケースで `drained` が永久に閉じない。`RunIsolateRunner` は `httpServer.Shutdown(15s)` → `httpServer.Close()` → `CloseIsolateServer(15s)` の順だが、Close が ctx を無視して待つため SIGTERM 後 K8s grace 30s を超過し SIGKILL される。`killAllWorkerd` 後の `procWG.Wait()` も、reaper が `readers.Wait()` を先に行う構造（`workerd.go:205-217`）のため、子孫が stdout/stderr pipe を継承していると `cmd.Wait()` に到達せず待機し続ける。
- 影響: ローカル/CI 停止ハング、K8s rollover の強制 kill、workerd temp dir/session 残留。`Close` の ctx 契約違反。
- 修正案: timeout 到達後は return ctx.Err() せる設計にし、handler 側で request body/connection を close して確実に解放、reaper は readers と Wait を並行にし WaitDelay/自主 kill を設定、`procWG.Wait` に上限。drain/close の timeout を分割し全体を grace 内に収める。
- テスト案: 遅い stdin を読む wasm guest + Clear/Close で ctx 期限内に戻ること、pipe を継承する孫を持つ子で Close がハングしないこと。

### R-18 [Medium] control runtime endpoint の DoS/検証不足/毎リクエスト処理

- 場所: `internal/control/http.go:157-239`（isolate config）、`246-316`（bootstrap）、`319-353`（refresh）、`355-427`（logs）、`internal/runtime/isolate/server.go:320, 357`
- シナリオ: (a) isolate の全リクエストで runner が `fetchIsolateConfig` を呼び、control は毎回 `secretStore.ForRuntime`（全 secret 復号）と `capabilities.Issue`（新しいランダム nonce の token 発行）を行う。runner は config 取得後に semaphore を取得するため、429 で弾かれる混雑時も control 呼び出しと秘密復号が先に走る。発行された token の大半は workerd が既に起動済みなら使用されない（workerd の session は初回 token と期限前 refresh のみ）。 (b) refresh は static workload token で何度でも新規 capability token を発行でき、旧 token の失効もない。 (c) logs endpoint は token header が空でないかだけ先に見て body を 2MiB まで読んで JSON parse してから token 検証する。タイムスタンプ未検証、stream 値を任意文字列で attrs_json に無制限保存、message を byte 切り詰め、1 件ずつ AppendLog + broadcaster。エントリ途中で DB エラーになると部分書込のまま 500。workload 存在/ runtime 種別の検証なし（削除済み workload 名でも token さえ正しければ保存される）。
- 影響: 高負荷時/認証前リクエストでの control の CPU・暗号処理・SQLite 負荷、token 発行乱発、ログ DB 肥大/部分書込/偽時刻、旧 token の再利用期間拡大。
- 修正案: config（secrets/binding/token 以外の不変部分）を digest/secret generation 付きでキャッシュし、token は wrapper/worker 起動時と refresh のみに発行。runner の semaphore 判定を可能なら config キャッシュ後・fetch 前に近づける。logs は header 存在チェック→token 検証→body の順にし、timestamp/stream 検証、attrs 長上限、トランザクション insert、workload の存在/更新時刻検証を行う。refresh は発行レート制限/監査、可能なら旧 token の短いオーバーラップ失効。
- テスト案: 429 時に control config 呼び出しが増えないこと、不正 timestamp/stream/attrs 長の 400/413、DB 失敗時の全ロールバック、削除 workload への logs 拒否。

### R-19 [Medium] binding proxy の無制限並列・上限なし・tail 任意パス・token refresh 差異

- 場所: `internal/runtime/pod/proxy.go:58-79, 120-190`、`internal/runtime/isolate/proxy.go:60-78, 113-175`、`internal/runtime/protocol/protocol.go:89-97`
- シナリオ: 両 proxy ともリクエスト並列数・body/response サイズ・上流タイムアウト（`forwardClient.Timeout = 0`）・Idle/Write タイムアウトを設定せず、child/worker が接続を保持する限り goroutine と上流接続が占有される。`handleProxy` は binding 名確認後、残りの `tail` を任意のパスとして `gatewayURL + "/" + tail` に転送する（例: `.../DB/internal/invoke/...` や `/bindings/<nonce>/DB/../...`）。gateway 側の capability authorizer が最終防衛だが、proxy 自体は binding 先サービス/パスを制限しない。`lookupBinding` は `MOTHERBASE_BINDING_<name>` alias を受け付けるため名前空間が二重化。refresh は mutex を HTTP 通信中保持し、control 不調時は最大 10s 全 binding リクエストをブロック。isolate は期限切れ token でも refresh 失敗時に古い token を gateway へ転送して 401 を繰り返し、リクエストごとに control へ再試行（pod は期限切れなら 401 を返す）で挙動不一致。
- 影響: 悪意ある/暴走 workload による runner/pod/control の fd・メモリ・goroutine 枯渇、control 障害時のレイテンシ増幅、防御層の希薄化。
- 修正案: proxy に MaxBytesReader・レスポンス上限・上流/全体タイムアウト・同時接続数上限を設定。binding ごとに許可された gateway path prefix（authorizer と同一定義）だけ通す。refresh は単一 flight + バックグラウンド更新/前倒し refresh にし、期限切れ token の再試行ループを抑止。alias を廃止または文書化。
- テスト案: 上限超過の 413/429、上流ハングで timeout、tail の `../`/internal path 拒否、同時 refresh が 1 回であること、期限切れ時の挙動統一。

### R-20 [Medium] Secret 更新・token Secret 変更が pod rollout に反映されない

- 場所: `internal/runtime/k8s/render.go:720-736`（configHash は workload spec + active artifact のみ）、`internal/runtime/k8s/reconcile.go:301-356`（deploymentMatches）、`internal/control/services.go:50-70`（SetSecret は reconcile を呼ばない）、`internal/control/config_server.go:537-688`
- シナリオ: wrapper は起動時に一度だけ bootstrap で secrets を取得し、実行中に reload しない。control で secret を SetSecret しても reconcile/rollout は走らず、Deployment の configHash にも secret 世代が含まれないため、既存 pod は旧 secret のまま動き続ける。同様に control の internal secret を差し替えた場合、reconcile は K8s Secret の token 値を更新するが（`secretMatches` で Update）、Deployment template は Secret 参照名だけで変更がないため rollout されず、既存 pod の `MOTHERBASE_WORKLOAD_TOKEN` は旧 token のまま 401 になり続ける。逆に workload `Resources` だけ変更しても、workerd 側は R-14 の key 漏れで旧 memory 設定が残る。
- 影響: secret ローテーションが実質無効（漏洩時の封じ込め不能）、control secret 更新で全 pod が auth 不能、設定と実稼働の不一致。
- 修正案: secret 世代/workload token revision を configHash に含め、SetSecret で対象 workload を reconcile（または rollout トリガ）する。wrapper に secrets 再取得（bootstrap 再取得/refresh 相当）または SIGHUP による再読込を実装。internal secret 変更時は token 更新に加え rollout を強制。
- テスト案: SetSecret 後に Deployment template annotation が変わること、pod wrapper が新 secret を取得すること、token Secret 更新で旧 pod が新 token を受けること。

### R-21 [Low] isolate ログの欠落と runner ログへの秘密混入可能

- 場所: `internal/runtime/isolate/workerd.go:193-204`（stdout は Debug、stderr は Warn）、`internal/runtime/isolate/wasm.go:304-310`（stderr を 4096 bytes 切り詰めて Warn ログ）、`internal/app/isolate.go:92`（LevelInfo）
- シナリオ: js-isolate の worker `console.log`/stdout は runner の Debug ロガーに渡されるが LevelInfo のため破棄され、control の workload logs に保存されない。stderr は Warn として runner の stderr（K8s container logs）に出るだけで、control logs には入らない。wasm 失敗時は guest stderr を 4KiB 切り詰めて runner ログに出す（guest が secret を stderr に書くと container logs に残る）。ログ行は 64KiB で無通知切り詰め。wasm の `logWasmFailure` は ctx deadline 超過時 Debug になるが、stderr に秘密が残る可能性は残る。
- 影響: isolate の運用監視不能、監査ログ欠落、container logs 経由の秘密漏洩。
- 修正案: isolate の stdout/stderr を pod と共通の log パイプライン（control logs）へ構造化転送し、秘密値はログから redact/フィルタ。切り詰めは明示 marker 付き。
- テスト案: worker console/stdout/stderr が control logs に届くこと、秘密文字列を含む出力が redact されること。

### R-22 [Low] Dockerfile の補足（workerd 同梱は成立、供給網/再現性に改善余地）

- 場所: `Dockerfile:18-19,30-31`
- 確認結果: workerd は npm パッケージの `bin/workerd` 単体を `/usr/local/bin/workerd` にコピーしているだけだが、ローカルの同種バイナリで `/workerd/workerd.capnp` import を含む設定を実行し `Listening on http://127.0.0.1:...` まで起動することを確認した（schema はバイナリに埋め込み）。Node 24 ベースイメージに node が残るため js-pod も動作条件を満たす。
- リスク/改善: `npm install --prefix /workerd ... @cloudflare/workerd-linux-64@1.20261217.1` は lockfile なし・`--ignore-scripts` なしでビルド工程のサプライチェーン/再現性が弱い（バージョン固定は良い）。final image は `node:24.24.0-bookworm-slim` をタグ参照で digest pin なし。healthcheck は k8s probe 側で代替されているが、Docker 単体では無し。`workerd` の正式版との互換性は互換日付 `2026-12-17` とパッケージ版が一致している点は良い。
- 修正案: `npm ci` + `package-lock.json` 固定（またはバイナリの checksum 検証）、`--ignore-scripts`、ベースイメージ digest pin、必要なら OCI ラベル。ビルドの再現性テストを CI に追加。

### R-23 [Medium] テストの実効性と欠落

- 場所: `internal/runtime/isolate/workerd_test.go:20-35`（`MOTHERBASE_WORKERD_BIN` 未設定かつ PATH に workerd なしで `t.Skip`）、`internal/runtime/isolate/runtime_dir_test.go:114-118`（同じ）、`internal/runtime/pod/run_test.go:504-507`（node なし skip）、`.config/mise.toml:30-42`（`test:go` は `go test -race -count=1 ./...`、workerd 環境変数なし・workerd tool なし）、`internal/runtime/isolate/testmain_test.go:28-62`（毎回 wasm guest を go build）
- シナリオ/現状:
  - `mise run test` の Go テストは実 workerd バイナリをインストール/指定しないため、ローカル/CI では `TestWorkerdIntegration` と `TestReadOnlyDataDirWorkerdUsesRuntimeDir` が既定で skip される。Docker イメージ内や `MOTHERBASE_WORKERD_BIN` 設定時のみ実パスが走る。Wasm テストは go で guest をビルドして必ず実行される（go は mise 管理）。`TestRunJSPodWithNode` は node が mise にあれば実行される。
  - 実 workerd テストは 1 本の happy path（env/binding/outbound 404/timeout 後再起動）のみ。カバレッジされていない: クライアント cancel による共有プロセス kill、並行リクエスト、secret/artifact 変更時の旧プロセス残留、memory monitor による kill、MaxResponseBytes 超過、SSE/WebSocket/ストリーム、port 競合/readiness 偽陽性、予約 env 名衝突、AllowEgress。`workerd_test.go` の `/outbound` は 404 を確認しており「egress が常に拒否」という現状の欠陥をテストが固定している。
  - pod テストは env 注入、graceful/forced kill、exit code、digest/パス/symlink、log forwarding、binding refresh、memory guard、node js-pod、read-only staging をカバーするが、setsid 孫/pipe 継承/PID1、secret 名衝突/PATH 上書き、PORT/非 8080、log batch >2MiB/drop/control 停止、context cancel と child start の競合、artifact サイズ/noexec は欠落。`TestRunJSPodWithNode` は単純 fetch のみで ESM module resolution を検証しない。
  - control テストは runtime endpoints の認証/401/413/ログ truncation を確認するが、`handleRuntimeLogs` の timestamp/stream/attrs 検証、部分書込、isolate config の毎回 token 発行/秘密復号キャッシュ、refresh 失効なしをテストしない。k8s render テストは OCI に token env を注入する現状を期待値として固定しており（`render_test.go:421-423`）、Pvc マウントのクロステナント露出・isolate runner の NetworkPolicy・probe 不足・fsGroup 欠落・resources requests 不在を検出しない。
  - 既存の `TestWorkerdIntegration` 等は実プロセス/タイミング依存（5s/350ms 等）で、`-race` 下でも race 検出できる並行アクセス試験がない。
- 修正案: `test:go` に workerd 取得（Docker 内ビルドや mise tool/npm install スクリプト）を追加し、環境依存 skip を CI でゼロにする（または別ジョブで必須化）。上記欠落を回帰テストとして追加。`go test -race` で workerd/pod 並列 cancel、Close、ログ送信を回す。`mise run test` の結果に skip 数と対象を出力。
- テスト案: 各詳細の「テスト案」を参照。最低限、R-01/R-02 の権限境界テスト、R-03 のプロセスリーク、R-04 の並行 cancel、R-05 の SSE/上限、R-06 の wasm binding 実呼出、R-09 の setsid/pipe、R-20 の secret rollout、R-17 の Close timeout。

---

## 参考: 確認できた良好な点（監査で問題としなかったもの）

- bootstrap の digest 検証（staged copy 全体を SHA-256 検証）、DataDir 内/外の symlink 脱出拒否、`resolveArtifact` の正規化・regular file 検査、constant-time token 比較（`control/http.go:95-102, 241-244`）は適切。
- pod artifact staging は private temp dir（0700）+ `O_EXCL` で、go-pod 0700 / js-pod 0644、通常終了/失敗時の `RemoveAll`、read-only DataDir 対応テストがある（ただし R-15 の残留/上限/noexec は別）。
- workerd の capnp 値エスケープ `capnpQuote` は制御文字・引用符・UTF-8 不正バイトを処理し、テストあり。workerd の `worker.js`/`config.capnp` は per-process 0600 dir に書き、終了時 reaper が削除する。最小 env（HOME/TMPDIR/PATH のみ）で workerd を起動している。
- binding proxy の client `Authorization`/`X-MotherBase-*`/hop-by-hop/Connection 指定ヘッダ除去は概ね正しく、response の Content-Length/接続ヘッダ除去も実装・テストされている。nonce は 16 バイト乱数。
- `semaphoreKey` は秘密値そのものを平文で map key に含めず SHA-256 化している（ただし R-03/R-14 の対象外フィールド/リークあり）。
- Dockerfile の workerd 同梱は最小プローブで起動確認できた（R-22 の供給網改善余地は残る）。
- wazero の envelope は status 範囲チェック、body_base64 検証、hop-by-hop/content-length 除外、body 長上限、stdout 上限超過検出を実装し、テストあり（ただし R-06/R-13 の機能/リーク欠陥）。

## 推奨対応順（上位のみ）

1. R-01（PVC 分離）、R-02（isolate-runner 認証/NetworkPolicy）、R-08（token 分離・TLS）
2. R-03/R-04/R-05/R-17（workerd ライフサイクル・キャンセル・ストリーム・Close）
3. R-06/R-07（WASI Binding / OCI 契約）
4. R-09/R-12（pod PID1・cgroup 監視）
5. R-10/R-15/R-16/R-20/R-23（ログ/env/k8s/rollout/テスト）
