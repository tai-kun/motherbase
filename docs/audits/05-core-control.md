# 05 Core / Control 正確性・不変条件 敵対的監査レポート

- 対象: `internal/configspec`, `internal/store`, `internal/secrets`, `internal/artifacts`, `internal/logging`, `internal/hostmonitor`, `internal/auth` (暗号理論以外の意味論), `internal/control`, `internal/app`, `internal/cli`, `internal/install`, `proto/motherbase/v1`
- 方式: リポジトリは読み取り専用。既存の対象 Go テストを実行（全対象パッケージ PASS）し、別途 `/tmp/opencode/audit-core-scratch` にモジュールを置いて公開 API 経由の再現テストを実施。リポジトリファイルの変更・コミット・k3d/e2e/install は未実施。
- 基準: 仕様は `README.md`, `docs/architecture.md`, `docs/features.md`, proto コメント、および既存テストが示す契約。

## 重大度サマリ

| ID | 重大度 | タイトル |
|---|---|---|
| C-1 | Critical | OIDC プロビジョニングが username/空 email で既存ユーザー（特に初期 admin）を乗っ取り、role も更新しない |
| C-2 | High | OIDC の state がブラウザに束縛されずログイン CSRF が成立する |
| C-3 | High | インストーラーが `kubectl get secret` 失敗・破損時に新しい認証情報を生成し既存 master key を上書き（シークレット復号不能） |
| C-4 | High | シークレット `Set` のバージョン/AAD 不整合で暗号文が破損保存され、`Delete` が `s.mu` を取らず単一プロセスでも競合する |
| C-5 | High/Medium | `WatchLogs` が broadcaster の drop を検知できず、live/backlog 境界でログを無通知に欠落する |
| C-6 | High/Medium | artifact-only push / rollback 後の ETag が再起動で変わり、canonical YAML の sha256 契約を破る |
| C-7 | Medium/High | `PushConfig` の DB 保存→状態更新→snapshot 差替えが非原子的で、途中失敗で DB とメモリ状態が分裂する |
| C-8 | Medium | `gateway.tls` 変更を push しても実行中の TLS 設定に反映されない |
| C-9 | Medium | YAML merge key 使用時、presence 判定が merge を辿らず `rate_limit.enabled: false` 等が既定値に巻き戻る |
| C-10 | Medium | topic trigger / topic ACL / 負の resource quantity / passkey origin / method 正規表現の検証穴 |
| C-11 | Medium | `QueryLogs` の `before_id` ページングが最古側を返し、直前ページを取得できない |
| C-12 | Medium | 更新時 `artifact` パスを変えても旧 active artifact を黙って維持（`--no-artifacts`/API 直接 push） |
| C-13 | Medium | `DiffConfig` が保護 DB の transition 検証をせず、`mb diff`/`--dry-run` が「有効」と誤表示 |
| C-14 | Medium | Pod のシークレットローテーションが refresh で反映されず、2 世代ローテーションが再起動なしに機能しない |
| C-15 | Medium | isolate の egress 契約が bool のみで allowlist を表現不能、空 allowlist も `allow_egress=true` になる |
| C-16 | Medium | `ForRuntime` が `X` と `X_PREVIOUS` の名前衝突で誤った値を注入する |
| C-17 | Medium | `mb push` は既定で `base_revision=0`（競合検査スキップ）を送り、Web UI/CLI 共存時の上書きを検知しない |
| C-18 | Medium | bootstrap token を INFO ログに平文出力する |
| C-19 | Medium | `store.Open("file:...")` が WAL / immediate txlock / 0600 ファイル保護を適用しない |
| C-20 | Medium/Low | 認証・セッション・トークンの清掃/競合: 期限切れセッション未清掃、`last_used_at` 逆行 |
| C-21 | Low/Medium | 残りの検証・耐久性・境界ケース（負荷時 overflow、UTF-8 切断、NaN ログ消失、key file レース等） |

---

## Critical / High

### C-1 [Critical] OIDC プロビジョニングが既存ユーザーを乗っ取る（初期 admin は email 空）

- 箇所: `internal/auth/oidc.go:309-360`（特に `:338-343`）、`internal/auth/service.go:385`（SetupAdmin が email `""` で作成）、`internal/auth/oidc.go:249-294`
- シナリオ:
  1. 初期セットアップで `admin` が作られる。`SetupAdmin` は `CreateUser(ctx, username, "", hash, RoleAdmin)` なので `users.email == ""`。
  2. OIDC を有効化し、IdP 側の任意アカウントが `preferred_username: "admin"`（または email local-part が `admin`）でログインする。`allowed_emails` が空なら viewer 想定でも、非空でも攻撃者 email が許可されていれば到達する。
  3. `provisionOIDCUser` の候補先頭 `base = "admin"` を `UserByUsername("admin")` がヒット。条件
     `email == "" || existing.Email == "" || strings.EqualFold(existing.Email, email)` は `existing.Email == ""` のため無条件に true。
     subject の一致は一切見ていない。
  4. 既存 `admin`（RoleAdmin）がそのまま返り、`createSession` で管理者セッションが発行される。
- 追加の同根バグ: OIDC ユーザー同士でも email が空なら同じ preferred_username で他人のアカウントに入れる。既存ユーザーの role は再計算されないため、`allowed_emails` から外しても既存 admin は admin のまま、逆に許可リストへ追加しても viewer のまま。
- 影響: 認証境界の完全な突破（リモート admin 取得）。ローカル専用設定でも OIDC を有効化した瞬間に成立。
- 修正: `users` に OIDC identity（issuer, subject の複合一意）を保存し subject で解決する。既存ローカルユーザーとの自動リンクは「非空の検証済み email が完全一致し、明示的に許可された場合のみ」。username 検索での既存返却を禁止。ログイン毎に現在の `allowed_emails` から role を再計算（または拒否）。
- 必要テスト: (a) email 空の setup admin と OIDC `preferred_username=admin` で新規ユーザーが作られ admin にならない、(b) 同一 username/空 email の別 subject が別ユーザーになる、(c) allowed_emails 変更で role が更新/拒否される。

### C-2 [High] OIDC state がブラウザに束縛されずログイン CSRF

- 箇所: `internal/auth/oidc.go:126-189`（state 発行・保存）、`:192-307`（callback。state は `query.Get("state")` のみで消費、Cookie/セッションとの照合なし）
- シナリオ: 攻撃者が自分のブラウザで `OIDCLoginURL` を呼び、IdP で自分のアカウントを認可して `state`+`code` 付き callback URL を取得。その URL を被害者に踏ませる。サーバーは state を有効なものとして消費し、code を攻撃者アカウントで交換し、被害者ブラウザに attacker アカウントの `mb_session` Cookie を設定する。
- 影響: ログイン CSRF。被害者がその後アップロードした秘密情報/設定が攻撃者アカウントに帰属し、攻撃者が閲覧できる。SSO 連携の定番攻撃。
- 修正: 開始時に暗号学的な state を HttpOnly/Secure/SameSite=Lax の短期 Cookie に保存し、callback で Cookie と query state の一致（および flow.ExpiresAt）を検証。`redirect_to` も flow にのみ保持済みだが Cookie 束縛と併用。
- 必要テスト: Cookie なし/別 state Cookie での callback が拒否され Set-Cookie を返さないこと。

### C-3 [High] インストーラーがエラー時に新しい認証情報を生成して既存 Secret を上書き

- 箇所: `internal/install/install.go:264-293`（`resolveCredentials`, `reuseSecretValue`）、`:295-303`（apply）、`internal/install/manifest.go:184-199`（`kubectl apply` 対象の Secret データ）
- シナリオ:
  1. 既存 MotherBase に対し `mb init` を再実行。
  2. `kubectl get secret motherbase-secrets -o json` が一時的な API エラー、RBAC 不足、タイムアウト、kubeconfig 不整合などで失敗する。`if outputErr == nil` の外側で構わず `GenerateCredentials()` の新規乱数値を返す。
  3. `applyManifests` が `motherbase-secrets` を新しい `master-key` / `internal-secret` / `bootstrap-token` で apply する。
  4. あるいは取得は成功したが `data` の一部キーが欠落/破損 base64 の場合も、そのキーだけ黙って新規値にフォールバックする。
- 影響: 新 master key では既存 `secret_versions` を復号できず全シークレットが実質データ損失。internal secret 変更で S3 派生キー・workload bootstrap token・capability 検証が破綻し、bootstrap token も変わる。サーバー再起動/ロールアウト後に障害が顕在化するため原因が分かりにくい。
- 修正: `kubectl get secret` の「NotFound（初回）」とその他エラーを区別して fail-closed。Secret が存在する場合は全必須キーの base64/長さを検証し、不正ならエラーで中断。初回も Namespace/Secret の存在確認を分離し、既存 Secret を上書きしない。apply 時に `--dry-run`/get で事前確認できるならなお良い。
- 必要テスト: fake runner が `Output` で permission/network error を返す場合に `Run` が失敗し `kubectl apply` が呼ばれないこと、base64 破損時にエラーになること。

### C-4 [High] シークレットのバージョン採番と暗号化の分離による暗号文破損、`Delete` のロック欠落

- 箇所: `internal/secrets/secrets.go:239-270`（`Set`）、`:278-287`（`Delete` が `mu` を取らない）、`internal/store/secrets.go:28-75`（`AddSecretVersion` がトランザクション内で `MAX(version)+1`）
- 機構:
  - `Set` は `SecretVersions` で `nextVersion` を読み、そのバージョンを AAD にして暗号化し、その後 `AddSecretVersion` を呼ぶ。Store 側は独自に `maxVersion+1` を採番して INSERT する。
  - 採番が変わると `meta.ActiveVersion != nextVersion` を検知してエラーを返すが、**INSERT は既に commit 済み**。AAD が実際の version と一致しない暗号文が最新版として残る。
- 再現（スクラッチ実施済み）: 同じ DB を開いた 2 つの `*secrets.Store` で同一キーを同時に `Set`。高頻度で片方が `secrets: concurrent secret version update` を返し、もう片方は成功するが、直後の `Resolve` が `secrets: decryption failed: K` で永久に失敗する（version 1 に AAD version 2 の暗号文が保存される）。既存 version がある場合も同様に最新が壊れる。
  - 単一プロセスでも `Delete` は `s.mu` を取らないため、`Set` の `SecretVersions` 後〜`AddSecretVersion` の間に走ると、全バージョン削除→空に対する version 1 挿入（AAD は 2）や、commit 直後の削除で応答と最終状態が食い違う。`RotateKey` と `Delete` も同様に競合し、`ReplaceAllSecretCiphertexts` が `ErrNotFound` で全体ローテーションを中断する。
- 影響: シークレットが復号不能になり、OIDC client secret 解決失敗（ログイン不可）、isolate/pod bootstrap 500、鍵ローテーション失敗。データ損失。
- 修正: 採番・暗号化・INSERT・旧版削除を 1 つの排他トランザクションにまとめる（store API が `func(version uint32) (nonce, ciphertext []byte, err error)` を受け取り BEGIN IMMEDIATE 内で暗号化させる、またはバージョン確定後に暗号化して同一 tx で UPDATE）。`Set` 不一致時は挿入済み行を削除/再試行し、`Delete`/`RotateKey`/`List` も同じ `s.mu` で直列化。DB レベルでも `(name,version)` の原子的採番を保証する。
- 必要テスト: 2 インスタンス並行 Set（AAD 不変条件）、Set/Delete 並行、RotateKey/Delete 並行。

### C-5 [High/Medium] `WatchLogs` が broadcaster drop を無通知に欠落させる

- 箇所: `internal/logging/service.go:132-203`、`internal/logging/broadcaster.go:13-14, 88-101`、`internal/control/http.go:411-425`
- シナリオ:
  1. `WatchLogs` 開始時に Subscribe（バッファ 256、満杯時は**新しい**エントリを drop）→ backlog を store からページング再生。
  2. 再生中または live 中に高頻度ログ（runtime log batch は 1 リクエスト最大 1000 件）が publish され、クライアントが遅い/DB 再生が長いとチャネルが満杯になり drop が発生。
  3. サービスは `Broadcaster.Dropped()` も store の `lastSentID` 以降の再照会も行わず、live ループはバッファに残ったエントリを送って次へ進む。欠落 ID は永久に送られない。Dropped カウンタはグローバルでどのストリームが落としたかも不明。
  4. さらに backlog 再生終了と live 移行の境界では、最終 QueryLogs 後に INSERT されたエントリを live バッファに依存するため、上記 drop と組み合わさるとギャップが確実に残る。
- 影響: 監視・デバッグ用ライブストリームが静かにログを失い、欠落検知もできない。クライアントは重複排除用 ID の飛びを検知できるが、サーバーは復旧手段を提供しない。
- 修正: サブスクライバごとに「最後に配信した ID」と drop フラグ（または欠落開始 ID）を持たせ、drop 発生時/一定間隔で store を `AfterID=lastSentID` で再照会して追いつく。あるいはバッファあふれ時にストリームを明示的エラー/切断してクライアントに `after_id` 再購読させる。単なるグローバル drop カウンタでは不十分。
- 必要テスト: 再生中に 256+ 件 publish しても全 ID が順序通り届く、遅延クライアントでも欠落通知または再照会が行われる。

### C-6 [High/Medium] artifact-only push / rollback の ETag 不整合（再起動で値が変わる）

- 箇所: `internal/control/config_server.go:443-462`（`:447` が旧 revision、`:451` が `+1`、`:461` が保存値と異なる canonical ETag を返却）、`internal/control/control.go:517-520`（ロード時の正規化が新 `revision.Revision` で計算）
- 再現（スクラッチ実施済み）:
  - config push rev1 (etag=sha256(YAML)) → artifact-only push で rev2 を保存。レスポンス/GetConfig の etag は canonical の `3799...`。
  - Close → 同じ DataDir で `control.New` 再起動 → `GetConfig` の etag は `69ec...`（保存時の artifact 派生値のまま）に変わる。
  - 原因: 保存時は `artifactRevisionETag(canonicalETag, snap.revision.Revision=1, active)` を保存するが、再起動時は `artifactRevisionETag(canonicalETag, revision.Revision=2, active)` と比較するため正規化条件が一致しない。
  - rollback は revision を変えずに active だけ変えるため、保存済み artifact 派生 ETag の正規化条件がさらに崩れる。
- 影響: `GetConfig`/`PushConfig` の ETag が canonical YAML の sha256 というテスト/クライアント契約を再起動後に破り、クライアント/UI の変更検知・キャッシュ・同期が誤動作。fallback (`+1`) と通常 (`旧 revision`) で計算式も不一致。
- 修正: artifact-only でも保存する revision 番号を使って ETag を計算する（SaveConfig に採番を任せず tx 内で revision を確定するか、ETag を canonical/active signature から独立した別フィールドに分離）。再起動時の正規化は revision 番号・active 変更・rollback を跨いでも同じ規則で行えるよう、保存値を生成元と同じ入力から再計算できる設計にする。
- 必要テスト: artifact-only push → Close/Open → ETag 一致、rollback → Close/Open → ETag 一致、canonical へ戻す push の etag 一意性。

### C-7 [Medium/High] `PushConfig` の永続化・state 更新・snapshot 差替えが非原子的

- 箇所: `internal/control/config_server.go:443-498`（SaveConfig `:449`、`SetWorkloadActiveArtifact` ループ `:464-471`、authorizer/gateway update `:473-481`、`s.state.Store` `:485`、reconcile `:496`）
- シナリオ: SaveConfig が commit した後、workload ごとの active artifact state 更新中に ctx cancel/SQLite error が発生、または authorizer.Update/gateway.UpdateSecurity が失敗。関数は 500 を返すが、DB には新 config revision と一部 workload_states が残り、メモリ snapshot は旧 config/旧 active のまま。再起動すると新 config と中途半端な active が復元される。artifact-only push では同一 canonical YAML の revision が二重保存され、再試行時は旧 snapshot の revision 番号で ETag 計算され C-6 を悪化させる。
- 影響: 非原子なデプロイで DB と実行状態が分裂し、「失敗した push」が再起動後に有効化される。部分的な active artifact 切替でワークロード間の整合も崩れる。
- 修正: config_revisions の INSERT と全 workload_states の active 更新を単一 SQLite トランザクションにする store API を追加。検証・authorizer/gateway の事前コンパイルは既に probe で実施しているので、トランザクション commit 後に snapshot/authorizer/gateway を順に適用し、アプリ内状態更新は失敗しない順序にする（または rollback 可能な prepare 段階を設ける）。reconcile 失敗は status error として明示し、成功応答との整合を定義。
- 必要テスト: store 注入失敗や ctx cancel で SaveConfig/state が全ロールバックし、再起動後も旧状態であること。

### C-8 [Medium] TLS 設定変更が push で反映されない

- 箇所: `internal/control/control.go:448`（`srv.tls = tlsConfigFromSpec(...)` は `New` 時のみ）、`:586-609`（`TLSConfig` は固定 `srv.tls` を返す）、`internal/control/config_server.go:478-481` は gateway security のみ更新
- シナリオ: `mb push` で `gateway.tls.mode` を `off`→`acme`/`custom`/`off` に変更しても、`gateway.Serve` は起動時の TLS 設定で待受け続ける。`GetConfig` と差分は新設定を示す。
- 影響: 設定と実際の待受けが乖離。HTTPS を有効化したつもりが HTTP のまま、逆に TLS を無効化したつもりが旧証明書で配信継続、などのセキュリティ/運用事故。
- 修正: TLS 変更を含む push を `FailedPrecondition` で拒否し再起動を要求する、または gateway を再構成/再起動する仕組みを実装。少なくとも UI/CLI に再起動が必要と明示。
- 必要テスト: TLS を変更する push が拒否されるか実際に新しい TLSConfig で待受が更新されること。

---

## Medium

### C-9 [Medium] YAML merge key で presence が失われ既定値に巻き戻る

- 箇所: `internal/configspec/parse.go:96-108`（`mappingValue` は `<<` を展開しない）、`:146-245`（`markPresence` が全 presence 判定に使用）、`internal/configspec/canonical.go:182-194`（`rate_limit.enabled` 既定 true）
- 再現（スクラッチ実施済み）:
  ```yaml
  project: {name: app}
  auth:
    builtin:
      oidc: &off
        enabled: false
  gateway:
    rate_limit:
      <<: *off
  ```
  `Parse` は成功し、`spec.Gateway.RateLimit.Enabled == true`、canonical YAML も `enabled: true` になる。anchor の `{enabled: false}` は yaml.v3 が merge するが、`markPresence` の `mappingValue(rateNode, "enabled")` が `<<` を辿らず `enabledSet=false` のままなので既定値 true が適用される。
- 影響: 意図的に無効化した rate limit（他に passkey/oidc enabled と同名キーの anchor を流用した場合）が黙って有効化される。逆方向の merge で明示 false/0 が既定値に上書きされる一般クラス（`markVolumePresence` も同じ）。diff/canonical 出力もユーザー入力と異なる。
- 修正: `mappingValue`/presence 判定を YAML merge (`<<` scalar/alias/sequence) 対応にする、または presence を private bool ではなくポインタ/カスタム Unmarshal で直接記録する。anchor/alias の循環と merged 優先順位（explicit が merge を上書き）をテスト。
- 必要テスト: 上記 repro で `rate_limit.enabled == false`、複数 merge sequence、明示 override との優先順位。

### C-10 [Medium] configspec の検証穴（topic 参照/ACL、負の quantity、passkey origin、method 正規表現）

- 箇所:
  - topic trigger の存在確認なし: `internal/configspec/validate.go:424-428` は `t.Topic != ""` のみ。CRDT は `:430-437` で存在確認している。`topics.missing` を指定しても Parse 成功。
  - topic ACL 検証・強制なし: `validate.go:257-263` は topic 名のみ、`protocol`/`mesh` を grep しても `AllowPublishFrom`/`AllowSubscribeFrom` の消費箇所が存在しない（`internal/mesh/authorizer.go` は workload の topic binding だけで `topic:x` read/write を許可）。`allow_publish_from`/`allow_subscribe_from` に未知 workload/重複/不正名を書いても容認され、実際の認可には反映されない。
  - 負の quantity: `validate.go:53` の `quantityRE` は `+|-` を許容し、`:391-398` resources と `:607-609` volume size は正数確認なし。`memory: -1Gi` が Parse 成功（スクラッチ確認済み）。pod では k8s `ParseQuantity` が負値を返しそのまま Dependencies に渡り API 拒否、isolate では `control/http.go:216-221` が `Value() > 0` を満たさず既定 256Mi に黙ってフォールバック。
  - passkey origin/rp_id: `validate.go:125-141` は `validHTTPURL` のみで、`https://app.example.com/path` や query/userinfo、パス付き origin を許可；WebAuthn の origin は scheme://host[:port] のみ。`rp_id` は非空のみで DNS 形式/ドメイン整合を見ない。実行時 `webauthn.New` が拒否すると `CodeFailedPrecondition` になり、push 時は通る。
  - allow_requests_from method: `validate.go:571-575` は `requestMethodRE ^[A-Z*]+$` を許可するが、`mesh/authorizer.go:309-321, 338-350` は `*` 完全一致のみ Casbin の wildcard (`p.method == "*"`) として機能し、`POST*`・`**`・`P*ST` はリテラル扱いで決してマッチしない。設定は有効と表示されるが実際は権限ゼロ。
  - 付随: HTTP route overlap 判定は完全一致ルートのみ (`validate.go:308-323`)。`/api/*` と `/api/users` や `/api/*` と `/api*` は overlap として拒否されない。router は rank/prefix/名前順で決定的だが (`internal/control/routing.go:59-70, 85-117`)、`/api/*` と `/api*` は同 rank/prefix のためワークロード名辞書順で勝者が変わり、設定検証の意図（曖昧さ排除）と不整合。また `rate_limit.enabled=false` でも `requests_per_second>0`/`burst>=1` を要求する (`validate.go:207-212`) ため、明示 0 を置くと無効状態なのに拒否される。
- 影響: typo/未実装 ACL が黙って受け入れられ、権限制御の誤認を招く。負のリソース/不正 WebAuthn 設定は push 後に reconcile/passkey が失敗する。`mb diff`/schema は valid と表示。
- 修正: topic trigger の存在確認、topic ACL の参照/重複検証と authorizer への反映（未実装なら明示的に拒否）、resource/volume は `resource.ParseQuantity` と正値検証、passkey origin は `url.ParseRequestURI` の scheme/host/port 限定、method は `*` 単独または標準 HTTP token に限定（pattern wildcard を許すなら authorizer 側を正規表現対応）、route overlap を wildcard 含め判定。
- 必要テスト: 上記各入力の Parse 拒否、valid allow list が authorizer に反映されること。

### C-11 [Medium] `QueryLogs` の `before_id` ページングが最古側を返す

- 箇所: `internal/store/logs.go:114-121`（`newestFirst` は `AfterID==0 && BeforeID==0 && !FromOldest` のみ。`BeforeID>0` は `ORDER BY id ASC LIMIT ?`）、`proto/motherbase/v1/logs.proto:20-25`
- 再現（スクラッチ実施済み）: ログ 10 件（ID 1..10）で `QueryLogs{BeforeID: 8, Limit: 2}` → 返るのは `[1 2]`。直前 2 件 `[6 7]` にならない。
- 影響: Web UI/API のログ逆ページングで、`before_id` を渡しても先頭付近しか取得できず中間・直近ページを取り出せない。件数が Limit を超えると `before_id` 以前の最新エントリが欠落する。テストは全件が limit 未満の windowed のみで検出できていない。
- 修正: `BeforeID > 0 && AfterID == 0 && !FromOldest` の場合は `ORDER BY id DESC LIMIT ?` で取得後に反転して ascending を維持（あるいは明確な `NewestFirst/Before` 仕様を追加）。`AfterID` と `BeforeID` 両方指定時の意味も明文化。
- 必要テスト: 10 件で before_id=8, limit=2 → [6,7]、limit=3 → [5,6,7]、境界。

### C-12 [Medium] `artifact` パス変更時に旧 active artifact を黙って維持

- 箇所: `internal/control/config_server.go:390-418`（`artifactUpdates` に無い workload は `snap.active[name]` をそのまま保守。`workload.Artifact` の値は比較していない）、`internal/control/http.go:226, 309`（bootstrap は store の filename/digest を返す）、`internal/control/workload_service.go` の artifact metadata
- シナリオ: YAML の `workloads.api.artifact` を `dist/old.js` → `dist/new.js` に変更し、`artifact_digests` を付けずに `mb push --no-artifacts` または API で PushConfig。`specChanged=true` で revision は進み、diff/status の `artifact_path` は `dist/new.js` を表示するが、active digest は旧内容のままなので isolate/pod は旧バイトを実行し続ける。
- 影響: 設定と実体の乖離、リリース誤認。新しいパスへ移動しただけで新ビルドが反映されたと信じられる。
- 修正: spec 変更時、`artifact` パス（またはビルド識別情報）が変わった workload は必ず新しい digest 指定を要求、未指定なら `missing_artifact` にする。あるいは active artifact に紐づく artifact source を永続化して比較する。
- 必要テスト: artifact path だけ変更した push（digests なし）で missing_artifact または拒否、未変更 workload は既存 active 維持。

### C-13 [Medium] `DiffConfig` が transition 検証をしない

- 箇所: `internal/control/config_server.go:263-286`（Parse/Validate/Diff のみ）、`:363-365`（Push で `ValidateTransition`）
- 再現（スクラッチ実施済み）: 保護 DB (`deletion_protection: true`) を含む設定を push 後、保護 DB を削除した YAML を DiffConfig に送ると `Valid: true, Errors: []` を返す。同じ YAML の PushConfig は `FailedPrecondition: cannot remove a database with deletion protection enabled`。`mb diff`/`mb push --dry-run` は valid 表示・終了コード 0。
- 影響: 破壊的変更を dry-run で安全と誤認。DiffConfig は authorizer/gateway probe も実行しないため、Push で落ちる設定を valid と表示し得る。
- 修正: DiffConfig でも `ValidateTransition(current, newSpec, false)` を実行し、errors に含める（または transition warning を返す）。mesh authorizer/gateway security validator の probe も共有する。
- 必要テスト: 保護 DB 削除/保護解除 diff が invalid または transition error を返す、force を別リクエストで表現できるなら確認。

### C-14 [Medium] Pod のシークレットローテーションが refresh で届かない

- 箇所: `internal/control/http.go:319-353`（`handlePodRefresh` は capability token のみ返す）、`internal/runtime/protocol/protocol.go:64-76`、`internal/runtime/pod/run.go:85-105, 523-555`（bootstrap 時の Secrets のみ env に反映）、`internal/control/services.go:51-70`（SetSecret は config revision も reconcile も更新しない）
- シナリオ: 稼働中 `go-pod`/`js-pod` の secret を `mb secret set` で更新（または previous 世代へローテーション）。isolate は毎リクエスト `handleIsolateRuntimeConfig` で最新 secrets を取得するが、pod wrapper は起動時 bootstrap の env のまま。refresh は capability token だけを更新し、pod も再起動されない。
- 影響: ドキュメントの「2 世代同時有効による無停止ローテーション」が pod 実行層で成立しない。古い秘密情報がプロセス寿命まで使用継続され、ローテーション後の旧世代失効方針と矛盾。
- 修正: refresh レスポンスに最新 Secrets/ArtifactDigest を含め、pod wrapper が差分検知で子プロセスを graceful restart/drain する、または Secret 変更を契機に該当 workload を reconcile/rollout する。少なくとも「pod は再起動必須」と仕様/UI に明示。
- 必要テスト: pod bootstrap 後に secret 更新 → refresh 後（または再起動後）に新しい env が子プロセスに渡る。

### C-15 [Medium] isolate の egress 契約が allowlist を表現できない / 空 allowlist が allow 扱い

- 箇所: `internal/runtime/protocol/protocol.go:36-53`（`AllowEgress bool` のみ）、`internal/control/http.go:236`（`AllowEgress: !workload.Egress.IsDeny()`）、`internal/configspec/validate.go:359-374`（空 allowlist を許可）、`internal/runtime/isolate` は `AllowEgress` を消費していない（grep で参照は protocol/control のみ）
- シナリオ: `egress: ["api.openai.com"]` の workload に対し isolate config は `allow_egress:true` を返す。ホスト一覧は運ばれないため、isolate runner が egress を実装しても全許可になる。`egress: []` は `Mode=allowlist, Allowed=[]` で `IsDeny()` false なので同様に true。pod 側 k8s は allowlist でも TCP/443 固定 (`runtime/k8s/render.go:634-655`) なので非 443 の CIDR 宛通信は許可されない。
- 影響: spec/architecture の「Egress をトグル／許可ドメイン指定で制御」と実装契約が不一致。将来/別実装で allowlist が全許可に化ける危険。
- 修正: `IsDeny()`/normalize で空 allowlist を deny と同一視（または validation で拒否）、protocol に `egress_mode` と `allowed_hosts` を追加して runner 側で強制、k8s render はプロトコル/ポート指定 or 443 限定であることを仕様に明記。
- 必要テスト: allowlist/空 allowlist/deny/allow の config JSON と runtime 強制。

### C-16 [Medium] `ForRuntime` の `X` / `X_PREVIOUS` 衝突で誤値を注入

- 箇所: `internal/secrets/secrets.go:338-351`（`resolved[name] = current; resolved[name+"_PREVIOUS"] = previous` を順に上書き）、`internal/configspec/validate.go:376-389`（secret 名の重複は同一名のみ検査）
- 再現（スクラッチ実施済み）: `API_KEY` を2回 set（current=prev-A, previous=current-A）、別シークレット `API_KEY_PREVIOUS` を set（current-B）。workload の `secrets: [API_KEY, API_KEY_PREVIOUS]` で `ForRuntime` を呼ぶと `map[API_KEY:prev-A API_KEY_PREVIOUS:current-B]` となり、API_KEY の previous は消え、API_KEY_PREVIOUS の current は注入される（順序を逆にすると API_KEY_PREVIOUS の秘密自体が無視される）。
- 影響: 設定は valid なのに意図しない/欠落した秘密情報が env に注入され、認証失敗や誤設定の原因になる。ローテーション要件を満たせない。
- 修正: `names` 内で `name+"_PREVIOUS"` と既存 name の衝突を検出して ErrInvalidSecret（validation でも禁止）、または予約 suffix を別名前空間/明示エラー化。重複名も除去/エラー化。
- 必要テスト: collision 設定が validation/ForRuntime で拒否されること。

### C-17 [Medium] CLI `mb push` の既定が競合検査スキップ、Web UI/CLI 共存時の上書きを検知できない

- 箇所: `internal/cli/cli.go:68-69, 444-450`（`BaseRevision int64` デフォルト 0 を常に送信）、`internal/control/config_server.go:360-362`（0 はチェックせず、`!msg.Force` でも素通り）、`proto/motherbase/v1/config.proto:22-23`（0 skips check）、`README.md:16`（衝突なく共存）
- シナリオ: CLI が `pull` 後、Web UI または別 CLI が設定を push（revision が進む）。ユーザーが `mb push` を通常実行すると BaseRevision=0 のためサーバーは最新 revision に無検査で適用する。`mb pull` は revision をローカルに保存/表示せず、push は自動で base を設定しないため、楽観的並行制御は `--base-revision` を手動指定した場合のみ有効。
- 影響: 同時編集の silent last-writer-wins。設定同期の競合防止が既定で無効。
- 修正: `mb push` 開始時に `GetConfig` で現在 revision を取得して既定 base_revision に設定（`--force` で明示上書き）、または pull 時に revision をローカル metadata に保存。少なくとも既定を 0 にしない。
- 必要テスト: CLI push が競合時に Aborted になり、`--force` でのみ上書きできること。

### C-18 [Medium] bootstrap token の平文 INFO ログ出力

- 箇所: `internal/app/control.go:209-211`（`logger.Info("bootstrap token loaded from file", "token", opts.BootstrapToken, "path", ...)`）
- シナリオ: 環境変数未指定で control を起動すると `bootstrap-token` ファイルから読み込み、起動ごとに INFO ログへ実トークン値を出力。stderr がログ集約/CI/デバッグログに残る。内部シークレットは値を出さずパスのみ (`:206-208`) なので redaction 方針と矛盾。
- 影響: 初期管理者作成用の資格情報が平文漏洩。ログ閲覧権限しかない者から admin 取得可能。
- 修正: 値をログに出さずパスのみ/マスク（例: 先頭数文字+`...`）にする。既存テスト `TestLoggerTeesConsoleAndStore` 同様、ログ出力にトークン文字列が含まれないことをテスト。
- 必要テスト: ログバッファに `opts.BootstrapToken` が含まれない。

### C-19 [Medium] `store.Open("file:...")` が WAL / immediate txlock / 0600 保護をスキップ

- 箇所: `internal/store/store.go:65-98`（`if strings.HasPrefix(path, "file:") { return path, nil }` が `:69-71`）
- 再現（スクラッチでドライバに直接確認）: `file:/tmp/...` DSN では `PRAGMA journal_mode=delete`、`_txlock` なし（`:memory:`/通常パスは `wal` + `immediate`）、`MkdirAll`/`Chmod 0600` も実施されない（親ディレクトリ無ければ開けない、umask 依存のファイル mode）。ドライバ既定で foreign_keys=1 と busy_timeout=60000 は効くが、通常パスとは挙動が異なる。
- 影響: `file:` URI を渡した場合、WAL でないため reader/writer ブロッキングや `SQLITE_BUSY`、デフォルト deferred transaction による upgrade 競合が起きる。db ファイルが 0644 等で作成される可能性。`Set`/rotation の並行性にも悪影響。
- 修正: `file:` DSN でも URL を parse して PRAGMA (`journal_mode(WAL)`, `foreign_keys(1)`, `busy_timeout(10000)`) と `_txlock=immediate` を付与し、パス部分を取り出してディレクトリ/ファイル権限を保護（または `file:` をサポート外として明示エラー）。`?mode=ro` 等の意図的 DSN は尊重しつつ上書きを明確に。
- 必要テスト: `file:` DSN の journal_mode=wal、txlock、ファイル mode 0600、並行書き込み。

### C-20 [Medium/Low] セッション清掃未実施と `last_used_at` 逆行競合

- セッション: `internal/store/sessions.go:58-62` に `DeleteExpiredSessions` があるが、プロダクションコードからの呼び出しが存在しない（grep で store テストのみ）。期限切れは `UserBySessionTokenHash` (`:42-44`) で再提示された時だけ削除され、その DELETE もリクエスト ctx キャンセル時は無視される。放置された期限切れセッションが users 削除まで無制限に蓄積。
  - 修正: 起動時/日次 janitor（またはログイン時にバッチ削除）から `DeleteExpiredSessions` を呼ぶ。`user_id` 削除時は FK cascade で消えるが、通常ユーザーは削除 API がないため蓄積する。テスト追加。
- トークン last_used: `internal/store/tokens.go:84-98` は無条件 `SET last_used_at = ?`、`internal/auth/service.go:522` は更新エラーを無視。並行リクエストで古い `now` の UPDATE が新しい UPDATE の後に実行されると `last_used_at` が過去へ逆行する。`UPDATE ... SET last_used_at = CASE WHEN last_used_at IS NULL OR last_used_at < ? THEN ? ELSE last_used_at END` で単調化しテスト。

### C-21 [Low/Medium] その他の境界・耐久性・検証

1. **秘密/マスターキーファイルの作成途中レース** (`internal/secrets/secrets.go:104-118`, `internal/app/control.go:311-331`)：O_EXCL で作成直後、書き込み前/途中のファイルを別プロセスが読むと空/部分内容を ParseKey が失敗させ、起動が恒久失敗。クラッシュで空ファイルが残ると次回も同様。一時ファイルへ書いて fsync+rename、または読み込み時に空/部分ファイルを待機・再生成（ロック付き）。既存 `master.key` が空でも例外を返し続ける。
2. **ログ/属性の UTF-8 切断と NaN/Inf によるレコード消失**：`internal/control/http.go:403-406` の `message[:maxRuntimeLogMessage]`、`internal/control/config_server.go:188-193` の `truncateMessage` はバイト境界切断で不正 UTF-8 を作り、protobuf 文字列の marshaling 失敗や表示崩れの原因になる。`internal/logging/handler.go:103-106, 213-246` は `slog.Float64("x", math.NaN())` 等で `json.Marshal` が失敗しレコード全体を保存/配信しない。ルーン境界切断と非有限浮動小数点の文字列化/`null` 化を行う。テスト追加。
3. **hostmonitor の unchecked overflow / 範囲外変換** (`internal/hostmonitor/collector.go:203-210, 304-308, 319-327`)：`readCPUStat` の `total += value`、`readDisk` の `blocks*blockSize`、`readUptime` の `uint64(value)`（`value` は MaxUint64 超も許容）が未検査。fake proc/statfs の極端値で wrap/saturating され CPU% や uptime が誤値になる。`math/bits` や上限チェック、`value > float64(math.MaxUint64)` 拒否。テスト追加。
4. **store `mapError` が FOREIGN KEY 制約を変換しない** (`internal/store/store.go:214-229`)：`CreateSession`/`SavePasskeyCredential` 等で存在しない user_id を渡すと生の `sqlite3: constraint failed` が返る（スクラッチ確認）。`CONSTRAINT_FOREIGNKEY` を `ErrInvalid`/`ErrNotFound` に変換し 500 漏れを防ぐ。
5. **migration が非トランザクション/バージョン管理なし** (`internal/store/store.go:113-202`)：途中失敗で部分テーブル、将来の `CREATE TABLE IF NOT EXISTS` では既存 DB に列追加されない。初期 migration を tx で実行し `schema_version`（`PRAGMA user_version`）で段階適用する。
6. **`LoadOrCreateMasterKey`/`loadOrCreateSecretFile` の権限 fallback**：既存ファイルが読めない場合に chmod 失敗で停止するのは良いが、`dataDir` が既存で 0700 に chmod できない fallback（`control.go:139-165`）は他者書込可能ディレクトリでもファイル 0600 で作成するが、SQLite WAL/SHM ファイルの権限は 0600 にならない場合がある。WAL ディレクトリ全体が 0700 でない環境での権限確認を追加。
7. **artifacts rollback のファイル存在未確認/upload の孤立ファイル** (`internal/artifacts/artifacts.go:207-253, 108-125`)：metadata があっても実ファイルが削除されていると Rollback/Push activation は成功し status は deployed/pending のまま。runtime で初めて失敗。Rollback/activation 時に `os.Stat` 検証、または status を missing_artifact/error に。upload で `RegisterArtifact` 失敗時は書き込んだファイルを清理。filename は基本検査のみで改行/制御文字/超長名を許し、mediaType も未検証なので API validation を強化。
8. **CLI pull の耐久性/実行時副作用** (`internal/cli/format.go:53-81`)：atomic rename はあるが temp の fsync と directory fsync がなく停電でデータ消失の可能性。既存ファイルの mode を常に 0644 に上書きする。`runPush` は artifact upload を `PushConfig` の前に実行するため、base_revision conflict/protected transition/サーバー検証失敗でも artifact generation とファイルが消費される（副作用を戻せない）。可能なら先に設定検証/base check してから upload、または失敗時 cleanup API。
9. **app flag/env 優先順位の違反** (`internal/app/control.go:94-97, 464-474`, `internal/app/pod.go:88-97`)：env の bool/duration/int を flag 登録時のデフォルト値として先に parse するため、`MOTHERBASE_SECURE_COOKIES=garbage --secure-cookies=false` や `MOTHERBASE_SHUTDOWN_TIMEOUT=bad --shutdown-timeout=5s` が「フラグ優先」のはずなのにエラーになる。env は flag 未指定時のみ parse。テスト。
10. **YAML の scalar 型強制がない** (`internal/configspec/parse.go:39-44`)：yaml.v3 は `project.name: 123` を string `"123"` として受理、`artifact: 123` も受理（スクラッチ確認）。一方 `pitr: "false"`/`replicas: "2"` は拒否。strict な型契約としては数値/真偽の string 暗黙変換を拒否するカスタム decode または仕様明記。
11. **`SetupAdmin` が perimeter mode でも受理** (`internal/auth/service.go:338-345` は `SetupRequired = mode=="builtin" && count==0`、`:353-402` は mode を一切見ない)：perimeter モードで UI は setup 不要と表示するが bootstrap token を知る者は POST で builtin admin を作成可能（後で builtin mode に切替えても残る）。mode に応じて拒否するか、GetAuthStatus と挙動を統一。
12. **OIDC/passkey の state/challenge マップ無期限活動時メモリ増** (`internal/auth/oidc.go:99-124, 174-188`、`internal/auth/passkey.go:86-124`)：期限切れ purge は新しい LoginURL/Begin/consume が来た時のみ。未認証で LoginURL/PasskeyLoginBegin を連打すると 10 分/5 分 TTL 内に上限なく map に蓄積（OIDC は毎回 discovery 外部呼び出しも）。サイズ上限/単一フロー数制限/background janitor、LoginURL の discovery キャッシュ・レート制限を。
13. **Perimeter Tailscale の XFF が左端採用** (`internal/auth/perimeter.go:85-95`)：trusted proxy が XFF を追記する構成ではクライアントが `X-Forwarded-For: 100.64.0.5` を送ることで左端が信頼 CIDR になり得る（既存テスト `perimeter_test.go:245-250` は左端仕様を固定）。trusted proxy の右からの剥がし/明示的な上書き前提の検証、または `Forwarded` 仕様に沿った評価へ。
14. **`artifact_digests` と CLI の `--no-artifacts` / `mb push` dry-run**：dry-run は collectArtifacts を実行しないのでローカル artifact 欠落を検知しない（`cli.go:416-425`）。`mb pull -o` は親ディレクトリを作らない（CreateTemp 失敗）、symlink 出力先は symlink を置換する。低。
15. **Control `ListWorkloads`/`GetWorkload` の observe 更新と push/rollback の競合** (`internal/control/config_server.go:690-738, 469-490, 865-905`)：observe が旧 snapshot を掴んだまま Upsert すると、Push/Rollback の途中で active_digest を旧値に上書きし得る（最終的に reconcile が直すが、途中失敗時は残る）。`currentState()!=snap` チェックは snapshot 差替え前の窓を塞がない。observe の read-modify-write を CAS/既存 active と一致時のみ更新するか、configMu と連携。
16. **Control 初期 reconcile 失敗を握りつぶす** (`internal/control/control.go:450-452`)：`New` はエラーをログのみで成功返却。DB の既存 workload_states が古い状態のまま `/readyz` は 200、`ListWorkloads` は store の古い状態を返す可能性（次回の push/rollback まで）。起動時 reconcile 失敗を status=error として保存するか readyz に反映する。
17. **Pod/isolate の artifact 実体欠落を status deployed と表示** (`internal/control/config_server.go:545-575`、`artifact` 存在確認は metadata のみ `control.go:529-557`、`http.go:181-199, 270-284`)：metadata があるだけで isolate は `deployed`、pod は reconcile の結果次第。ファイル削除/不完全 restore 時に runtime だけ失敗。activation 時にファイル存在/size/digest を検証し status へ反映。
18. **`setupAdmin` の並行マルチインスタンス** (`internal/auth/service.go:61, 358-366`)：`setupMu` はプロセス内のみ、`CountUsers`→`CreateUser` が DB トランザクション/制約で「最初の 1 人」を保証しない。同一プロセスでは直列化されるが、2 制御プロセスでは異なる username の admin が同時作成可能。単一ノード前提でも DB 制約/初期化行または `BEGIN IMMEDIATE` で不変条件を強制。
19. **`hostmonitor` / store の日時/一貫性**：`Store.AppendLog` は非空 timestamp を検証/正規化せず任意文字列保存（`store/logs.go:45-55`）。runtime logs はクライアント供給 timestamp をそのまま保存（`control/http.go:395-397`）。不正時刻や未来/過去時刻がソート/表示を乱す。RFC3339Nano 検証・UTC 正規化、不正は now へフォールバック。

---

## 既存テストで確認した良好点（不具合ではないもの）

- `Parse` の重複キー検出（flow mapping/sequence 含む）、未知フィールド拒否、複数 YAML document 拒否、anchor/alias の循環ガード、egress の scalar/sequence/null/JSON 拒否は既存テストと追加検証で意図通り。
- `Canonicalize` の明示 false/0・空 slice の roundtrip、egress の dedupe+sort、不快な差分の map キーソートは動作。
- `secrets.RotateKey` は全 version を新鍵で再暗号化して単一 tx で置換し、失敗時は ring を更新しない（ただし C-4 の `Delete` 競合は残る）。AAD は name+version に束縛。
- `artifacts.Upload` の同一 digest idempotency、世代採番、パストラバーサル検証、atomic rename、`EnsureValidRelativePath` はテスト済み。`Rollback` の「0 は active より下の最新世代」は実装/テスト整合（ただし explicit target のファイル存在未確認は上記）。
- `logging.Broadcaster` のロック下非ブロッキング送信・購読解除の once・Close 後 subscription は競合テスト済み。`Handler` の WithAttrs/WithGroup の順序・非破壊・source/workload 抽出はテスト済み（NaN/UTF-8 例外は上記）。
- `hostmonitor` の CPU delta（iowait を idle 扱い）、meminfo kB overflow clamp、同時 Sample の mutex 直列化、fake proc エラーはテスト済み（未検査 overflow は上記）。
- Auth: PasswordLogin の未知ユーザー/誤パスワード同エラー + dummy hash、セッション期限切れ拒否、API token prefix/hash/revoke、bearer/cookie/perimeter 優先順位、Cloudflare 不正時 Tailscale 非フォールバック、Passkey challenge 単回消費/期限/署名検証はテスト済み。
- Control: protected DB transition 拒否、no-op push の revision 不変、rollback の active 状態、runtime log batch 認証/サイズ、isolate/pod bootstrap の token/secret 検証、artifact digest パス検証はテスト済み。
- Install: manifest の Namespace/ServiceAccount/Role/Secret/PVC/Deployment/Service 構造、image import skip、k3s/k3d フロー、既存 credentials reuse の正常系はテスト済み（エラー時 fallback が上記 C-3）。

## テスト不足の観点

- OIDC identity の subject/email 衝突・空 email・role 変更・CSRF Cookie 束縛。
- secrets の複数 Store 並行 Set / Set-Delete / Rotate-Delete。
- PushConfig の SaveConfig 途中失敗、artifact-only ETag の再起動/rollback 一致性、TLS 変更 push、artifact path 変更 push。
- WatchLogs のバックログ再生中/遅延クライアントの drop ギャップ、ListLogs の before_id 逆ページング。
- YAML merge anchor/alias と presence/default、負の quantity・topic 参照/ACL・passkey origin・method wildcard の検証。
- ForRuntime の `*_PREVIOUS` 名前衝突、期限切れセッション清掃、last_used 並行逆行、store `file:` DSN の pragma/権限。
- Installer の kubectl 取得失敗/破損 Secret fallback、app flag/env の不正 env override、bootstrap token ログ非漏洩。
