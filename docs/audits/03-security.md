# MotherBase セキュリティ監査レポート（03: End-to-End Security）

## 0. 監査メタデータ

- 対象リポジトリ: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 時点: 2026-12-20、作業ツリーは既存の未コミット変更あり（本監査では一切変更・コミットしていない）
- 形態: 読み取り専用の脅威モデリング + ソースコードレビュー（既存テストには依存しない）
- 参照した Skill: `.agents/skills/security-audit/SKILL.md`、`ATTACK-CLASSES.md`、`WEB-PROTOCOL-AND-AUTH.md`、`CLOUD-AND-DEPLOYMENT.md`、`RESOURCE-EXHAUSTION-AND-AVAILABILITY.md`
- 脅威モデルファイル・既存監査ベースライン: なし（`.security-audit/`、`THREAT-MODEL.md` は不在）。監査前提の攻撃者:
  1. インターネット/ローカルネットワークからゲートウェイに到達できる未認証者
  2. `viewer` / `operator` 権限を持つ認証済み人間
  3. 境界内ワークロード（go-pod / js-pod / js-isolate / wasm-isolate / oci-pod）上でコード実行を得た攻撃者
  4. 同一クラスタ内の別 Pod / 別名前空間のノード
- 実行制約: リポジトリへの書き込みなし、k3d/k3s/インストール実行なし、コンテナ変更なし。唯一の実行は `/tmp/opencode/audit-security-sqlite` に作成した SQLite authorizer の局限フィクスチャ（`GOTOOLCHAIN=local GOPROXY=off /home/taikun/.local/share/mise/installs/go/1.27.5/bin/go run .`）のみ。ネットワーク依存チェック（OSV 等）は未実施（オフライン制約）。

## 1. エグゼクティブサマリ

| 深刻度 | 件数 | 要約 |
|---|---:|---|
| Critical | 1 | OIDC のユーザー紐付けが username/email だけで、subject/issuer を保存せず、既存 admin へ乗っ取り可能 |
| High | 8 | 全ワークロードが control のデータ PVC 全体を読める / ワークロードと管理 UI が同一 origin で stored XSS / S3 の任意 Content-Type 保存による同一 origin XSS / Connect 無制限 body + gzip bomb / rate-limit の Bearer 偽装回避 + Argon2 増幅 / S3 認証前の 512MB メモリ読み込み / operator の config 書き込みによる admin 昇格 / Tailscale perimeter のヘッダー・XFF 偽装 |
| Medium | 13 | SQLite・KV・ログの無制限 DoS、pod wrapper ガード回避、isolate の stale secret プロセス、isolate-runner の未認証エンドポイント + NetworkPolicy 欠落、perimeter mode の builtin 認証残存・perimeter 全員 admin、OIDC login CSRF、bootstrap token のログ出力、平文 HTTP/Secure 属性なし、内部 invoke の dot-segment 認可ずれ、DNS トンネルによる egress 迂回 |
| Low | 5 | コンテナ/K8s ハードニングと RBAC 過剰、供給網（タグ・curl|sh・α依存・ライセンス）、エラー/内部パス漏洩・no-store 欠落、容量トークンのリプレイ・鍵再利用、パスワード/セッション/API トークンなどで確認できた良好な実装の補足 |

最も重大なのは F-01（OIDC 乗っ取り）と F-02（ワークロードからの PVC 経由フルデータアクセス）である。F-02 は「ゼロトラストに binding で分離されたデータ」という設計前提を、Kubernetes の共有 PVC マウントが丸ごと破壊している。F-03/F-04 は同一 origin で管理 API とワークロード/S3 コンテンツを配信しているため、ワークロードや presigned アップロード経由の XSS が管理セッション権限に直結する。

---

## 2. 確認済み所見（Confirmed）

### F-01 [Critical] OIDC のアカウント乗っ取り — subject/issuer 未保存、username/email だけで既存 admin に結合

- 根拠:
  - `internal/store/store.go:122-129`: `users` テーブルは `id, username, email, password_hash, role, created_at` のみで、OIDC の `issuer`/`subject` 保存列が存在しない。
  - `internal/auth/oidc.go:333-359`: `provisionOIDCUser` は候補 username を既存ユーザー検索し、`if email == "" || existing.Email == "" || strings.EqualFold(existing.Email, email) { return existing, nil }` で既存ユーザーをそのまま返す（subject 一致を確認しない）。
  - `internal/auth/service.go:385`: `SetupAdmin` は管理者を `CreateUser(ctx, username, "", hash, principal.RoleAdmin)` で作成するため、初期 admin の `Email` は常に空。
  - `internal/auth/oidc.go:264-288`: `email_verified` は「email が空でない場合」のみ検証し、空 email は検証を素通り。`allowed_emails` が空の場合、任意の IdP ユーザーに `viewer` が付与され、既存ユーザーに一致した場合は既存ロール（admin を含む）がそのまま使われる。`allowed_emails` に一致すると `role = principal.RoleAdmin`。
- 攻撃経路:
  1. 管理者が `auth.builtin.oidc.enabled: true` を設定（`allowed_emails` 未設定もしくは一般的な運用）。
  2. 攻撃者は IdP 側で `preferred_username: "admin"`（または email のローカル部が既存 admin のユーザー名）を設定したアカウントでログイン。email claim を空にしても、`existing.Email == ""` により既存 admin に一致。
  3. `/auth/oidc/callback` は既存 admin の user.ID で `createSession` を発行し、`Set-Cookie` する（`oidc.go:299-306`）。
  4. 攻撃者は admin セッションで `CreateAPIToken(role=ADMIN)` を発行可能。
- 影響: 任意の IdP 利用者が既存 admin アカウントを乗っ取り、全権限（API トークン作成、passkey 登録、DB 削除、secrets 書き換え、config 書き換え）を得る。username が IdP で固定されている場合でも、`email` が空の既存アカウントへの一致、または別 IdP への email 再割り当てで乗っ取り可能。
- 修正:
  - `users` に `auth_issuer` / `auth_subject`（unique）を保存し、OIDC ログインは常に `(issuer, subject)` でユーザーを引く。既存の builtin/別 issuer ユーザーと username/email 一致で自動リンクしない。
  - email を認証に使う場合も `email_verified` を必須（email 空を拒否）とし、共有 email でのアカウント統合を禁止。
  - `allowed_emails` を「アクセス許可」と「admin 昇格」に兼用せず、明示的な role マッピングを設定する。
- テスト: 初期 admin (`email=""`) 作成後に OIDC で `preferred_username=admin`, `email` 空 / 攻撃者 email のトークンを処理し、新規ユーザー作成もしくは拒否となり admin セッションが発行されないこと。同じ `email` でも `sub` が異なる場合は拒否すること。

### F-02 [High] 全ワークロードが control の共有データ PVC 全体（control.db、全 SQLite DB、S3 オブジェクト、全身成果物、ログ、secret 暗号文）を読める

- 根拠:
  - `internal/runtime/k8s/render.go:470-483`: すべての go-pod/js-pod/oci-pod に `motherbase-data` PVC を `ReadOnly: true` で `/var/lib/motherbase` にマウントしている。
  - `internal/runtime/k8s/render.go:311-325,420-431`: コンテナは `runAsUser: 1000`（wrapper）で実行される。control も `runAsUser: 1000`（`deploy/k8s/base.yaml:204-218`、`internal/install/manifest.go:245-260`）。
  - `internal/control/control.go:277,311,395-410`: `control.db`、`artifacts`、`s3`、`databases` がすべて同一 `DataDir` 配下に作成される。
  - `internal/store/store.go:80-89`: `control.db` は 0600、`sqlitedb.go:66-68,181-190`: `databases/*.db` は 0750/0640、`s3/s3.go:77-85`: S3 ディレクトリは 0750、`artifacts/artifacts.go:38-49`: artifacts は 0750。所有者はすべて uid 1000。
  - `internal/runtime/k8s/render.go:378-389`: 各ワークロード用 bootstrap token Secret も同 namespace に作成されるが、本件は PVC の方が直接的。
- 攻撃経路:
  1. 任意の go-pod/js-pod ワークロード（または compromised な OCI イメージ）としてコード実行を得る。binding は一切不要。
  2. `/var/lib/motherbase/control.db` を直接読み、管理者の Argon2 ハッシュ、全ユーザー/セッション/API トークンハッシュ、`logs` テーブル、secret 暗号文（`secret_versions`）を取得。
  3. `/var/lib/motherbase/databases/<other>.db` を読み、binding を与えられていない他ワークロードの SQLite データを取得。
  4. `/var/lib/motherbase/artifacts/...`、`/var/lib/motherbase/s3/...` から他ワークロードの成果物・S3 オブジェクト・メタデータを取得。
- 影響: binding で分離されるべきデータストア間の完全な越境読み取り。管理者パスワードハッシュのオフラインクラック、全ログ/設定/他テナントデータの漏洩。secret の平文は master key が PVC 上にない k8s 生成 manifest（`MOTHERBASE_MASTER_KEY` を env 注入）では直接解読できないが、暗号文とユーザー情報は取得可能（env を使わないローカル構成では `master.key` 自体が同 DataDir に 0600 で存在し、同一 uid のワークロードが読める）。
- 修正:
  - ワークロードには「そのワークロードの成果物ファイルだけ」を `subPath` で個別マウントするか、artifact 配信専用の read-only ボリューム/PVC を分離する。`/var/lib/motherbase` 全体を渡さない。
  - control.db、databases、s3、logs は別 PVC / 別 uid / 別 fsGroup に分離し、ワークロードの uid からアクセス不能にする（例: control を uid 1000、workload を uid 2000 以上 + 0700）。
  - 理想は control データを PVC ではなく永続ボリュームのサブディレクトリ権限分離 + 必要最小限の projected file にする。
- テスト: レンダリングされた Deployment に `motherbase-data` 全体マウントが存在しないこと。ローカル fixture Pod で他 DB ファイルの open が EACCES になること。

### F-03 [High] ワークロードと管理 UI/API が同一 origin — ワークロード応答による stored XSS で管理者セッションを奪取可能

- 根拠:
  - `internal/gateway/gateway.go:213-220,244-262`: ルートは Host を区別せずパスベースで `routeProvider.MatchRoute` され、外部ワークロードへリバースプロキシされる。control API/UI と同じ `:8080` リスナー・同じ Host で配信される。
  - `internal/control/routing.go:120-145,147-183`: `MatchRoute` は第1引数（host）を無視し、workload の `TargetURL` へ転送。`Visibility: public/protected` は認証の有無だけで、配信 origin は同一。
  - `internal/gateway/proxy.go:51-62,88-96,110-115`: リクエストの `Authorization/Cookie/x-motherbase-*` は除去するが、レスポンスの `Content-Type`・本文・`Set-Cookie` 等はそのまま返す（`gatewayResponseHeaders` のみ除去）。CSP はデフォルト未設定（`internal/configspec/canonical.go:169-200`、`gateway/security.go:164-181`）。
  - `internal/auth/service.go:191-207`: `mb_session` は `Path=/; HttpOnly; SameSite=Lax`。同一 origin の `fetch()` には自動送信される（SameSite は same-site の同一 origin リクエストを止めない）。
- 攻撃経路:
  1. public ワークロード（または XSS を持つ正規ワークロード）の応答に `Content-Type: text/html` とスクリプトを混入させる。例えば `fetch('/motherbase.v1.ConfigService/PushConfig', {method:'POST', credentials:'same-origin', headers:{'Content-Type':'application/json'}, body: ...})`。
  2. 管理者がそのワークロード URL を閲覧すると、ブラウザは同一 origin として扱い、管理者の `mb_session` Cookie を付けて管理 API を呼ぶ。CSRF トークンは存在せず、SameSite=Lax でも同一 origin なので防げない。
  3. 応答から `Set-Cookie` も設定可能なため、セッション固定や任意 Cookie 注入も可能。
- 影響: ワークロード経由の stored XSS / same-origin script execution により、管理者のセッションで任意の管理操作（API トークン発行、secrets 変更、config 書き換え、DB 削除）が実行される。
- 修正:
  - ワークロード配信を管理 UI/API と別 origin（専用ドメインまたは `*.workloads.example` のサブドメイン）に分離し、管理 API 側は Host を厳格に固定する。
  - Cookie を `__Host-mb_session; Secure; Path=/; HttpOnly; SameSite=Lax/Strict` にし、管理 API は同一 origin 以外からの Cookie 認証を拒否（Origin/CSRF トークン）。
  - デフォルトで CSP（`default-src 'none'; script-src 'self'` 等）を設定し、ワークロード応答から `Set-Cookie` を除去。S3/ワークロードの HTML は attachment/別 origin 配信。
- テスト: ワークロード応答 `Content-Type: text/html` のページから管理 API への `fetch` がクロスオリジン扱いになること、管理 API が `Origin` 不一致の Cookie 認証 CORS/CSRF を拒否すること。

### F-04 [High] S3 の任意 Content-Type 保存 + 管理 origin での inline 配信による stored XSS

- 根拠:
  - `internal/data/s3/s3.go:252,335-343`: Connect `PutObject` は任意 `content_type` を受け入れ、`CreateSignedURL` は `content_type` が空でも presigned PUT を発行する。
  - `internal/data/s3/sigv4.go:201-223`: presigned PUT は `content_type != ""` の場合のみ `content-type` を署名対象に含める。空なら `host` のみ署名。
  - `internal/data/s3/http.go:179-193`: HTTP PUT は `r.Header.Get("Content-Type")` をそのまま `storePut` に保存。
  - `internal/data/s3/http.go:158-177`: GET は保存された `meta.ContentType` を `Content-Type` としてそのまま返し（169行）、`Content-Disposition` を付けない。`/s3/` は control と同じ oracle（`internal/control/http.go:49`）で配信される。CSP デフォルト未設定。
  - `internal/data/s3/storage.go:75-99`: `contentType` を JSON メタデータに保存。
  - `proto/motherbase/v1/s3.proto:65-72`: `content_type` 省略可能。
- 攻撃経路:
  1. ワークロード/アプリがエンドユーザー向けに `CreateSignedURL(method=PUT, content_type="")` を発行する（一般的な実装）。
  2. 攻撃者は取得した presigned PUT URL に `<html><script>...</script></html>` を `Content-Type: text/html` で PUT。
  3. 被害者（管理者）が `https://<control>/s3/<bucket>/<key>` を開くと、管理 origin 上で script が実行され `mb_session` で管理 API を操作される。`X-Content-Type-Options: nosniff` は `text/html` の描画を止めない。
  4. さらに、bucket への write 権限を持つ任意の主体が Connect `PutObject` の `content_type` に `text/html` を指定して同様に XSS を設置できる。
- 影響: F-03 と同様に管理セッションの完全奪取・stored XSS（被害者は S3 オブジェクトの URL を開くだけでよい）。presigned URL は外部の低信頼クライアントに配布される設計のため攻撃条件が現実的。
- 修正:
  - presigned PUT では常に `content-type` を署名対象に含め、許可 MIME を allowlist 化する（空は拒否/デフォルト固定）。
  - S3 GET 応答は常に `Content-Disposition: attachment`、`Content-Security-Policy: sandbox`、許可外 MIME は `application/octet-stream` に丸める。あるいは S3 を別 origin で配信する。
  - `Content-Disposition`/`Content-Type` のヘッダーインジェクションも併せて検証。
- テスト: presigned PUT (`content_type` 空/HTML) で `text/html` を保存し、GET が attachment もしくは別 origin になり script が実行されないこと。`CreateSignedURL` で HTML を拒否または署名対象化すること。

### F-05 [High] Connect API のリクエスト body が無制限、gzip 爆弾可能、HTTP サーバに Read/Write timeout なし

- 根拠:
  - `internal/control/http.go:24-46`: `NewArtifactServiceHandler` にのみ `connect.WithReadMaxBytes(artifactReadMaxBytes)`（256MB）を指定。AuthService/ConfigService/WorkloadService/SecretService/HostService/LogService/SQLiteService/KVService/S3Service は ReadMaxBytes 未設定。
  - Connect v1.21.1 の `handler.go:372-388` は ReadMaxBytes のデフォルト 0（無制限）、`compression.go:83-101` は `readMaxBytes == 0` のとき gzip 解凍に上限を適用しない。
  - `internal/control/control.go:432-440`: `gateway.New` に `MaxBodyBytes` を設定していない（0）。`internal/gateway/gateway.go:193-201` は `g.maxBodyBytes > 0` のときだけ `MaxBytesReader` を適用。
  - `internal/gateway/tls.go:102-107`: `ReadHeaderTimeout` と `IdleTimeout` のみで `ReadTimeout`、`WriteTimeout`、`MaxHeaderBytes` なし。
- 攻撃経路:
  1. 未認証で `POST /motherbase.v1.AuthService/GetAuthStatus` 等に任意サイズの JSON/protobuf body、または `Content-Encoding: gzip` の巨大展開 body を送信。
  2. 1 リクエストで制御プレーンのヒープを枯渴させる。送信をゆっくり行えば body 読み取り中の goroutine を固定化（slowloris）。
  3. F-06 の rate-limit 回避で fake bearer token を毎回変えれば試行回数制限を実質無効化。
- 影響: 未認証のメモリ/CPU 枯渴で制御プレーン停止（High の「未認証リモート停止」に該当）。
- 修正:
  - `gateway.Options.MaxBodyBytes` を設定し（API は最小 1MiB 目安）、`http.MaxBytesHandler` を併用。全 Connect ハンドラに `WithReadMaxBytes` を明示設定。
  - `gateway.Serve` に `ReadTimeout`/`WriteTimeout`/`MaxHeaderBytes` を追加。gzip 展開は ReadMaxBytes 上限で抑止、もしくは圧縮リクエストを拒否。
  - `http.Server` の `IdleTimeout` だけに依存しない。
- テスト: 600MB body / gzip bomb / 低速 body を送信し、認証前かつ早期に 413/タイムアウトで切られ、メモリ消費と goroutine が増えないこと。

### F-06 [High] Rate-limit キーが未検証 Bearer トークン依存 → 偽装トークンで回避可能、加えて Argon2 ログイン増幅で未認証 DoS

- 根拠:
  - `internal/gateway/security.go:250-264`: `rateLimitKey` は `Authorization: Bearer <任意文字列>` があればその SHA-256 をキーにする（認証前）。偽装トークンごとに別バケットが割り当てられる。
  - `internal/gateway/security.go:290-343`: 初回 40 burst が即時許可。バケット数 4096 超過時はグローバル mutex 下で全走査の evict。
  - `internal/auth/service.go:406-451`: `PasswordLogin` は失敗時も未知ユーザーでダミー Argon2 を実行。
  - `internal/auth/passwords.go:16-22,128-137`: Argon2id `memory=64MiB, time=3, threads=2`。パスワード長の上限なし。
  - `deploy/k8s/base.yaml:149-224` / `internal/install/manifest.go:316-343`: control コンテナに memory limit のデフォルトなし。
- 攻撃経路:
  1. 未認証で `Authorization: Bearer r1`、`r2`… と毎回変更して `PasswordLogin` を送る。各トークンが新規バケットになり IP バケットを回避。
  2. 1 リクエストごとに 64MiB の Argon2 メモリ確保が走る。デフォルト burst 40 だけでも同時 40 リクエスト = 約 2.5GiB、トークンローテーションで無制限。制御プレーン Pod の OOM/SIGKILL が発生。
  3. 併せて任意パスワードに対するオンライン総当たりも高スループットで可能。
- 影響: 未認証のリソース枯渴 DoS とパスワードブルートフォース。
- 修正:
  - rate limit キーは RemoteAddr（信頼されたプロキシ設定がある場合のみ正規化）と、認証成立した principal/token の両方で構成。未認証 Authorization ヘッダーをキーに使わない。
  - 認証系の expensive 処理にグローバル/アカウント別の並列セマフォと失敗回数 throttle を設ける。パスワード最大長（例: 128/256 bytes）を設定。
  - ログイン試行用の独立レート制限（authService 側）を追加。
- テスト: 毎回異なる `Authorization: Bearer invalidN` を付けても同一 IP のバケットが消費されること。同時 100 ログインで Argon2 並列が上限以下に制限されること。

### F-07 [High] S3 HTTP 認証が署名検証前に最大 512MB の body をメモリへ読み込む（未認証 DoS）

- 根拠:
  - `internal/data/s3/sigv4.go:250-262,328-405`: `/s3/...` の `verifyRequest` は `Authorization: AWS4-HMAC-SHA256` の形式・accessKey（公開定数 `"motherbase"`）、region（既定 `"us-east-1"`）、日時を軽く検査した後、`X-Amz-Content-Sha256` が無いと `readLimitedBody(r)` を呼ぶ（389-398行）。
  - `internal/data/s3/sigv4.go:419-430`: `io.ReadAll(io.LimitReader(... maxObjectBytes+1))`、`maxObjectBytes = 512 << 20`（28行）。
  - `internal/data/s3/sigv4.go:402-405`: HMAC 比較は body 読み込み後。`http.go:179-190` の PUT では認証後の `handlePutObject` が同じ body を再度読み込む（二重バッファ）。
  - `internal/gateway/gateway.go` の `MaxBodyBytes` 未設定（F-05 と同じ）、`internal/data/s3/sigv4.go:27` の 15分時計スキュー検査は現在日時を入れれば通る。
- 攻撃経路:
  1. 未認証で `POST /s3/x/y` 等に、`Authorization: AWS4-HMAC-SHA256 Credential=motherbase/<現在日>/us-east-1/s3/aws4_request, SignedHeaders=host, Signature=<64桁hex>`（`X-Amz-Content-Sha256` なし）を付け、巨大 body を送る。
  2. 署名不正でも body 全量を読み込んでから `SignatureDoesNotMatch` を返す。1 リクエスト最大 512MB、gateway の burst 40 により同時 40 本で数十 GB の確保を試行 → control プロセス OOM。
  3. presigned PUT（`verifyPresigned` 後の `handlePutObject`）も 512MB 全メモリ読み込み。
- 影響: 未認証のメモリ枯渴 DoS。S3 GET も保存オブジェクト全量を `os.ReadFile` でメモリ展開する（`internal/data/s3/storage.go:101-123`）ため 512MB オブジェクトで同様。
- 修正:
  - body を読む前にヘッダー署名を検証する設計にする（`X-Amz-Content-Sha256` のハッシュをストリーム計算し、署名検証後にストリームで保存）。`UNSIGNED-PAYLOAD` を許可する場合は TLS 限定・gateway の上限適用。
  - `MaxBodyBytes` を gateway で設定し S3 ハンドラ内でも `MaxBytesReader` を使う。PUT の二重読み込みを廃止。GET はファイルからストリーム配信。
- テスト: 不正署名 + 600MB body で、body を読み切る前に 403 もしくは 413 が返り、メモリ使用量が増えないこと。

### F-08 [High] operator 権限の wildcard write により config 経由で admin へ昇格・認証設定を改変可能

- 根拠:
  - `internal/mesh/authorizer.go:180-188`: `role:operator` に `("read", "*")`, `("write", "*")`, `("invoke", "*")` を付与。`role:viewer` は全 resource の `read`。
  - `internal/control/config_server.go:330-345`: `PushConfig` は `config:write` のみ要求。auth.mode / OIDC / perimeter / gateway security / workload 定義を自由に変更可能。
  - `internal/control/services.go:51-90`: `SetSecret` は `secrets:all:write` のみ。
  - `internal/configspec/validate.go:92-123,110-120`: `tailscale.trusted_cidrs` に `0.0.0.0/0` や任意 CIDR を許可。
  - `internal/control/control.go:444,478`: PushConfig は即座に `gateway.UpdateSecurity` と authorizer を差し替える。
- 攻撃経路（operator → admin）:
  1. operator の API トークン/セッションで `PushConfig` を送る。例:
     ```yaml
     auth:
       mode: perimeter
       perimeter:
         tailscale:
           trusted_cidrs: ["0.0.0.0/0"]
     ```
  2. `PushConfig` が受理され、`authMode` が perimeter になる。この設定では任意の送信元 IP が trusted と判定され、`Tailscale-User-Login: attacker@example.com` ヘッダーを付けるだけで `verifyTailscale` が `RoleAdmin` を返す（`internal/auth/perimeter.go:80-110`）。
  3. admin 専用 API（`CreateAPIToken`, `PasskeyRegisterBegin` 等）で永続的な admin API トークンを作成。
  参考: OIDC を自分が管理する issuer で有効化し `allowed_emails` に自分の email を入れる経路でも admin になれる。operator は `SetSecret` で任意 secret を上書きでき、自分が参照する workload を追加して secrets をログ出力させることによる secret 窃取も可能。
- 影響: operator が admin 専用境界（API トークン発行、passkey 登録、DB 削除、auth 設定）を完全に迂回し、admin へ昇格。perimeter/OIDC の認証境界を operator が無効化・新任も可能。
- 修正:
  - Casbin ポリシーをリソース単位に分割し、`auth:*`, `gateway:*`, `secrets:*` の write は `role:admin` のみに制限。`config` のうち auth / gateway.security_headers / TLS / rate_limit / OIDC / perimeter / passkey / secret bindings を含む変更は admin 必須にする（PushConfig で差分・admin 検証）。
  - `trusted_cidrs` で `0.0.0.0/0`/`::/0` 等の all-address CIDR を拒否し、trusted proxy の明示を必須化。
- テスト: operator トークンで auth.mode 変更・trusted_cidrs 変更・gateway TLS 変更・secret 参照追加を含む PushConfig が `PermissionDenied` になること。

### F-09 [High] Tailscale perimeter のヘッダー/XFF 偽装で admin 昇格（全 perimeter 主体が RoleAdmin）

- 根拠:
  - `internal/auth/perimeter.go:80-110`: `verifyTailscale` は `RemoteAddr`（または `TrustedProxies` 元の XFF）が `Tailscale.TrustedCIDRs` に含まれ、`Tailscale-User-Login` ヘッダーが非空なら `Role: principal.RoleAdmin` を返す。ヘッダーが指紋付き/署名付きか、tailscale serve 等の信頼プロキシが設定したかの検証はない。
  - `internal/auth/perimeter.go:85-94`: trusted proxy 配下では `X-Forwarded-For` をカンマ分割し、**最初に parse できた IP（左端、クライアントが設定し得る値）** を effective とする。標準的な信頼プロキシ解析は右端から信頼プロキシを除いて見る必要がある。
  - `internal/auth/perimeter_test.go:214-263`: 実際に `xff: "198.51.100.7, 10.0.0.1"` の左端を採用する挙動がテストで固定されている。
  - `internal/configspec/validate.go:110-120`: CIDR の広さを検証せず `0.0.0.0/0` 等を許可。
- 攻撃経路:
  1. perimeter モードで `trusted_cidrs` に tailnet の CIDR（例 `100.64.0.0/10`）が設定されている場合、その CIDR 内から直接アクセスできる任意の tailnet 端末が `Tailscale-User-Login: admin@example.com` を付けて制御プレーンへ送るだけで `RoleAdmin` を得る（ヘッダーを上書き/削除する tailscale serve を必ずしも経由しない経路）。
  2. `TrustedProxies` が設定されている場合、信頼プロキシが `X-Forwarded-For` を追記して転送し `Tailscale-User-Login` をそのまま通す構成では、攻撃者が送る XFF の先頭に Tailscale CIDR の IP を置くことで effective IP を偽装し admin になれる。
  3. `0.0.0.0/0` 設定時は任意の外部 IP から同様に admin。
  4. Cloudflare Access 経路（`perimeter.go:28-77`）も全認証済み ID を `RoleAdmin` とし、`email_verified` を読みながら未検証（51-56行で受けるが判定なし）。
- 影響: ネットワーク位置または XFF 注入により管理権限夺得。perimeter の全利用者が admin であるため、本来 viewer/operator に留まるべき利用者も admin になる。
- 修正:
  - `Tailscale-User-Login` は「ローカルの tailscale serve プロキシ（127.0.0.1 等の明示的な単一アドレス）」からのみ受け付け、それ以外の送信元ではヘッダーを除去・拒否。tailscaled の LocalAPI/whois で検証するか、trusted CIDR とヘッダー信頼を同時に許可しない。
  - XFF は右から走査して trusted proxy を飛ばした最初の非 trusted IP を effective とする。`TrustedProxies` 外の XFF は無視。`0.0.0.0/0`/`::/0` を検証で拒否。
  - perimeter provider から role をマッピングする allowlist（email/subject -> role）を設ける。Cloudflare では `email_verified` 必須、必要なら aud/iss に加え CF Access ポリシー外の全員 admin を禁止。
- テスト: Tailscale CIDR 内の送信元から `Tailscale-User-Login` を付けた直接リクエストが拒否/認証されないこと。trusted proxy 経由で XFF 左端に TrustedCIDR を入れても effective が右端のクライアント IP になること。`0.0.0.0/0` の設定が検証エラーになること。

### F-10 [Medium] 内部 invoke の認可パス照合が正規化されておらず、dot-segment で許可プレフィックス外へ到達可能（Casbin keyMatch2）

- 根拠:
  - `internal/gateway/invoke.go:30-40`: `/internal/invoke/<target>/<rest>` の `<rest>` を `url.PathUnescape` で 1 回デコードして `restPath` を作り、`restRawPath` も保持する。
  - `internal/gateway/invoke.go:62-65`: `g.authz.CanInvoke(caller.Workload, target, r.Method, restPath)` で認可。
  - `internal/mesh/authorizer.go:34-46,114-134`: Casbin matcher `keyMatch2(r.path, p.path)`。keyMatch2 は `/api/*` を `^/api/.*$` の正規表現にする。
  - `internal/mesh/authorizer.go:324-329`: `validPath` は `/` 始まりと CR/LF/NUL 以外を許可し、`.`/`..` セグメントや `%2e%2e%2f` 由来の正規化を拒否しない。
  - `internal/gateway/proxy.go:51-62,98-108`: 正規化せず `pr.SetURL(target)` と `restoreRawQuery` で上流へ `RawPath` を転送。
- 攻撃経路:
  1. ワークロード B が `allow_requests_from` で B の `/api/*` のみ許可されている（例: B の `/api/public` だけを呼ぶ binding）。
  2. B は `/internal/invoke/target/api/%2e%2e%2fadmin` を送る。`restPath` は `/api/../admin`、keyMatch2 は `/api/.*` に一致するため認可を通過。
  3. 上流のフレームワーク/サーバが dot-segment を正規化して `/admin` に処理すると、B の意図しない上流 API へ到達。Go `net/http.ServeMux` は 301 正規化、多くの Node/Express ルータや workerd URL 正規化でも同様の齟齬が起こり得る。
  参考: keyMatch2 は正規表現メタ文字（`.`、`(` 等）を解釈するため、設定パスに `.` を含むと意図しないマッチも生じる（例 `/api/v1.0` が `/api/v1X0` に一致）。設定は operator 由来だが認可ポリシーの誤解を招く。
- 影響: 内部サービス間 ACL（`allow_requests_from` の method/path 制限）の迂回。上流が dot-segment を正規化する場合に限らず認可と実処理のパス解釈不一致は防御境界の破綻。
- 修正: gateway はパスを正規化した単一の canonical path（RFC 3986 dot-segment 解決後、拒否するなら `..` を 400）で認可・転送の両方を行う。`%2e%2e%2f` 等の二重デコードを拒否し、Casbin の `keyMatch2` に代えて構造化パス（セグメント一致/パラメータ化ルート）で照合。設定側の `*` 以外の正規表現メタ文字を拒否またはエスケープ。
- テスト: `allow_requests_from.paths=["/api/*"]` のとき `/internal/invoke/t/api/%2e%2e%2fadmin` と `/api/../admin` が 403 になること。

### F-11 [Medium] SQLite 任意クエリによる CPU/メモリ枯渴（読み取り権限だけで共有 DB サービスを停止可能）

- 根拠:
  - `internal/data/sqlitedb/sqlitedb.go:243-255`: read-only プールは `SetMaxOpenConns(4)`。`369-447`: `Query` は任意の単一 SQL を実行し、`maxRows` 上限（1000）は「行を返し始めた後」にしか適用されない。`SELECT randomblob(1000000000)` / `zeroblob(...)` の 1 行で巨大メモリ確保、`WITH RECURSIVE ... SELECT sum(x)` のような集約は全計算後に 1 行を返すため row limit を迂回。
  - `internal/data/sqlitedb/sql.go:160-200`: 値の JSON 化で全量メモリ＋base64 化。レスポンスサイズ上限なし。
  - `internal/data/sqlitedb/sqlitedb.go:274-293`: authorizer は ATTACH/DETACH、`load_extension`、一部 PRAGMA のみ拒否し、`randomblob`/`zeroblob` 等の関数や `AUTH_RECURSIVE` を許可。ステートメントタイムアウト/progress handler/コスト上限なし。
  - `internal/data/sqlitedb/sqlitedb.go:257-293`: ローカルフィクスチャで `PRAGMA query_only=OFF`・`temp_store_directory`・`ATTACH`・`VACUUM INTO`・`load_extension` は拒否されることを確認（`/tmp/opencode/audit-security-sqlite`）。一方 `PRAGMA journal_mode=DELETE` と `PRAGMA locking_mode=EXCLUSIVE` は ro でも許可された（rw プールの Exec でも許可）。
- 攻撃経路: viewer（全 resource read）または `databases.<name>` の read binding を持つ capability が `Query` で `SELECT randomblob(1000000000)` / `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<100000000) SELECT sum(x) FROM c` を送る。4 本で ro プールを占有し、制御プレーンのヒープ逼迫/CPU 停滞。
- 影響: 認証済み read 権限による制御プレーン SQLite 機能・UI の停止、制御プレーン Pod の OOM。現実的な攻撃コストは 1 HTTP リクエスト。
- 修正: Connect の Query/Exec にクエリ結果バイト上限と時間上限を設け、SQLite progress handler で context 期限時に interrupt。`zeroblob`/`randomblob` などの重い組み込み関数を authorizer で拒否または引数上限を強制。読み取り専用接続で許可する PRAGMA を allowlist 化（`journal_mode`/`locking_mode` の変更を拒否）。レスポンスサイズ上限を追加。
- テスト: 上記クエリが短時間でエラー/タイムアウトになり、メモリ使用量が上限内に収まること。`PRAGMA locking_mode=EXCLUSIVE` が拒否されること。

### F-12 [Medium] KV にサイズ・件数・総量の上限がなく、lease の fencing map は永久に増える

- 根拠:
  - `internal/data/kv/kv.go:190-206`: `Set` は `cloneBytes(value)` で値のコピーを保持、key/value/総件数/TTL の上限なし。
  - `internal/data/kv/kv.go:236-262`: `LeaseAcquire` は `fences[k]` を加算して保持。`sweep`（138-159行）は `items` と `leases` だけ削除し `fences` を削除しない。一意な lease 名の呼び出しで `fences` が永続的に肥大。
  - `internal/data/kv/service.go:125-145,166-240`: TTL は int64 変換上限のみで最大値なし（例: 数十年）。`Set` の value は Connect の無制限 body（F-05）で巨大化可能。
  - `internal/control/control.go:380-393`: メモリ KV はプロセス内共有で全 workload namespace が利用。
- 攻撃経路: `kv.<name>` の rw binding を持つワークロード（または operator）が巨大 value を書き、あるいは一意なキー/lease 名を大量に登録。F-05 の無制限 body と組み合わせて 1 回で巨大確保も可能。
- 影響: 制御プレーン（全 namespace 共有）のメモリ枯渴と OOM。fencing map のリークは少量ずつでも持続的に増加。
- 修正: key/value サイズ上限、namespace ごとの総バイト/件数クォータ、TTL 最大値、`fences` の掃除/上限（または lease 削除時の fences 処理）、KV リクエストの body 上限を設定。
- テスト: 大量 key/lease 投入でメモリ/quota 上限に達して拒否されること、lease 解放後に fences が増え続けないこと。

### F-13 [Medium] ログの保持期限・上限がなく、ワークロードの stdout/ログ送信で共有 control DB/PVC をディスク枯渴可能

- 根拠:
  - `internal/store/logs.go:35-143`: `logs` テーブルに上限・保持期限・削除処理なし。`QueryLogs` の `Query` フィルタは `message LIKE ?` の全表スキャン（`logs` に message 系インデックスなし）。
  - `internal/control/http.go:355-427`: `/internal/runtime/logs` は最大 2MiB body・1000 行・1 行 64KiB を保存。`internal/runtime/pod/logs.go:125-150` はバッチ送信を継続。
  - `internal/runtime/pod/run.go:374-381,250-260`: 子プロセスの stdout/stderr 全行をログ化（64KiB で切詰め）。ワークロードコードは大量出力だけで送信量を増やせる（送信レート制限は IP 単位 20rps だが、1 batch 最大 ~6.4MiB）。
  - `internal/control/control.go:321-329`: control 自身の全ログも同じ SQLite `logs` に永続化。`store/sessions.go:58-62` の `DeleteExpiredSessions` は起動時/定期実行されていない。
- 攻撃経路: 任意の pod ワークロードが stdout に大量行を出力し続ける（または compromised workload がログを送信）。control.db（5Gi PVC）が肥大し、SQLite の書き込み・一覧クエリ・バックアップが破綻、ディスクフルで config/secret/DB 更新も失敗。
- 影響: 共有制御プレーン DB のディスク枯渴・可用性低下。ログテーブル増加による `LIKE` 検索の遅延。期限切れ session 行も蓄積。
- 修正: ログの保持期限/行数上限を実装（定期的な削除ジョブ、workload ごとのログ quota/rate limit、リングバッファ/別ファイル/ローテーション）。検索に FTS/インデックスと LIMIT を付ける。期限切れ session の定期削除を追加。
- テスト: ログ flood 後に保持上限で古いログが削除され、DB サイズが有界であること。検索クエリが一定時間で終了すること。

### F-14 [Medium] Pod wrapper のメモリガードは process group 離脱で回避可能、デフォルトでは cgroup resource limit もない

- 根拠:
  - `internal/runtime/pod/run.go:225-226`: 子プロセスは `Setpgid: true` で開始。
  - `internal/runtime/pod/proc_linux.go:25-73`: `processGroupRSS` は `/proc/<pid>/stat` の `pgrp == pid` のプロセスだけ合算。`killProcessGroup` も `kill(-pid)` のみ。
  - `internal/runtime/pod/run.go:383-411`: 監視は上記 RSS が limit を超えたら group kill するだけ。
  - `internal/runtime/k8s/render.go:434-460`: `resources` は `workload.Resources` が空なら `ResourceRequirements{}` を返し、Deployment に CPU/memory limit が付かない。
- 攻撃経路:
  1. go-pod ワークロードは `syscall.Setsid()` または `syscall.Setpgid(0,0)` で新しいプロセスグループへ移動（js-pod は `child_process.spawn(..., {detached: true})` 等）。
  2. 監視側の `processGroupRSS` は当該プロセスを集計せず、memory limit が発動しない。`killProcessGroup(-pid)` も届かない。
  3. cgroup memory limit もデフォルト無しのため、ノードメモリを枯渴させる。
  追加: 子プロセスは同一 uid の parent wrapper を kill 可能（自己 Pod 終了）。`/proc/1/environ` から wrapper の `MOTHERBASE_WORKLOAD_TOKEN` を読める環境では F-10 の長期 bootstrap token も取得可能（ランタイムの hidepid 等は要検証）。
- 影響: 単一ワークロードからノード全体のメモリ枯渴（隣接ワークロード/control の巻き添え OOM）。監視ガードという明示的セキュリティ制御の完全な回避。
- 修正: cgroup v2 memory limit を Kubernetes resources.limits にデフォルト設定（管理不能な Pod には必ずデフォルト limit）、wrapper は cgroup 全体の memory.current を監視し cgroup.kill で全プロセスを終了。Pod SecurityContext で `runAsNonRoot` に加え uid 分離、`hidepid=2`/別 uid で /proc の親 env を保護。
- テスト: 子が `setsid` 後に 300MiB 以上確保した場合に cgroup/wrapper の上限で kill されること。resources 未指定時も Deployment にデフォルト limit が入ること。

### F-15 [Medium] Isolate workerd の slot が設定変更後も破棄されず、旧 secret を持つプロセスと一時ディレクトリが残留。wasm の pin キャッシュも無限成長

- 根拠:
  - `internal/runtime/isolate/server.go:420-444`: semaphore/スロットキーは `workload + digest + sha256(cfgのSecrets/Env/Bindings/GatewayURL等)`。
  - `internal/runtime/isolate/workerd.go:73-82`: `slotFor(key)` は新キーごとに `s.slots[key]` を生成するのみ。`killAllWorkerd`（93-110行）は `Close` 時のみ呼ばれ、設定/secret/artifact 変更時に旧 key の slot を削除・kill するコードがない。112-130行は `slot.proc` が alive なら再利用、130行以降で新プロセスを起動。
  - `internal/runtime/isolate/workerd.go:132-260`: 新プロセスは `config.capnp`（secret/全部binding）を `runtimeDir` の temp dir に 0600 で書き、`s.registerSession(nonce)` を登録（141-145,159-163行）。旧プロセスが生きている限り temp dir と secret・旧 capability session が残留。
  - `internal/runtime/isolate/wasm.go:25,282-301`: `wasmPinned` は全 artifact digest の `CompiledModule` を Close せず永久保持。`ensureWasmPinned` は上限/LRU なし。`server.go:75-87` の `sems`/`slots`/`proxies` map も削除されない。
- 攻撃経路: editor/operator が secret/artifact/config をローテーションまたは新バージョンを push するたびに、新 workerd プロセスが増え、旧プロセスが旧 secret を保持したまま残る。旧プロセスは旧 nonce の binding proxy セッションと旧 capability token（15分）も保持。長期間でプロセス数・メモリ・wasm コンパイル済みモジュールが蓄積。
- 影響: secret ローテーション後の旧 secret のメモリ/ディスク残留、DoS（プロセスのリソースリーク）、rotate/artifact 更新を繰り返すだけで runner が枯渴。
- 修正: 同一 workload の新 config キー作成時に旧 slot のプロセスを即 kill し、proxy session を unregister、temp dir を削除する。`slots`/`sems` は workload 単位で置き換え、旧エントリを掃除。wasmPin は参照カウント/LRU 上限を設ける。`fetchIsolateConfig` で config digest が変わったら即時再起動・旧 secret 破棄。
- テスト: secret 変更後に旧 workerd プロセスが消え、旧 temp dir と session が存在しないこと。多数の artifact version で pinned memory が有界であること。

### F-16 [Medium] isolate-runner の呼び出しエンドポイントは認証なし、isolate-runner/control に NetworkPolicy なし

- 根拠:
  - `internal/runtime/isolate/server.go:290-374`: `serveInvocation` は `X-MotherBase-Workload` と `X-MotherBase-Artifact-Digest` ヘッダーだけを信じて `fetchIsolateConfig`（InternalSecret を付与）し、`workload`/`digest` が現在の active と一致すれば任意の isolate を起動・実行する。呼び出し側の認証・HMAC 検証がない。
  - `internal/runtime/isolate/proxy.go:91-175`: ローカル binding proxy は nonce で保護されるが、runner 本体の invocation endpoint は非保護。
  - `internal/runtime/k8s/render.go:576-604`: NetworkPolicy は各 workload Pod 用のみ生成され、control-plane Pod と isolate-runner Pod には生成されない。
  - `internal/install/manifest.go:62-73`: 生成 manifest の docs は Namespace/SA/Role/Binding/Secret/PVC/Control Deployment/Control Service/Isolate Deployment/Isolate Service のみで NetworkPolicy を含まない。`deploy/k8s/base.yaml` も同様に NetworkPolicy が存在しない。
  - `internal/runtime/k8s/render.go:606-653`: `egress: allow` の workload は `{}` の全許可 egress ルールを持つ（631-633行）。control-plane 宛以外も含む全宛先へ出られる。
  - `internal/runtime/k8s/render.go:576-604` の ingress 制限は workload 宛のみで、isolate-runner 宛は制限しない。
- 攻撃経路:
  1. egress allow の任意ワークロード（または同一クラスタ内の任意 Pod/別名前空間でネットワーク到達可能なもの）が `http://motherbase-isolate-runner:8082/` に `X-MotherBase-Workload: <target>` と active digest を付けて直接 invoke。active digest は viewer の `ListWorkloads`（`GET /motherbase.v1.WorkloadService/ListWorkloads`）で取得できる。
  2. これにより gateway の `visibility: internal` や `allow_requests_from` 認可を迂回し、内部 isolate ワークロードを直接呼び出せる。runner の config fetch は InternalSecret で行われるため認証も通る。
  3. 未認証/低信頼 Pod から大量リクエストを送れば config fetch・workerd 起動の増幅 DoS になる（`serveInvocation` は config fetch と artifact resolve を concurrency semaphore 取得前に行う）。
- 影響: 内部専用ワークロードの直接呼び出し（定義次第で情報漏洩や副作用発生）、認証境界の迂回、runner の事前作業 DoS。デプロイ上の CNI が NetworkPolicy を強制するか、別名前空間からの到達性は要確認。
- 修正: isolate-runner の invocation endpoint に control plane からの HMAC 署名（timestamp + workload + digest + method + path）または mTLS を要求。control plane と isolate-runner に NetworkPolicy を追加し、ingress は control Pod のみ、egress は必要な先のみに制限。`egress: allow` でも全宛先許可の前に cluster 内宛先の可否を検討。
- テスト: 直接 runner へ秘密ヘッダー無しで invoke 要求し 401 になること。レンダリング結果に control/isolate-runner 用 NetworkPolicy が含まれること。

### F-17 [Medium] perimeter モードでも builtin の password/passkey/OIDC/SetupAdmin が有効なまま、perimeter 認証は全員 admin

- 根拠:
  - `internal/auth/service.go:124-129`: `authMode` は `spec.Auth.Mode == "perimeter"` のとき perimeter。
  - `internal/auth/service.go:406-413`: `PasswordLogin` は `spec.Auth.Builtin.PasswordEnabled` のみ確認し、mode を確認しない（canonical デフォルトで password_enabled=true: `configspec/canonical.go:149-156`）。
  - `internal/auth/passkey.go:289-293`: `PasskeyLoginBegin` は `cfg.Enabled` のみ確認し mode を見ていない。
  - `internal/auth/oidc.go:126-131`: `OIDCLoginURL` は `cfg.Enabled` のみ確認。
  - `internal/auth/service.go:353-402`: `SetupAdmin` は auth mode を確認せず、`CountUsers==0` かつ bootstrap token 一致で admin 作成・セッション発行。
  - `internal/auth/service.go:481-505`: Cookie セッションは perimeter より先に認証される。perimeter モードに切り替えても既存の builtin セッション・パスワードログインがそのまま有効。
  - `internal/auth/perimeter.go:71-77,104-109`: perimeter 認証は全員 `RoleAdmin`。
- 攻撃経路: 管理者が `auth.mode: perimeter` に設定して「前段プロキシ認証のみ」を期待しても、制御プレーンに直接到達できる位置（クラスタ内、NodePort/LB 経由、または F-08 の operator が設定変更）から `PasswordLogin` で既存アカウントにログインできる。ユーザーが 0 人なら bootstrap token + `SetupAdmin` で admin を作成可能。さらに perimeter 経由の認証は全員 admin なので、前段プロバイダの全ユーザが管理権限を持つ。
- 影響: 「perimeter モード」というセキュリティ制御の強制力欠如、builtin 認証による perimeter 迂回、perimeter 利用者の過剰権限。
- 修正: `auth.mode == perimeter` のとき builtin の password/passkey/OIDC/SetupAdmin を fail-closed（明示的な dual-mode 設定がある場合を除く）にし、切替時に既存セッションを無効化。perimeter identity は設定可能な role マッピング/allowlist と `email_verified` 必須にする。
- テスト: perimeter mode で PasswordLogin/PasskeyLoginBegin/OIDCLoginURL/SetupAdmin が FailedPrecondition になること。旧セッションが切替後に無効になること。

### F-18 [Medium] OIDC login CSRF（state がブラウザに紐付かない）と未認証 OIDC state/discovery の無制限メモリ・アウトバウンド処理

- 根拠:
  - `internal/auth/oidc.go:126-189`: `OIDCLoginURL` は未認証で呼べ、`state` はサーバ内 `oidcStates` map にのみ保存。ブラウザ Cookie に state を結び付ける処理がない。
  - `internal/auth/oidc.go:192-307`: `/auth/oidc/callback` は `query.Get("state")` を消费して `createSession` し `Set-Cookie` する。state がリクエスト元ブラウザのものか検証しない。
  - `internal/auth/oidc.go:99-105,184-188`: map は次の login/callback 時に期限切れを掃除するだけで、最大件数制限なし。`oidc.NewProvider(ctx, cfg.IssuerURL)` を毎回実行し外部 discovery HTTP を行う（149行）。レート制限は F-06 の Bearer 偽装で回避可能。
  - 同様の形状が `internal/auth/passkey.go:86-124,289-357` の `passkeySessions` にもある（Begin は未認証で挑戦を追加、期限 5 分、件数上限なし）。
- 攻撃経路（CSRF）:
  1. 攻撃者は `OIDCLoginURL` で state を取得して自分の IdP アカウントで認可し、callback の `code` と `state` を入手（あるいは認可コードを自分で交換させずに被害者ブラウザを callback URL に誘導）。
  2. 被害者のブラウザで `/auth/oidc/callback?state=S&code=C` が処理され、攻撃者アカウントのセッション Cookie が被害者ブラウザに設定される（login CSRF）。被害者が意図せず攻撃者アカウントの画面で操作・秘密情報入力・設定変更を行う。
  攻撃経路（DoS）: 未認証で OIDCLoginURL を大量に送り、`oidcStates` map の肥大化と毎回の IdP discovery リクエストでメモリ/ネットワーク資源を消費。
- 影響: login CSRF による被害者の誤アカウント操作、未認証の状態肥大/外部リクエスト増幅。
- 修正: state（と nonce）を HMAC 署名付き HttpOnly SameSite Cookie に保存し、callback で一致するブラウザのみ受理。map は最大件数/LRU と TTL を設定し、oidc provider discovery を issuer ごとにキャッシュ。passkey challenge も同様に上限/レート制限。
- テスト: 別ブラウザ/セッションで取得した state の callback が拒否されること。連続した OIDCLoginURL 呼び出しで state map が上限内に収まること。

### F-19 [Medium] bootstrap token が INFO ログに平文出力され、dry-run でも生成 secret を含む manifest を stdout に出力

- 根拠:
  - `internal/app/control.go:206-211`: `if opts.bootstrapTokenFromFile { logger.Info("bootstrap token loaded from file", "token", opts.BootstrapToken, "path", ...) }`。ENV 未設定の既定ローカル/非 k8s 構成では生成/読込のたびに bootstrap token 自身が stderr/ログに出力される。
  - `internal/install/manifest.go:295-315` / `internal/install/install.go:138-146`: `mb init --dry-run` は `RenderManifests` が生成した `motherbase-secrets`（master-key、internal-secret、bootstrap-token を含む base64）をそのまま標準出力に書く。
  - `internal/install/install.go:201-204,236-238`: 通常インストールでも bootstrap token を標準出力に表示（セットアップ用途だが、CI/ログ収集に残る）。
  - `internal/control/http.go:353-373`: bootstrap token は `SetupAdmin` の `CountUsers==0` 時にのみ検証される（`internal/auth/service.go:361-373`）。ただし DB 初期化/リストア後は同じ token が再び有効になる。
- 攻撃経路: ログ閲覧者（stderr を収集する監視/CI、端末履歴）や dry-run 出力の共有先が bootstrap token を入手。ユーザー作成前なら `SetupAdmin` で任意 admin 作成。セットアップ後も DB リセット/復元で再利用可能。
- 影響: セットアップ用資格情報のログ/成果物への漏洩。セットアップ期間中の第三者による admin 作成。機密情報のログ流出一般。
- 修正: bootstrap token をログに絶対に出さない（`token` attr を削除）。dry-run は固定プレースホルダーを出力する。インストール完了時のみ TTY かつ明示フラグで一度だけ表示し、ファイル/環境変数渡しを既定化。`SetupAdmin` 成功後に bootstrap token を自動ローテーション/無効化し、リセット時も新規生成。
- テスト: ログ出力/dry-run 出力に token 文字列が含まれないこと。SetupAdmin 後の token が再利用できないこと。

### F-20 [Medium] 生成 k8s 構成は平文 HTTP（SecureCookies 無効）で、セッション/セットアップ/OIDC/内部トークンが暗号化されない

- 根拠:
  - `internal/install/manifest.go:305-314`: `controlPublicURL` は k3d なら `http://localhost:<port>`、k3s でも `http://localhost` を返す。`controlServiceDoc`（399-401行）は `LoadBalancer` の 80 番ポート。
  - `internal/app/control.go:94-100,169-171`: `MOTHERBASE_SECURE_COOKIES` デフォルト false。`PublicURL` が `https://` のときだけ `SecureCookies = true` に自動設定されるが、生成 manifest の PublicURL は HTTP。
  - `internal/configspec/canonical.go:169-200`: `gateway.tls.mode` デフォルト `"off"`（`configspec/validate.go` で off 許可）。生成 manifest に `MOTHERBASE_SECURE_COOKIES` も TLS 設定もない。
  - `internal/auth/service.go:191-207,209-221`: Cookie は `Secure: false`、`SameSite: Lax`、`Path=/`（Domainなし）。
  - `internal/gateway/security.go:178-188`: HSTS は `r.TLS != nil` またはクライアント送出可能な `X-Forwarded-Proto: https` でのみ付与。
- 攻撃経路: k3s の LoadBalancer（ノード/LAN 到達可能な 80 番）または `http://localhost` 構成に sniff/MITM 可能なネットワーク位置から、初期 admin 作成の bootstrap token + パスワード、ログインパスワード、`mb_session` Cookie、OIDC 認可コード/クライアントシークレット、Pod bootstrap の capability token/secrets を平文取得。ブラウザは HTTP なので Cookie に Secure が付かず、同一ネットワークで盗聴可能。
- 影響: 資格情報・セッション・secret のネットワーク盗聴。HTTPS 終端を外部 Ingress で行う場合は PublicURL を https にして SecureCookies を有効化する必要があるが、生成 manifest はそれをしない。
- 修正: 生成 manifest で PublicURL を TLS 前提にするか、少なくとも `MOTHERBASE_SECURE_COOKIES=true` を明示し、HTTP→HTTPS リダイレクト/トラストされた TLS 終端を設定。`gateway.tls.mode` のデフォルトを acme/custom にするか、平文時はセッション Cookie を Secure + `__Host-` にし、起動時に警告。`X-Forwarded-Proto` は信頼プロキシからのみ採用。
- テスト: 生成された Deployment/Service が TLS 終端または HTTPS PublicURL + SecureCookies を含むこと。HTTP で Cookie が Secure なしにならないこと（本番設定）。

### F-21 [Medium] egress deny/allowlist でも kube-system DNS が全許可され DNS トンネルで exfiltration 可能

- 根拠:
  - `internal/runtime/k8s/render.go:606-653`: `renderEgressRules` は egress mode に関わらず必ず `NamespaceSelector: kubernetes.io/metadata.name=kube-system` 宛の UDP/TCP 53 ルールを無条件追加する（607-616行）。deny の場合もこの DNS ルールは残る。
  - `internal/configspec/validate.go:359-374,669-690`: egress は deny/allow/allowlist を表現するが、`AllowEgress` の DNS 例外を制限する設定はない。
- 攻撃経路: `egress: deny` の compromised workload は、CoreDNS（kube-system の 53 番）へ任意の DNS クエリを送信できる。CoreDNS は外部の権威 DNS へ再帰問い合わせするため、クエリ名にデータをエンコードして外部攻撃者ドメインへ送信（exfil）、TXT 応答でコマンド/データを受信できる。NetworkPolicy は DNS ペイロードを検査できない。
- 影響: 「egress deny / allowlist」という明示的制御の迂回によるデータ exfiltration チャネル。allowlist で許可されたドメイン以外への DNS 解決も可能。
- 修正: deny の場合は DNS 自体を禁止するオプションを設けるか、専用の DNS プロキシ/フィルタ（CoreDNS の policy、ノードローカル DNS の制限）で許可ドメイン以外の外部解決を拒否。allowlist モードでは可能なら IP 固定で DNS を不要にし、DNS は制限付きリゾルバのみ許可。DNS ログ監視を追加。
- テスト: deny のワークロードから外部ドメインの権威 DNS へクエリが届かないこと（ラボ環境の fake resolver で確認）。

---

## 3. 要検証（Needs Validation — ソース根拠はあるがデプロイ/外部事実が不足）

以下は脆弱性と断定できない、または外部設定・クラスタ事実に依存するため severity を付与しない。所有者が確認すべき事実と安全な確認方法を記す。

1. **S3 HTTP のグローバル資格情報とバケット認可の欠如** (`internal/data/s3/s3.go:395-401`, `internal/data/s3/http.go:60-92`, `internal/data/s3/sigv4.go:250-317`)
   - 事実: `serveHTTP` は SigV4 署名のみ検証し、`s.authorize`/バケット単位の権限チェックを一切行わない。access key は固定 `"motherbase"`、secret は `deriveS3SecretKey(internalSecret)`（control.go:400-401）で全バケット共通。署名が正しければどのバケット/キーも操作可能。
   - 不足事実: この access key/secret がワークロードや外部クライアントへ配布される経路がリポジトリ内にない（bootstrap/proto/CLI に S3 credential 配布なし）。もし運用で配布している、または control 内のファイルアクセス経路（F-02）で取得した secret を使って署名する攻撃者を想定するなら、per-bucket binding を完全に迂回する High 問題になる。
   - 安全な確認: dummy の `motherbase` 資格情報で bucket A の認可だけを持つクライアント（本来は B 不可）が `/s3/B/...` に署名 GET/PUT を送り成功するかローカルフィクスチャで確認。修正は SigV4 に principal/バケットスコープを要求するか、S3 を別サービス資格情報/バケット別キーにする。

2. **Kubernetes NetworkPolicy の実効性・別名前空間/ノードからの到達性** (`deploy/k8s/base.yaml`, `internal/install/manifest.go`, `internal/runtime/k8s/render.go`)
   - CNI/k3s/k3d の NetworkPolicy 実効性、LoadBalancer の公開範囲、実際の Ingress/TLS 終端、ノードの hidepid/ユーザー分離はクラスタ依存。F-16 の runner 到達性、F-20 の平文露出、F-14 の `/proc` から bootstrap token 読取可否の確定に必要。
   - 安全な確認: 使い捨てクラスタで `kubectl exec` による DNS/NP 到達性テスト（同一 namespace の dummy Pod 2 つ）、本番相当 manifest の `kubectl get networkpolicy -A`、LoadBalancer Service の公開 IP/ファイアウォール確認。

3. **S3 presigned URL の revoke/role 変更後有効性と最大 7 日期限** (`s3.go:309-348`)
   - presigned URL は署名時点の bucket 権限を恒久的に焼き込む capability で、role/binding 剥奪後も `expires_seconds`（最大 604800 秒）まで有効。グローバル署名鍵のため revoke 機構なし。設計上許容か業務要件の確認が必要。修正は短期限（例 5 分）にして発行時に principal/権限スナップショットを埋め込む/mTLS/署名付き URL に session バインドを追加。

4. **ACME/certmagic の本番設定** (`internal/gateway/tls.go:200-240`, `control.go:595-609`)
   - `StorageDir` 未設定時は `dataDir/acme` に保存されるが、certmagic の本番 ACME ディレクトリ/HTTP-01 ポート 80 公開、アカウント鍵のファイル権限、リダイレクトは正当な外部要因。実際のドメイン/証明書検証は要確認。ソース上は `MinVersion TLS1.2` で良好。

5. **WebAuthn の user verification ポリシー** (`internal/auth/passkey.go:67-84`, `webauthn v0.18.2 login.go:203,381`)
   - passkey 設定に `UserVerificationRequired` 相当がなく、ライブラリの `session.UserVerification == VerificationRequired` 判定はデフォルト `preferred` では false。`ValidatePasskeyLogin` の userHandle 一致・credential 検証・signCount 更新は行われることをライブラリソースで確認したが、UV 必須/生体確認を要件とする環境では設定不足。所有組織の MFA 要件を確認。修正は `WithAuthenticatorSelection` で UV required、設定項目追加。
   - また `PasskeyLoginBegin` と `OIDCLoginURL` は未認証で channel/state を生成できる（F-18 の DoS 側面）。

6. **依存関係の既知脆弱性・ライセンス** (`go.mod`, `pnpm-lock.yaml`, `scripts/check-licenses.mjs`)
   - オフライン制約で OSV/npm audit 未実行。`github.com/luist18/sqlite-vec-go v0.1.0-alpha.1` はモジュール内に LICENSE ファイルが無く、`scripts/check-licenses.mjs` は pnpm 依存のみ検査して Go 依存のライセンスを検査しない。ライセンス要件/本番採用可否を確認し、Go の license check を追加すべき。
   - `go.sum`/pnpm lock は固定されているが、`Dockerfile` の base image タグ、`npm install -g pnpm@12.29.0`、`apt-get install ca-certificates`、`@cloudflare/workerd-linux-64` の取得元改ざん耐性（digest 固定なし）はレジストリ/ミラー運用に依存。

7. **制御プレーンからの外部 egress / OIDC issuer 設定** (`internal/auth/oidc.go:149`, `internal/control/control.go`)
   - 設定者（operator 以上、または admin）が `issuer_url` を内部 URL に設定した場合、制御プレーンからその URL へ HTTP リクエストが飛ぶ（SSRF/設定ミス）。設定権限者自身の行為だが admin 以外に auth config 変更権が広がっている F-08 と組み合わさる。egress 制御を DNS/NP で行うか issuer allowlist を検討。デプロイの外部 network 到達性は要確認。

8. **`X-Forwarded-Proto` 信頼による HSTS 付与** (`gateway/security.go:183-188`)
   - クライアントが `X-Forwarded-Proto: https` を送ると HSTS が付く（HTTP 実通信でも）。セキュリティ低下方向ではないが、信頼プロキシ以外のヘッダーを参照しているため将来の HTTPS 判定利用で誤用リスク。信頼プロキシ設定を導入する際に合わせて修正。

---

## 4. Low / ハードニング所見

### L-01 [Low] K8s セキュリティコンテキスト・RBAC・Pod hardening
- `internal/runtime/k8s/render.go:420-431`: OCI Pod に `runAsNonRoot`/`runAsUser` を設定せず（image デフォルトユーザー依存、root の可能性）、`ReadOnlyRootFilesystem: false` を明示。wrapper Pod も `ReadOnlyRootFilesystem` 未設定（child の `/tmp` 用途は emptyDir に分離すべき）。
- `internal/install/manifest.go:253-260`, `deploy/k8s/base.yaml`: control/isolate-runner に `readOnlyRootFilesystem`・seccomp/AppArmor なし。isolate-runner Deployment は `automountServiceAccountToken: false` も `serviceAccountName` 指定もなく、default ServiceAccount token がマウントされる（生成 RoleBinding は `motherbase-control` のみだが、不要 token は外すべき）。
- `internal/install/manifest.go:132-162`, `deploy/k8s/base.yaml:21-78`: control Role が namespace 内 `secrets`, `configmaps`, `replicasets`, `persistentvolumeclaims`, `deployments`, `services`, `networkpolicies` に CRUD を一括付与。`configmaps`/`replicasets` はコード上使っておらず、`secrets` は `motherbase-secrets`（master key/internal secret/bootstrap token）にも及ぶ。必要最小限（token Secret 名のみ等）に絞る。
- `internal/runtime/k8s/reconcile.go:301-341`: `deploymentMatches` が Pod レベル `SecurityContext`/`ServiceAccountName`/`ImagePullPolicy` を比較しないため、クラスタ側で pod 全体の securityContext が drift しても reconcile で戻らない。`applyDeployment` で desired の PodSpec 全体を比較に含める。
- `internal/runtime/k8s/render.go:738-746` / OCI image は可変タグ文字列のまま Deployment に渡され、digest pin の検証なし。OCI ワークロードの image は digest 固定を推奨。

### L-02 [Low] 供給網・インストールスクリプト
- `Dockerfile:1,9,18,21`: base image がタグのみ（`node:24.24.0-bookworm-slim`, `golang:1.27.5-bookworm`）で digest 未固定。`apt-get install ca-certificates` もバージョン未固定。最終イメージは `USER 1000:1000` で非 root だが rootfs は書き込み可能、`npm`/`node` が最終イメージに残る。
- `internal/install/install.go:212`: `curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC="--disable=traefik" sh -` を root で無検証実行。バージョン/チェックサム未固定のリモートスクリプト実行はサプライチェーンリスク。固定バージョンのバイナリ/チェックサム検証を推奨。
- `internal/install/install.go:264-280`: `kubectl get secret motherbase-secrets` が失敗（一時的な RBAC/ネットワークエラーや JSON 不正）すると、新しい master key/internal secret/bootstrap token を生成したまま `apply` し、既存 Secret を上書きする。既存データの secret 復号不能・全 Workload bootstrap token 失効による停止を招く。取得失敗時は中断し、`--rotate-secrets` 等の明示操作にする。
- `internal/install/install.go:138-146` の dry-run 出力・`201,236` の bootstrap token 表示（F-19 と同根）。

### L-03 [Low] エラー応答・内部パス・キャッシュヘッダ
- `internal/data/sqlitedb/sqlitedb.go:310-333`: `ListDatabases` が `DatabaseInfo.Path` に `.../databases/<name>.db` の絶対パスを viewer を含む human に返す。
- `internal/data/sqlitedb/auth.go:66-74`: `sqlError` は SQLite の内部エラー文字列を `CodeInvalidArgument` でそのまま返す。`internal/data/s3/s3.go:183-185` の `internalS3Error` も内部エラーをラップして返す。SQL スキーマ/パス等の情報漏洩。
- `internal/control/http.go:157-239,246-317`: `/internal/runtime/isolate/{workload}` と `/internal/runtime/pod/{workload}/bootstrap` は secrets・capability token を含む JSON を返すが `Cache-Control: no-store` を付けていない。また OIDC callback（`oidc.go:299-306`）の Set-Cookie リダイレクト応答も no-store なし。共有キャッシュ/プロキシが置かれる構成では機密応答キャッシュのリスク。`Cache-Control: no-store` を機密応答全体に付与。
- `internal/auth/passkey.go:317-319` は不明ユーザーと passkey なしユーザーで同一エラーだが、タイミング差は理論上あり（重大ではない）。
- `internal/auth/service.go:485-490`: `Authorization` が非 Bearer の場合に Cookie/perimeter 認証を試みず匿名を返す。認証バイパスではなく可用性/誤設定の挙動だが、ヘッダー混在時に Cookie が無視される点を整理。

### L-04 [Low] capability token のリプレイ・鍵再利用・設定強度
- `internal/mesh/capability.go:50-55,155-175`: `jti` を発行しているが保存/使用されておらず、15 分 TTL 内の盗聴トークン再利用を防がない。権限剥奪は最新 authorizer スナップショットで即時反映される（`CanInvoke`/`Can`）が、盗難トークンは残存 binding の範囲で有効。TTL 短縮、jti の使用済みストア（分散/メモリ）、発行時の workload 世代バインドを検討。
- `internal/control/control.go:124-133,332`: 単一 `InternalSecret` を capability HMAC 鍵、bootstrap token HMAC 鍵、S3 secret key 導出、isolate config 認証ヘッダーに兼用。用途別 HKDF 分離が望ましい。`NewCapabilityManager` は 16 bytes 以上のみで entropy 検証なし（`mesh/capability.go:60-69`）。`MOTHERBASE_INTERNAL_SECRET` に弱い値も通るため起動時強度チェック/生成を必須化。
- `internal/mesh/authorizer.go:324-329` の `validPath` は `*` を許可し、設定 path 内の `.` 等が Casbin regex で解釈される。F-10 と併せて path 構文を制限。

### L-05 [Low] その他
- `apps/web/src/screens/auth-screen.tsx:181`: OIDC ログインで `redirectTo: window.location.href`（絶対 URL）を渡しているが、サーバの `sanitizeRedirectTarget`（`internal/auth/oidc.go:54-72`）は相対パスのみ許可するため UI からの OIDC ログインが `InvalidArgument` になる。安全側に倒れているが機能不具合。相対パス（`window.location.pathname + window.location.search + window.location.hash`）へ修正。
- `internal/gateway/security.go:183-188`: `X-Forwarded-Proto` をクライアントから信頼して HSTS を付与。HSTS は TLS 時のみ本来付与し、trusted proxy 設定を導入。
- `internal/runtime/isolate/workerd.go:448-500`: `buildWorkerdConfig` は `cfg.AllowEgress` を参照せず常に `globalOutbound = "bindingsProxy"`。egress allow が機能しない（fail-closed なので脆弱性ではないが設定の意味論不一致）。allowlist egress の実装/ドキュメント整合を確認。
- `internal/runtime/isolate/wasm.go:165,194`: 同一モジュールを `ensureWasmPinned` でコンパイルした後、リクエストごとに再度 `rt.CompileModule` しており、キャッシュが実行時コンパイルに使われていない。CPU コスト増（DoS 側面は F-11/F-15 と関連）。ピン済み CompiledModule を利用する。
- `internal/auth/service.go:312-325,481-506`: `AuthenticateRequest` は Authorization ヘッダーがあると Cookie/perimeter を見ない。上述の通り主に可用性。
- `internal/runtime/pod/run.go:544-586`: 子プロセス環境は `PATH/HOME/TMPDIR` + secrets + MOTHERBASE_* に限定されており host env 漏洩はない（良好）。ただし wrapper の `MOTHERBASE_WORKLOAD_TOKEN` は同一 uid の `/proc` から読める可能性（F-10/F-14 参照）。

---

## 5. 確認できた良好な実装（False Positive 抑止のための記録）

- **パスワード**: Argon2id（64MiB, t=3, p=2, 16-byte salt）、存在しないユーザーでも dummy hash でタイミング差を抑止（`passwords.go:29-63,123-137`, `service.go:426-439`）。PHC パラメータの上限検証あり。ただし最大長・並列制御なし（F-06）。
- **セッション**: 32 bytes CSPRNG、SHA-256 ハッシュのみ DB 保存、`HttpOnly`、`SameSite=Lax`、ログインごとに新規トークン、ログアウトでセッション削除、有効期限チェック（`auth/service.go:161-232`, `store/sessions.go:24-49`）。Secure 属性と平文 HTTP は F-20。
- **API トークン**: `mb_` prefix + 8-byte id + 32-byte secret、DB は SHA-256 のみ、revoked_at を毎回確認、`CreateAPIToken`/`ListAPITokens`/`RevokeAPIToken` は `requireAdmin`、role は Casbin 経由（`auth/service.go:508-626`）。既定 role が admin（省略時）なのは意図確認推奨。
- **bootstrap token 照合**: SHA-256 + subtle.ConstantTimeCompare、SetupAdmin は mutex + ユーザー数/unique 制約でレースを抑止（`service.go:353-402`, `http.go:95-102`）。ログ出力は F-19。
- **OIDC 検証そのもの**: go-oidc による issuer/aud/exp/signature 検証、state は 32-byte ランダム単一使用、PKCE（S256）、nonce 比較、redirect 先は相対パスのみ・`//`/backslash/CRLF 拒否（`oidc.go:54-72,149-189,227-248`）。アカウント紐付けと state ブラウザ結合が F-01/F-18。
- **Cloudflare JWT**: iss/aud/exp/署名検証は go-oidc 経由。`email_verified` 未使用・全員 admin は F-09/F-17。`team_domain` は http:// も許容されるが設定検証で https 必須にすべき（低）。
- **Secrets 暗号化**: AES-256-GCM、12-byte ランダム nonce、AAD に `name\x00version` をバインド、鍵ファイル/データディレクトリ 0600/0700、`ForRuntime` は宣言 secret のみ解決、API は値を返さない（`secrets.go:181-205,235-237,335-351`, `services.go:35-90`）。秘密の PVC 露出は F-02。
- **S3 SigV4**: `host` 必須署名、HMAC 定数比較、presign の有効期限/access key/region/date 検証、canonical query ソート、512MB 上限（ただし事前読み込み F-07）、object key は SHA-256 ファイル名でパストラバーサルなし。バケット単位認可欠如は要検証 1、XSS は F-04。
- **SQLite read-only 強制**: `mode=ro` + `query_only(1)` + authorizer で ATTACH/DETACH、load_extension、writable_schema/trusted_schema/query_only/temp_store_directory/data_store_directory を拒否。ローカルフィクスチャで `PRAGMA query_only=OFF`、`temp_store_directory`、`ATTACH`、`VACUUM INTO`（authorizer は `AUTH_ATTACH` に変換）、`load_extension` が拒否されることを確認。CTE/コスト/関数上限と許可 PRAGMA は F-11。
- **パス/ファイル処理**: artifact/db/s3 の名前検証、`filepath.Base`/`path.Clean`/`EvalSymlinks`/`pathWithin`、S3 key ハッシュ、原子的 temp file（`O_EXCL`/0600→rename）、ディレクトリ 0700/0750。読み取り専用 PVC マウントなのでワークロードからの symlink 作成 TOCTOU は不可（F-02 の読み取りは別問題）。
- **Gateway**: CORS は wildcard + credentials を拒否、`Vary: Origin`、応答ヘッダーから上流の gateway ヘッダー除去、`X-Content-Type-Options` 等、プロキシで `Authorization`/`Cookie`/`x-motherbase-*` と Go 1.27 ReverseProxy Rewrite 標準の `Forwarded`/`X-Forwarded-*` を除去（Go ソース確認）。Host 固定の target URL でユーザー制御 SSRF なし。CORS/HSTS/same-origin XSS は F-03/F-20/F-04。
- **Internal invoke**: capability HMAC-SHA256 検証、method 正規化、caller==target 拒否、`X-MotherBase-Caller` のクライアント偽装除去（`invoke.go`, `proxy.go`）。パス正規化は F-10、リプレイは L-04。
- **Isolate サンドボックス前提**: workerd は minimal env（`HOME/TMPDIR/PATH` のみ）、`globalOutbound` を binding ローカルプロキシに固定、guest からの raw socket なし。wasm は wazero WASI preview1 で preopen なし・メモリ上限/context close、タイムアウト、stdout/stderr 上限。config 値は capnpQuote でエスケープ。Caveat: workerd の古いプロセス残留 F-15、runner 未認証 F-16。

---

## 6. カバレッジと未実施事項

- 実読した主要領域: `internal/auth/*`、`internal/control/*`、`internal/gateway/*`、`internal/mesh/*`、`internal/store/*`、`internal/secrets/*`、`internal/artifacts/*`、`internal/data/{kv,s3,sqlitedb}/*`、`internal/runtime/{pod,isolate,k8s,protocol}/*`、`internal/logging/*`、`internal/hostmonitor/*`、`internal/principal/*`、`internal/app/*`、`internal/install/*`、`internal/cli/*`、`internal/webui/*`、`cmd/*`、`Dockerfile`、`deploy/k8s/base.yaml`、`proto/**/*.proto`、`apps/web/src/*`（XSS sink/localStorage/window.location 等を grep 確認）、`scripts/check-licenses.mjs`、`scripts/e2e-k3d.mjs`（参照確認）、`docs/*`。
- ローカル実行は SQLite authorizer の局限フィクスチャのみ。`go test`/ビルド/サーバ起動/E2E/k3d/コンテナ実行は行っていない。
- 未実施: ネットワーク経由の依存関係脆弱性照会（OSV/npm audit）、動的ファジング、ブラウザ実行による実証、実際の k3s/k3d クラスタでの NetworkPolicy/Ingress 検証、外部 IdP/Cloudflare/Tailscale 実環境検証。これらは上記 needs-validation に記載。
- ソースだけで確認できる範囲では、前回監査ベースラインは存在しない。本レポートは網羅的完全性を主張せず、スコープ内の全サブシステムを横断した結果である。
