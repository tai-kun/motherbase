# MotherBase API / Protocol / Cross-Layer Consistency Audit (13)

- 対象: `/home/taikun/Documents/GitHub/tai-kun/motherbase`
- 観点: 契約・層間一貫性（Proto/ConnectRPC、Go ハンドラ、TS クライアント/Web UI、CLI、内部 HTTP/ランタイムプロトコル、設定スキーマ/ドキュメント、テスト）
- 実施: 読み取り専用（リポジトリ編集なし）。検証用の一時テストは `/tmp/opencode/audit-api-*` と `go test -overlay` のみ使用。レポート: `/tmp/opencode/audits/13-api-protocol.md`

## 重要度サマリ

| ID | 重要度 | 概要 |
| --- | --- | --- |
| A-01 | 高 | OIDC ログインで既存のローカル admin（email 空）に成り済ませる（subject 未紐付け） |
| A-02 | 高 | Web UI の OIDC ログインが absolute `redirect_to` を送るためサーバーに必ず拒否される |
| A-03 | 高 | CreateAPIToken の role 未指定が暗黙 admin。README の CLI 初期トークン取得手順もデッドロック |
| R-01 | 高 | 全 workload Pod / OCI Pod に control の data PVC が read-only mount され、master.key / control.db を読める |
| R-02 | 高 | k8s Service は Pod:8080 にルーティングするが pod-wrapper は 8080 を listen/転送せず、子プロセスへ port も渡さない |
| R-03 | 高 | Egress 設定の実効性が層で不整合（isolate は `AllowEgress` 未使用、空 allowlist で allow 扱い、wildcard が reconcile 失敗） |
| R-04 | 中〜高 | fast PVC 用 StorageClass `motherbase-fast` がマニフェストに存在せず、ControlOptions からも変更不可 |
| K-01 | 中〜高 | Config で受理・文書化される cron/once/queue/topic/crdt、CRDT/Topic、PITR、extensions が実装されない（M2 ロードマップとの記載差） |
| C-01 | 中 | web は connect 2.4.1、@motherbase/api/catalog は 2.4.2 で二重バンドル。`instanceof ConnectError` 等の層間不整合 |
| L-01 | 中 | runtime ログの送信バッチ上限（~6.4MB）が control の body 上限 2MiB を超え、413 を pod が黙って drop |
| P-01 | 中 | PushConfig の force が revision 競合だけでなく削除保護 transition まで迂回。保存/状態更新が非原子的。ETag が再起動で変化 |
| P-02 | 中 | Logs の limit cap/排他境界/`before_id` 単独挙動/query 対象が proto・実装・UI で不一致。Web の FATAL はサーバーが拒否 |
| P-03 | 中 | タイムスタンプ形式（RFC3339 秒 vs Nano）・空文字意味・runtime ログの無検証 timestamp が不統一 |
| P-04 | 中 | UploadArtifact 256MB / S3 HTTP 512MB / Connect PutObject 無制限と、CLI/Web の全ファイルメモリ読み込み |
| K-02 | 中 | JSON Schema に description/default が 0 件。構造のみで、サーバーが拒否する cross-field 制約を表現しない |
| U-01 | 中 | UI 全体で role による操作制御がなく、viewer/operator にも拒否されるボタンを表示。runtime/visibility ラベルも値不一致 |
| T-01 | 中 | Web/CLI テストが実サーバーと異なる値をモックし、実契約の不整合（OIDC redirect、runtime label 等）を固定化 |

---

## 1. Proto / RPC 契約と実装セマンティクス

### A-01 [高] OIDC プロビジョニングが既存ローカル admin と衝突し、OIDC ユーザーが admin 権限を得る
- 該当: `internal/auth/oidc.go:309-361`（特に 338-341, 356）、`internal/auth/service.go:385`
- 事実:
  - `SetupAdmin` は admin ユーザーを `email == ""` で作成する（`service.go:385`）。
  - `provisionOIDCUser` は `preferred_username` からユーザー名を生成し、既存ユーザーが見つかった場合 `email == "" || existing.Email == "" || EqualFold(existing.Email, email)` で既存ユーザーをそのまま返す。ロールを更新しない。
  - したがって IdP が `preferred_username: "admin"` を返すだけで、任意の OIDC ユーザーが email 空のローカル admin ユーザーとしてセッションを取得する。`sub` とユーザーの紐付けは存在しない。
  - 検証（overlay test）: ローカル `admin`（email 空, RoleAdmin）作成後に `provisionOIDCUser(ctx, "admin", "attacker@example.com", "sub-attacker", RoleViewer)` を呼ぶと同一 ID の RoleAdmin ユーザーが返ることを確認。
- 推奨: OIDC は `(issuer, sub)` で既存 OIDC ユーザーを検索・永続化する。email が空/未一致の既存ローカルユーザーへは絶対に紐付けない。`allowed_emails` によるロールは既存ユーザーに上書きしない。衝突時は拒否し、初回プロビジョニングを明示的に設計する。

### A-02 [高] Web UI の OIDC ログインがサーバーの `redirect_to` 制約と矛盾
- 該当: `apps/web/src/screens/auth-screen.tsx:181`、`internal/auth/oidc.go:54-72`、`apps/web/tests/auth-screen.test.tsx:188`
- 事実: Web は `oIDCLoginURL({ redirectTo: window.location.href })` を送る。`window.location.href` は `http://localhost:8080/...` の絶対 URL で、サーバーの `sanitizeRedirectTarget` は「先頭 `/`、`//` 不可、`IsAbs()`/`Host` 不可」を要求するため常に `InvalidArgument` になる。Web テストも `redirectTo: "http://localhost/"` を期待値として固定化している。
- 追加の設定契約不整合: `auth.builtin.oidc.redirect_url` は `validate.go:158-162` で絶対 HTTP URL とだけ検証され、サーバー固定コールバック `/auth/oidc/callback`（`internal/control/http.go:48`）との一致を検証しない。IdP 側 redirect URI とサーバー実装パスがずれても push が成功する。
- 推奨: Web は `location.pathname + location.search + location.hash`（相対）を送る。または同一 origin の absolute URL を許可する。config 検証で redirect_url の path が `/auth/oidc/callback` で終わることを確認し、PublicBaseURL との整合をドキュメント化する。Web テストを実サーバー契約に合わせる。

### A-03 [高] CreateAPIToken の role 未指定が暗黙 admin / CLI 初期トークン取得が不可能
- 該当: `internal/auth/service.go:541-548`、`proto/motherbase/v1/auth.proto:123-131`、`internal/cli/cli.go:132, 664-675`、`README.md:58-71`、`internal/auth/service.go:508-512`、`tests/acceptance/helpers_test.go:314-344`
- 事実:
  - `CreateAPITokenRequest.role == ROLE_UNSPECIFIED` のとき `role := principal.RoleAdmin` が既定になる。proto コメントには既定値の説明がなく、CLI は `--role` default `operator` を明示送信するため、CLI と RPC の既定が正反対。
  - README は `mb init` の Bootstrap token でブラウザサインイン後、`--token <token>` で CLI 操作する例を示すが、API token を作る Web UI 画面が存在しない。CLI には login/session 取り込みコマンドがない。Bootstrap token は `mbadmin_...` で、`authenticateBearer` の `strings.HasPrefix(token, "mb_")`（`service.go:509`）に一致せず API token としても使えない。`mb token create` 自体も token を要求する。受け入れテストはテストコード内で Cookie jar を使い `SetupAdmin` → `CreateAPIToken` を直接呼んで回避している。
- 推奨: ROLE_UNSPECIFIED は `InvalidArgument` にするか、既定を `viewer`/`operator` と明記して CLI/ドキュメントを統一（admin 暗黙付与は避ける）。`mb login`（パスワード/OIDC/bootstrap 交換）または Web UI の API トークン管理画面を追加し、README のクイックスタートを実手順にする。

### P-01 [中] PushConfig の force/原子性/ETag 契約の不整合
- 該当: `internal/control/config_server.go:360-365, 443-490, 461, 517-520`、`internal/configspec/validate.go:613-644`、`internal/cli/cli.go:63-71`、`proto/motherbase/v1/config.proto:22-30`
- 事実:
  - `force` は `base_revision` 競合チェックだけでなく `ValidateTransition(snap.spec, newSpec, force)` にも渡され、`deletion_protection` の解除/保護 DB 削除まで迂回する。proto コメントと CLI help（「revision conflict のとき強制」）はこれを説明しない。
  - `SaveConfig`（rev 保存）→ `SetWorkloadActiveArtifact`（workload_states 更新）→ `authorizer.Update` / `gateway.UpdateSecurity` の順で、途中失敗時に返り値はエラーだが保存済みリビジョン・workload state と in-memory `snapshot` が食い違う。reconcile エラーはログだけで成功応答になる。
  - artifact-only push（YAML 同一で active のみ変更）では store に `artifactRevisionETag(canonicalETag, snap.revision.Revision, desiredActive)` を保存するが、応答用 `newRevision.ETag` を `canonicalETag` で上書きする。再起動後の `loadInitialState` は新 revision 番号で `artifactRevisionETag` を再計算するため一致せず、ETag が再起動前後で変化する（保存時の式と再計算の revision がずれる）。ETag は revision を一意に識別しない。
- 推奨: `force` の意味を proto/CLI/設定検証で明文化（revision 競合のみか、削除保護解除も含むか別フィールド化）。SaveConfig/workload state/snapshot 更新をトランザクションまたはロールバック可能にする。ETag の保存値と応答値を統一し、再起動テストを追加。

### P-02 [中] Logs のページング・フィルタ・streaming 契約が proto / 実装 / UI で不一致
- 該当: `proto/motherbase/v1/logs.proto:18-39`、`internal/store/logs.go:72-143`、`internal/logging/service.go:51-59, 101-203`、`apps/web/src/screens/logs-page.tsx:49-66, 230-256`、`apps/web/src/_log-buffer.ts:55-65`
- 事実:
  - proto は `limit` の既定値（実装 200）と上限（実装 1000）を書かない。`after_id` / `before_id` が排他境界であることも proto に明記がなく、`before_id` のみ指定時は「境界直前の最新」ではなく「最古から limit 件」が返る（`logs.go:114-120`）。`after_id > before_id` も空結果でエラーにならない。
  - `ListLogsRequest.query` は `message LIKE` のみ検索（`logs.go:105-108`）。一方 Web の placeholder は「メッセージや属性を検索」（`logs-page.tsx:254`）、ライブ側の `matchesLogQuery` は message/source/workload/level/attrsJson を対象にする（`_log-buffer.ts:55-65`）。履歴取得はサーバー側で message だけにヒットしたものしか返らないため、属性だけに一致する履歴は表示されず、ライブと履歴で検索結果が異なる。
  - Web のレベル選択は `FATAL` を含む（`logs-page.tsx:241`）が、サーバー `normalizeLevel` は DEBUG/INFO/WARN/ERROR 以外を `InvalidArgument` にする（`logging/service.go:51-59`）。Web の `logLevelInfo` も trace/fatal を扱うがサーバー生成ログは DEBUG/INFO/WARN/ERROR のみ。
  - `WatchLogs` は `ctx.Err()`（クライアント cancel や Connect-Timeout-Ms による deadline）を `errStreamDone` として `nil` で正常終了する（`logging/service.go:107-113, 142-143, 179-181`）。ブラウザ側は通常終了でも再接続するが、deadline を正常終了と区別できない。Broadcaster はバッファ 256 超過で新エントリを黙って drop（`internal/logging/broadcaster.go:84-100`）し、WatchLogs は DB へ再問い合わせしないためギャップが回復されない。
- 推奨: proto に limit 既定/上限・境界排他・`before_id` 単独時の向き・query の検索対象を明記。query の意味を message+attrs 等へ統一するか、UI 文言を message のみに合わせる。FATAL をサポートするか UI から除去。WatchLogs の deadline/cancel と broadcaster drop 時の再同期、または heartbeat/idle timeout を設計する。

### P-03 [中] タイムスタンプ形式・空文字意味・runtime ログ timestamp の不統一
- 該当: `internal/control/config_server.go:195-200`、`internal/auth/service.go:281-286`、`internal/control/workload_service.go:23`、`internal/hostmonitor/collector.go:136`、`internal/data/kv/service.go:93-98`、`internal/data/s3/storage.go:174-182`、`internal/data/s3/s3.go:346`、`internal/control/http.go:392-402`、`internal/store/logs.go:10-12, 45-48`、`proto/motherbase/v1/auth.proto:9`、`proto/motherbase/v1/host.proto:7`、`proto/motherbase/v1/logs.proto:7`
- 事実:
  - 秒精度 `RFC3339`（auth User/APIToken、ConfigRevision.updatedAt、WorkloadStatus.updatedAt、SecretMetadata.updatedAt、Artifact.createdAt、DatabaseInfo.updatedAt、CapabilityExpiresAt）と Nano 精度 `RFC3339Nano`（HostMetrics.collectedAt、LogEntry.timestamp、KV expiresAt、S3 last_modified/expires_at）が混在。
  - 空文字の意味が proto に書かれない: User.createdAt は API token/perimeter principal では空、APIToken.lastUsedAt/revokedAt は未使用/未失効で空、KV.expiresAt は無期限で空、DatabaseInfo.updatedAt はファイル未作成で空。
  - `handleRuntimeLogs` は `protocol.LogLine.Timestamp` を検証せずそのまま保存する（`http.go:395-398`）。任意文字列やタイムゾーンずれが RFC3339 UTC を約束する proto（logs.proto:7）に反して返る。Control の slog 保存や pod の生成値は UTC Nano。
- 推奨: ワイヤー形式を RFC3339Nano または秒に統一（少なくとも各 proto フィールドに明記）。空値の意味を proto コメントへ追加。runtime ログは timestamp を parse し UTC 正規化、失敗時は 400 かサーバー時刻フォールバックする。

### P-04 [中] KV の ttl/expiry/lease バリデーション既定と proto 未記載
- 該当: `proto/motherbase/v1/kv.proto:7-72`、`internal/data/kv/service.go:83-98, 137-145, 182-184, 215, 238`
- 事実: `Set` は `ttl_seconds: 0` が無期限、負値のみ `InvalidArgument`。`LeaseAcquire/LeaseRenew` は 0/負値を `InvalidArgument`（正の値必須）。`LeaseRenewRequest.lease_id` / `LeaseReleaseRequest.lease_id` は空でも `InvalidArgument` にせず `renewed=false` / `released=false` を返す。`expires_at` は TTL なしで空、TTL ありで RFC3339Nano。proto に既定値・空値意味・lease_id 必須の記述がない。Web の KV 画面は `parseTtlInput` が空/0 を 0n にし「0 以上」と案内するため、lease に 0 を送ってサーバーエラーになる（`apps/web/src/_kv.ts:5-15`, `kv-page.tsx:193-198, 239-244`）。
- 推奨: proto に 0 の意味（KV Set 無期限 / Lease は不正）と lease_id 必須を明記し、Lease の空 lease_id を `InvalidArgument` に統一。Web の lease TTL 検証を「1 以上」に分ける。

### P-05 [中] SQLite の max_rows・命名・情報露出・エラーコード
- 該当: `proto/motherbase/v1/sqlite.proto:37-44, 70-73`、`internal/data/sqlitedb/sqlitedb.go:296-333, 369-447, 450-491`、`internal/data/sqlitedb/auth.go:66-74`
- 事実:
  - `QueryRequest.max_rows`: 0 は 500 に、>1000 は 1000 にクランプ、負値は `InvalidArgument`。proto には既定値も上限も説明がない。Web は常に 500 を送る。
  - `DeleteDatabaseRequest.name` のみ他が `database` を使っており命名不統一。
  - `ListDatabases` は `requireHuman` のみで、`DatabaseInfo.path` にサーバー絶対パスを viewer を含む全 human へ返す（`sqlitedb.go:313-327`、UI `sqlite-page.tsx:353, 409-412`）。
  - `sqlError` は SQL 構文・制約・busy 等すべてを `InvalidArgument` に畳み込み、ドライバのエラーメッセージをそのままクライアントへ返す（`auth.go:66-74`）。`Exec`/`Query` で `Internal`/`FailedPrecondition` との区別がない。
  - `DatabaseInfo.pitr` は設定値をそのまま返すだけで機能実装がない（K-01 参照）。UI は「PITR 有効」を表示する。
- 推奨: max_rows の既定/上限を proto に明記。`DeleteDatabaseRequest` を `database` に揃えるか互換を明記。`path` は公開不要なら basename か省略、権限を分離。SQL 実行時エラーのコード分類と内部詳細のサニタイズ。

### P-06 [中] S3 CreateSignedURL の未記載/無視フィールド
- 該当: `proto/motherbase/v1/s3.proto:65-78`、`internal/data/s3/s3.go:309-348`
- 事実:
  - proto コメントは method を `"GET" (default) or "PUT"` とするが、実装は `"HEAD"` も受理する。
  - `expires_seconds`: 0 が既定 900 秒、1..604800 の範囲外は `InvalidArgument`。既定値・上限は proto にない。
  - `content_type` は PUT の署名対象になるが、GET/HEAD で指定しても黙って無視される。proto に「PUT のみ」の説明がない。
  - `DeleteObject` は存在しない key でも成功する（冪等）が proto に明記なし。`CreateSignedURLResponse.expires_at` は RFC3339Nano。
- 推奨: proto コメントに HEAD 対応、既定/上限、content_type の適用範囲、DeleteObject の冪等性、timestamp 形式を明記するか、実装をコメントに合わせる。

### P-07 [中] Workload / Artifact / Secret のフィールド意味と実装のずれ
- 該当: `proto/motherbase/v1/workload.proto:15, 38-42, 59-75`、`internal/control/config_server.go:515-535, 568-573, 760-778`、`internal/control/workload_service.go:46-82, 85-120`、`internal/artifacts/artifacts.go:79-125`、`internal/store/secrets.go:65-74, 128-132`
- 事実:
  - proto の status 列挙は `"unsupported"` を含むが、実装は未対応 runtime でも status は `"error"` + message `"unsupported runtime"` を返す（`config_server.go:568-573`）。Web の `workloadStatusInfo` と概要集計は `"unsupported"` を待ち受けているが実サーバーでは出ない。
  - `WorkloadStatus.endpoint` は isolate では HTTP トリガーの route パターン（例 `/hello/*`）、トリガーなしの pod では k8s ServiceURL（`http://mb-...:80`）になり、意味が混在（`config_server.go:515-535` vs `k8s/reconcile.go:211-216`）。
  - `UploadArtifact` は同じ workload+digest の再アップロード時に既存 Artifact をそのまま返し、リクエストの `filename`/`media_type` を黙って無視する（`artifacts.go:92-102`）。CLI は送信したローカル filename を成功表示するが、サーバー応答は旧 filename/旧 media_type のことがある。proto に冪等性・優先規則の記載なし。
  - `Artifact.digest` は生の 64 hex（`sha256:` なし）で、`artifact_digests` コメントの「SHA-256 hex digests」とも一致するが、Web の fake データや `shortDigest` は `sha256:` prefix を想定している。実サーバーに `sha256:` 付き digest を渡すと `ArtifactByDigest` で NotFound になる。
  - `ListArtifactsRequest.workload` なしは全 workload の artifact を返す仕様だが proto に説明がなく、認可リソース名も `artifacts:`（空 suffix）になる（`workload_service.go:85-92`）。並び順（workload 昇順、generation 降順）も未記載。
  - `SecretMetadata.generation` と `active_version` は常に同値（`store/secrets.go:65-73, 128-132`）で、2 フィールドの意味差がない。`SetSecret` は同値でも新 version/generation を必ず作る（冪等性なし）。`_PREVIOUS` env 命名（`Name_PREVIOUS`）もドキュメントにない（`internal/secrets/secrets.go:338-350` のみ）。
- 推奨: proto コメント/実装を一致させる（status、endpoint、digest 形式、ListArtifacts 全件、Secret の generation 意味、再アップロード規則）。`sha256:` prefix を正規化受理するか完全に廃止。`_PREVIOUS` と rotation 保持世代をドキュメント化。

### P-08 [中] Auth のその他契約・エラーコード
- 該当: `internal/auth/service.go:353-402, 406-450`、`internal/auth/passkey.go:147-185, 242-287, 359-445`、`internal/auth/oidc.go:269-288`
- 事実:
  - `SetupAdmin` は `auth.mode == "perimeter"` や `builtin.password_enabled == false` でも admin とパスワードハッシュを作成する。UI は `setup_required`（builtin && count==0）でフォームを出すが、パスワード無効設定でもパスワード入力必須の SetupAdmin フォームが出て、完了後にパスワードログインは `FailedPrecondition` になる。
  - PasskeyRegistration/Login の失敗（チャレンジ不正/検証失敗/パース失敗）は `Unauthenticated` に統一されており、`RegisterFinish` の入力不正や状態不整合との区別がない。
  - OIDC の `allowed_emails` は空なら全員 viewer、非空なら一致ユーザー admin 固定。operator へのマッピングやドメイン許可はなく、設定コメント/description もない（`oidc.go:269-288`）。`email_verified` は必須チェックされるが、既存ユーザーの email 空救済が A-01 の原因。
- 推奨: SetupAdmin で `mode`/`password_enabled` を検証または明示的例外をドキュメント化。Passkey 登録完了の失敗コードを整理。OIDC のロール写像・許可ポリシーを文書化/設定可能にする。

### P-09 [低] 権限・存在漏えい・エラーコードの細部
- 該当: `internal/data/sqlitedb/sqlitedb.go:296-333`、`internal/data/s3/s3.go:187-217`、`internal/control/services.go:35-48`、`internal/control/config_server.go:104-119`、`internal/data/kv/service.go:166-240`、`internal/data/s3/s3.go:310-348`
- 事実: `ListDatabases` / `ListBuckets` は human なら viewer でも全設定リソースと S3 件数・絶対 DB パスを列挙可能。他 RPC は authorize 後の存在チェックで漏えいを避けている。`DeleteDatabase` は `requireAdminHuman`（operator 不可）だが UI はロールで無効化しない（U-01）。`RollbackWorkload` の「active artifact なし」は `NotFound` に写像され、`FailedPrecondition` との整合が曖昧。`Config.DiffConfig` の構文不正は Connect エラーでなく `valid=false + errors` 返却（proto の意図と読めるが CLI/Web のエラー表示と混在）。`GetSchema`/`DiffConfig` は viewer 可、`PushConfig` は write。エラー文字列に secret 名・workload 名・SQL ドライバ詳細が含まれ、権限のない caller でもリソース名が見える箇所は限定的だが、認可後のエラー文は情報を含む。
- 推奨: `ListDatabases` の `path` 非公開化/権限、UI のロール連動（U-01）、`DiffConfig` の API セマンティクスを proto に明文化、SQL/内部エラーのサニタイズ。

---

## 2. ConnectRPC / CORS / TS パッケージング

### C-01 [中] connect 2.4.1 と 2.4.2 の二重解決（catalog 不一致）
- 該当: `apps/web/package.json:17-18`（`2.4.1`）、`pnpm-workspace.yaml:17-22`（catalog は `2.4.2`、`minimumReleaseAgeExclude` も 2.4.2 のみ）、`packages/api/package.json:16-19`（catalog: → 2.4.2）、`pnpm-lock.yaml:320-335, 2194-2205`、`apps/web/node_modules/@connectrpc/*` → 2.4.1、`packages/api/node_modules/@connectrpc/connect` → 2.4.2
- 事実: Web は自前で 2.4.1 の `connect`/`connect-web` を持ち、`@motherbase/api` は 2.4.2 を import する。pnpm の厳密配置では両者が別モジュールインスタンスになり、`apps/web/src/_errors.ts:1` の `ConnectError` 判定（`instanceof`）が `@motherbase/api` クライアント発のエラーに一致しない可能性がある。lockfile に 2.4.1 と 2.4.2 が併存。`minimumReleaseAgeExclude` が 2.4.2 のみなのに Web だけ 2.4.1 に固定されているのは不整合。
- 推奨: `apps/web/package.json` を `"catalog:"` に統一し、pnpm lock から 2.4.1 を除去。bundler で単一インスタンスを保証する。

### C-02 [中] 既定 CORS `AllowedHeaders` に `Connect-Timeout-Ms` がない
- 該当: `internal/gateway/security.go:37-42`、`internal/configspec/canonical.go:155-167`、`internal/configspec/parse_test.go:101-113`、connect のヘッダ定義 `@connectrpc/connect/dist/esm/protocol-connect/headers.js`（`Content-Type`, `Connect-Timeout-Ms`, `Connect-Protocol-Version`, `User-Agent`）
- 事実: 既定は `Content-Type, Authorization, Connect-Protocol-Version, X-MotherBase-Token` のみ。Connect クライアントが timeout を設定すると `Connect-Timeout-Ms` を送るため、既定のままでは preflight で拒否される。`X-MotherBase-Token` はコードベースで使用していない。`Connect-Content-Encoding` 等（圧縮利用時）も未許可。CORS の `HandleCORS` は preflight 常に 204 を返し許可ヘッダなしでもブラウザ側で失敗する。
- 推奨: 既定 `AllowedHeaders` に `Connect-Timeout-Ms` を追加（必要なら Connect の encoding ヘッダも）。未使用ヘッダを削除し、既定値での preflight を受け入れテストで検証。

### C-03 [中] ストリーミング deadline / CORS / 長時間接続
- 該当: `internal/logging/service.go:107-113, 142-143, 179-181, 205-216`、`internal/control/http.go:24-46`、`internal/gateway/gateway.go:143-221`、`internal/gateway/security.go:200-237`
- 事実: Gateway の responseTracker は Flush/Unwrap を実装しストリーミングを壊さない。しかし `WatchLogs` は Connect の `Connect-Timeout-Ms` やサーバー shutdown による ctx deadline/cancel でも `nil` を返し、クライアントからは正常終了に見える。サーバー側の最大ストリーム時間・idle timeout・rate limit 対象の整理（rate limit は接続開始リクエスト単位）は明示されていない。Broadcaster のバッファ溢れ drop はクライアントへ通知されない。
- 推奨: deadline と cancel を区別して Connect エラー（DeadlineExceeded/Canceled）を返すか、正常終了のままクライアントが再接続する仕様を明文化。idle/最長接続時間、drop 時の再同期を設計する。

### C-04 [低] TS 生成物・パッケージング
- 該当: `packages/api/package.json`（`files` なし、exports は `"."` のみ）、`packages/api/src/gen/motherbase/v1/auth-pb.ts:7-8`（拡張子なし相対 import `./common-pb`）、`scripts/postprocess-generated-ts.mjs`、`.config/mise.toml:126-132`、`packages/api/.config/vite.pkg.configs.ts`（sourcemap 有効）、`packages/api/dist/index.js.map`（sourcesContent 11 ファイル埋め込み）
- 肯定的確認: 生成 TS の kebab リネーム（`_`→`-`）と import 書き換えは現行ファイル名で一致し、`proto:check` で postprocess を再実行して diff 検証する仕組みがある。`sideEffects:false` と `@__PURE__` で tree-shaking 可能。Go/TS の protobuf/Connect 生成バージョン（protoc-gen-es 2.17.0、connect-go 1.21.1、buf）は整合。
- 問題: `files` 指定がないため `pnpm pack` に `coverage/`・`.config/`・tsbuildinfo 等が混入し得る（publint 実行環境では pack 対象が広くなる）。生成 TS の import は拡張子なしで、`NodeNext` で src を直接解決する consumer には不向き（dist バンドル経由の公開は問題なし）。`createMotherbaseClients` の型・命名自体は全サービスを返しテストで検証されているが、クライアント単体テストは descriptor 確認のみで、Go サーバーとの JSON/Protobuf 実通信テストがない。
- 推奨: `package.json` に `"files": ["dist"]` を追加。生成 import の extension 方針を固定（バンドラ前提なら明文化）。TS `createMotherbaseClients` を実 Go ハンドラへ接続する契約テスト（特に int64/bigint、enum、streaming）を追加。

### C-05 [低] Connect JSON/Protobuf と CLI JSON 出力
- 該当: `internal/cli/cli.go:504-510`、`packages/api/src/gen/motherbase/v1/*.ts`、`gen/go/motherbase/v1/workload.pb.go:27-39`、`apps/web/src/_errors.ts`
- 事実: Connect-go は Connect JSON/proto/gRPC/gRPC-Web を受理し、Web は Connect JSON、Go CLI は binary proto を使うため基本互換は成立。`mb status --json` は `encoding/json` で生成 protobuf 構造体を直接 marshal するため、int64 を JSON number として出し（protojson は string）、`omitempty` で零値を落とすため proto3 JSON 契約とは異なる。TS/Web 側は BigInt を JSON で string 化するため CLI と Web の JSON 表現が異なる。
- 推奨: CLI の JSON は `protojson.MarshalOptions` か明示的な JSON DTO に統一し、Web/CLI/外部利用者の JSON 契約を一致させる。

---

## 3. 内部ランタイムプロトコル・Binding Proxy・内部 HTTP・S3

### R-01 [高] 全 workload Pod が control の data PVC を mount し、master.key / control.db を読める
- 該当: `internal/runtime/k8s/render.go:469-483`（全 runtime 共通で `motherbase-data` PVC を readOnly mount）、`renderWorkload` `render.go:311-325`、`internal/install/manifest.go:316-340`（control data PVC 名 `motherbase-data`）、`internal/store/store.go:80-88`（control.db 0600）、`internal/secrets/secrets.go:85-131`（master.key 0600）、`internal/runtime/k8s/render.go:420-431`（wrapper の UID 1000）
- 事実: k8s で生成される Deployment は go-pod/js-pod/OCI を問わず `motherbase-data` PVC を `/var/lib/motherbase` に readOnly mount する。control も同じ PVC を同じ UID 1000 で使用するため、workload の子プロセス（同一コンテナ/UID）が `/var/lib/motherbase/control.db` と `master.key` を読める。秘密情報の暗号化保存という設計（README/architecture）と矛盾し、workload が全 secret を復号可能。
- 推奨: workload Pod に control data PVC を渡さない。artifact は別途 staging/共有専用 volume か API 配信にする。必要なら wrapper と子で UID を分離し、最小ファイルだけ read-only 投影する。

### R-02 [高] pod-wrapper の HTTP ルーティング/ポート契約が成立していない
- 該当: `internal/runtime/k8s/render.go:311-325, 356-373`（containerPort 8080、Service 80→8080）、`internal/runtime/pod/run.go:42-54, 183-215`（binding proxy を `127.0.0.1:0` で listen）、`internal/runtime/pod/run.go:544-581`（子プロセス env に port なし）、`internal/runtime/protocol/protocol.go:87-99`、`internal/runtime/k8s/render.go:140-144`（gateway は k8s ServiceURL へ転送）
- 事実: Gateway は外部 HTTP トリガーを `Service:80 → Pod:8080` へ転送する。一方 `pod-wrapper` が listen するのは binding proxy の `127.0.0.1:<random>` のみで、8080 の listener も子プロセスへの HTTP 転送も存在しない。子プロセスには port を知らせる env/flag もない（`MOTHERBASE_*` に PORT なし）。子が偶然 `0.0.0.0:8080` を listen すれば動くが、protocol/ドキュメントに記載がなく、wrapper の `/healthz` も 8080 にはない。
- 推奨: 子プロセス用の固定/割当ポートを env で渡し、wrapper が 8080 で受けて子へプロキシするか、子が 8080 を listen する契約を明文化・検証する。HTTP トリガーを持つ pod の受け入れテストを実プロセスで追加。

### R-03 [高] Egress 設定の実効性・層間一貫性
- 該当: `internal/control/http.go:230-237`（`AllowEgress: !workload.Egress.IsDeny()` のみ送信）、isolate 側で `AllowEgress` 参照なし（`grep` で `internal/runtime/isolate` に使用箇所なし）、`internal/runtime/isolate/workerd.go:448-490`（`globalOutbound` は常に `bindingsProxy`）、`internal/runtime/isolate/wasm.go:126-141`（WASI preview1 は socket なし）、`internal/runtime/k8s/render.go:606-697`（allowlist は reconcile 時 DNS 解決し TCP443 のみ、`*.domain` をそのまま LookupHost）、`internal/configspec/egress.go:117-149` / `validate.go:359-374`（空 allowlist と `*.example.com` を受理）
- 事実:
  - isolate へ allowlist のホスト一覧は渡されず、`AllowEgress` フィールド自体が isolate 実装で未使用。workerd は `egress: allow` でも全 fetch が binding proxy に行き、外部 aws/API へ出られない（テストも `workerd_test.go:215` で「public internet fetch は binding proxy のみ」を確認）。wasm は socket なし。
  - `egress: []` は canonical で `mode=allowlist, allowed=[]` になり、`IsDeny()==false` なので `AllowEgress: true` になる。k8s は空 allowlist で DNS+control のみ（deny 相当）となり、層間で逆の挙動。将来 AllowEgress を実装すると allow-all になる危険。
  - `validate.go:669-690` は `*.example.com` を許可するが、`resolveAllowlist`（`render.go:655-697`）は `*.example.com` を DNS 問い合わせして失敗し reconcile エラー。allowlist のポートは 443 固定・DNS 解決結果を固定化（TTL なし）。
- 推奨: IsolateRuntimeConfig に allowlist を渡し、workerd の outbound で実際に適用するか、isolate の egress は未対応と明記して設定を拒否。空 allowlist は deny として扱う。wildcard/ポート仕様を validate と render で一致させ、reconcile 時に解決失敗を設定エラーにする。

### R-04 [中〜高] fast StorageClass 不在・PVC/StorageClass 設定の到達不能
- 該当: `internal/runtime/k8s/render.go:35, 532-574`、`internal/install/manifest.go:61-74`（StorageClass 生成なし）、`deploy/k8s/base.yaml`（StorageClass なし）、`internal/app/control.go:221-233`（ControlOptions に StandardStorageClass/FastStorageClass/GPUResourceName/DataPVC/ControlPlanePort を渡さない）、`internal/control/control.go:60-82`（Options には存在）
- 事実: 既定で fast tier の PVC は `storageClassName: motherbase-fast` を指定するが、install manifest / base.yaml は StorageClass を作成しないため PVC が Pending になる（`docs/architecture.md:161` の sample が `tier: fast`）。ControlOptions/cmd から StorageClass・DataPVC・GPU resource 名等を注入する経路がない。`k8s.Reconcile` の `applyPVC`（`reconcile.go:485-517`）は既存 PVC の StorageClass/size 変更を反映しない（metadata の annotation/label のみ）ため、config の volume tier/size 変更が成功応答でも実 PVC に反映されない。
- 推奨: install manifest で StorageClass を作成するか既存 class を既定にする。ControlOptions/CLI/env で class を設定可能にして `control.New` へ渡す。既存 PVC の不変項目変更を検出して FailedPrecondition にするか再作成ポリシーを定義。

### R-05 [中] Pod runtime ログのバッチ上限不一致・timestamp 無検証・drop
- 該当: `internal/runtime/pod/logs.go:18-24, 125-150`（最大 100 行 × 64KiB、タイムアウト 5s、失敗時 drop）、`internal/control/control.go:52-55`、`internal/control/http.go:355-426`（body 2MiB、エントリ上限 1000、message 64KiB、timestamp 無検証）
- 事実: pod の最大バッチは 100 行 × 最大 64KiB = 約 6.4MiB で、control の `runtimeLogBodyMaxBytes = 2MiB` を超え得る。control は 413 を返し、pod の `send` は非 2xx を debug ログだけ出して再送しない。control は `len(batch.Entries) > 1000` を上限にするが pod は 100 までなので未使用気味。message をバイト単位で切り詰め UTF-8 を壊し得る。`stream` が `"stderr"` 以外（例: `"stdout"`/不正値）はすべて INFO に写像。`Timestamp` は任意文字列のまま保存（P-03）。
- 推奨: 送信側で body サイズ上限を守る（バッチを分割/送信前に size 計算）し、control と送信側の上限を共有定数化。失敗時の再試行・バックプレッシャーを追加。timestamp の RFC3339 parse + UTC 正規化、level/stream の検証、rune 境界切り詰め。

### R-06 [中] Isolate/Pod リソース・タイムアウト・OCI 契約
- 該当: `internal/control/http.go:216-237`（MemoryLimitBytes のみ resources.memory から、TimeoutMs=30000、MaxResponseBytes=4MiB 固定、Env 空）、`internal/runtime/isolate/wasm.go:106-108`（wasmMaxPages=4096=256MiB cap）、`internal/runtime/isolate/server.go:33-48, 121-129`、`internal/app/pod.go:93-97` + `internal/runtime/pod/run.go:496-498`（MemoryLimitBytes 既定 256MiB）、`internal/runtime/k8s/render.go:311-325, 394-409, 434-461`（pod wrapper に `MOTHERBASE_MEMORY_LIMIT_BYTES` 未設定、OCI は container.Command なし）
- 事実:
  - `resources.cpu` は isolate へ渡されず未実施。isolate の timeout は 30s 固定、max response 4MiB 固定で設定不可。wasm は 256MiB 超の memory 設定を 256MiB に切り詰める。
  - pod-wrapper の memory monitor は常に既定 256MiB（`MOTHERBASE_MEMORY_LIMIT_BYTES` を k8s render が設定しない）。container の memory limit は `resources.memory` で設定されるため、両者が食い違う（512Mi 設定でも wrapper が 256MiB で kill、128Mi 設定では container OOM が先）。
  - OCI pod は wrapper を実行せず（`container.Command` 未設定）、secret 値・binding env・capability token の注入は bootstrap を自分で呼ぶ実装が必要だが、ドキュメント architecture:50 は「OCI でも同等の環境変数・NetworkPolicy を適用」と記載。NetworkPolicy は生成されるが、OCI コンテナは `MOTHERBASE_WORKLOAD_TOKEN` などの bootstrap token と data PVC を受けるだけで、binding env / secrets の解決機能を持たない。
  - k8s `renderSecurityContext(!isOCI)` は OCI で `RunAsNonRoot` を設定しない。
- 推奨: CPU/タイムアウト/レスポンス上限を設定モデルに載せるか、制約を文書化。pod-wrapper に memory limit env を render から注入し、container limit と一致させる。OCI の wrapper 相当エントリポイントまたは secrets/binding 注入方式を設計・文書化し、securityContext を揃える。

### R-07 [低〜中] Binding proxy / 内部 HTTP 契約の細部
- 該当: `internal/runtime/protocol/protocol.go:36-100`、`internal/runtime/pod/proxy.go:142-190`、`internal/runtime/isolate/proxy.go:113-175`、`internal/control/http.go:157-353`、`internal/control/routing.go:120-145`
- 肯定的確認: 内部 runtime パス（`IsolateConfigPath`, `PodBootstrapPath`, `PodRefreshPath`, `LogsPath`）、ヘッダ（`X-MotherBase-Internal-Secret`, `X-MotherBase-Workload-Token`, `X-MotherBase-Workload`, `X-MotherBase-Artifact-Digest`）、JSON フィールドタグ（`artifact_digest`, `artifact_rel_path`, `binding_names`, `gateway_url`, `capability_token`, `capability_expires_at`, `refresh_after_seconds`）は control ↔ isolate/pod ↔ k8s manifest で一致。Digest query は `url.QueryEscape` ↔ `Query().Get` で一致。S3 `/s3/` presign パスと baseURL も通常構成で一致。
- 問題点:
  - Binding proxy は tail が空でも gateway の `/` へ転送する（`/bindings/<NAME>` 直呼びで UI 取得）。サービス binding の呼び出し URL 規約（`<bindingURL>/internal/invoke/<target>/<path>`）は protocol.go のコメントに記載がなく、workload 開発者向け契約が不足。
  - Pod の `MOTHERBASE_CAPABILITY_TOKEN` は初期 token 固定で、wrapper が内部更新しても子プロセスの env は更新されない。子が binding proxy を経由せず gateway を直接叩く場合 15 分で Unauthorized。`run.go:37-41` のコメントには「initial bootstrap token」とあるが protocol/ドキュメントに明記なし。
  - Control `validateHTTPURL` は PublicBaseURL に path を許容するが `s3.New` は path 付き base URL を拒否して起動失敗（`internal/app/control.go:435-454`, `internal/data/s3/s3.go:66-72`）。リバースプロキシ配下の subpath 運用ができない。
- 推奨: service binding 呼び出し規約を protocol.go/docs に明記。子プロセス向け gateway 直接利用の token refresh 手順または「binding proxy 経由必須」を明記。PublicBaseURL の path 扱いを統一（S3 側対応か control 側検証）。

### R-08 [低] deploy/k8s/base.yaml と install manifest の細部
- 該当: `deploy/k8s/base.yaml:162-163, 195-203`、`internal/install/manifest.go:61-74, 305-316`
- 事実: `base.yaml` の `MOTHERBASE_PUBLIC_URL` は `http://localhost:8080` だが Service は LoadBalancer 80 で、直接適用すると S3 presigned URL が実公開 URL とずれる。control の readinessProbe は `/healthz` で、実装されている `/readyz`（`internal/control/http.go:136-146`）を使っていない。install manifest も同様に `/healthz` readiness。`base.yaml` は参照用とのコメントはあるが S3/OIDC の URL 契約に影響。
- 推奨: base.yaml/install の readiness を `/readyz` にし、PublicURL/port を Service と整合させる。

---

## 4. Config Schema / ドキュメント / 実装サポート

### K-01 [中〜高] 設定で受理・文書化されるが実行時に未実装の項目群
- 該当: `internal/configspec/types.go:155-196`、`internal/configspec/validate.go:400-445`、`internal/control/routing.go:85-145`、`internal/runtime/k8s/render.go:265-285`、`internal/configspec/validate.go:249-263`、`docs/architecture.md:52-63, 93-163`、`docs/features.md:16-22, 26-31, 32-39`、`docs/roadmap.md:19-23`、`README.md:13-16`
- 事実:
  - Trigger の `cron` / `once` / `queue` / `topic` / `crdt` は validate で受理され schema/canonical に載るが、`routing.go` は `Type == "http"` のみ処理、k8s render は CronJob/Job を作らず、queue/topic/CRDT を実行するエンジンも存在しない。
  - `crdts` / `topics` は設定・schema・canonical に存在し、`mesh/authorizer.go` は `crdts`/`topics` binding をリソース文字列に変換するが、CRDT/Topic の Connect サービス・WebSocket・Engine は未実装。`crdts.*.auth_hook` と `topics.*.allow_publish_from/allow_subscribe_from` の参照先は validate されず、`docs/architecture.md:110-120` の sample（`search-indexer`, `notifier` は存在しない workload）もそのまま Parse 成功する（overlay test で確認）。
  - `databases.*.pitr: true` は `ListDatabases` の `DatabaseInfo.pitr` に echo されるだけ（`sqlitedb.go:317-323`）で PITR/WAL archive 実装なし。Web は「PITR 有効」を表示（U-04）。
  - `databases.*.extensions` は `ListDatabases` に echo されるだけ。sqlitedb は常に FTS5 を登録し `sqlite-vec-go` を blank import しており（`sqlitedb.go:19-23, 257-263`）、設定された extensions で有効/無効は制御できない。
  - `docs/roadmap.md` では CRDT/PITR/event queue 等は M2 とされているが、README/features/architecture は現在の主な特徴として記載し、`motherbase.yaml` のサンプルもこれらを有効値として使う。ユーザーは push に成功するが何も起きない。
- 推奨: M1 として未実装の設定は validate で拒否（「not supported in this release」）するか、schema/doc に experimental/M2 と明記。`auth_hook`/topic 参照先を validate し、サンプル config を実行可能な機能のみに修正。PITR/extensions は実装されるまで echo/UI 表示しない。

### K-02 [中] JSON Schema が構造のみで、既定値・説明・意味検証を表現しない
- 該当: `internal/configspec/schema.go:10-26`、`internal/configspec/types.go`、`internal/configspec/egress.go:169-184`、`internal/configspec/canonical.go:124-297`、`internal/configspec/validate.go:65-715`
- 事実（`./dist/mb schema` / overlay test で確認）:
  - 生成 schema は 12775 bytes 中 `"description"` 0 件、`"default"` 0 件。`EgressPolicy.JSONSchema` の description も出力に現れない。`project.env` 既定 prod、`auth.mode` builtin、`auth.builtin.password_enabled` true、`gateway.tls.mode` off、`gateway.cors.*` 既定、`visibility` protected、`egress` deny、`replicas` 1、database `type: sqlite` / extensions、volume 既定、`deploy` 設定等が schema から分からない。
  - サーバーの `Validate` が拒否する cross-field 制約（oci は image 必須/artifact 不可、非 oci は artifact 必須、bindings の参照先存在、allow_requests_from の参照先と重複、volumes の isolate 禁止、OIDC redirect_url と callback path、database extensions enum 等）は schema に表現されない。エディタ補完/検証だけでは push 可能な設定を保証できない。
  - `EgressPolicy` の array branch は任意文字列を許可し、実装の wildcard 問題（R-03）や host 形式を schema で防げない。
- 推奨: 各フィールドに jsonschema description/default/例を追加し、description が消えないことを schema_test で検証。可能な範囲で cross-field を schema の allOf/if-then または CLI の local validate に寄せる。`mb schema` と `GetSchema` と docs の三者を同一生成物から検証する。

### K-03 [中] 設定検証と実装の境界不整合（wildcard / allow_requests_from / route / TLS / egress）
- 該当: `internal/configspec/validate.go:51-53, 198-205, 304-328, 558-585, 669-706`、`internal/mesh/authorizer.go:234-267, 283-322`、`internal/control/routing.go:147-183`、`internal/gateway/gateway.go:264-289`、`internal/control/control.go:448` / `config_server.go:473-482`
- 事実:
  - `allow_requests_from[].app: "*"` は「unknown workload "*"」として拒否される（wildcard 不可の明示なし）。一方 methods は `^[A-Z*]+$` で `"P*ST"` のような途中 `*` を受理し、Casbin の `p.method == "*"` は完全一致のみなので決してマッチしない設定が通る。paths も `/` 始まりのみで Casbin keyMatch2 構文を検証しない。
  - HTTP trigger route は `/` 始まりのみ検証し、gateway の reserved prefix（`/auth/`, `/motherbase.v1.`, `/s3/`, `/internal/`, `/assets/`, `/healthz`, `/readyz`, `/`）と衝突する route を拒否しない。設定は成功するが外部から到達不能。
  - `gateway.tls` は config で変更可能で PushConfig が成功するが、TLS 設定は `control.New` 時に `tlsConfigFromSpec` で取得され `gateway.Serve` へ渡されるだけで、push 後は再起動まで反映されない（`internal/control/control.go:448, 595-609`, `internal/app/control.go:238-250`）。
  - `gateway.cors.max_age_seconds` は 0 で「既定 600」と「明示 0（無効）」の区別を `maxAgeSecondsSet` で持つが、schema/ドキュメントは既定を示さない。`Validate` の CORS wildcard/credentials チェックと `gateway/security.go:118-124` の同一チェックが二重。
- 推奨: wildcard 仕様を決定し validation/Casbin/UI/docs を一致。method ワイルドカードは完全 `*` のみ許すなど厳密化。reserved route を validate で拒否。TLS の live 再適用または「要再起動」を API レスポンス/ドキュメントで明示。route overlap は `/*` と具体パスの包含も検査する。

### K-04 [低] docs/tech_stack.md と依存実装の乖離
- 該当: `docs/tech_stack.md:9-19, 24-38`、`go.mod`、`package.json`
- 事実: `chi`, `coder/websocket`, `reearth/ygo`, `watermill`, `robfig/cron`, OpenTelemetry, `ui-sdk`, TanStack Solid, `@dschz/solid-flow` 等が採用技術として記載されるが go.mod/package.json に存在しない（roadmap の将来項目や未実装）。`docs/roadmap.md` には M2/M3 と書かれているものの、README の主な特徴/architecture とも混在し、実装範囲の判断を誤らせる。
- 推奨: 現行実装の tech stack と roadmap の予定を明確に分離し、README の「主な特徴」に未実装を現在形で書かない。あるいは実装計画の issue リンクを付ける。

---

## 5. CLI ↔ API ↔ UI ↔ テスト契約

### U-01 [中] UI のロール制御なし・ラベル変換の実値不一致
- 該当: `apps/web/src/_labels.ts:183-226`、`apps/web/tests/labels.test.ts:207-258`、`apps/web/src/screens/shell.tsx:101-107`、各画面（config/workloads/sqlite/secrets/kv/s3）、`internal/mesh/authorizer.go:180-188`、`internal/control/config_server.go:760-778`
- 事実:
  - Web は `Role` を表示にしか使わず、viewer/operator の操作を隠す・無効化する分岐がない。viewer でも ConfigPage の反映、Secrets の保存/削除、SQLite の Exec/Delete、S3 の Upload/Delete、KV の Set/Delete/Lease、Workloads の Rollback ボタンが表示され、サーバーで `PermissionDenied` になる。さらに `DeleteDatabase` は admin human 限定なのに UI はロールを見ない。
  - `runtimeLabel` は `wasm` / `container` / `process` / `static` を変換するが、サーバーの値は `js-isolate` / `wasm-isolate` / `go-pod` / `js-pod` / `oci-pod`。実値は全て default に落ちて英語生文字列表示になる。`visibilityLabel` は `private` を変換するがサーバー値は `protected` で、`protected` は英語のまま表示される。Web テストは `runtime: "wasm"`, `visibility: "private"` というサーバーが返さない fake 値で検証しており、この不一致を隠蔽している。
  - `workloadStatusInfo` は `unsupported` 用ラベルを持つがサーバーは `status="error"` + message を返す（P-07）。
- 推奨: ロールに応じた UI の read-only 化/ボタン非表示を共通化し、サーバーの RBAC と table-driven に一致させる。runtime/visibility のラベルマップを実値（`js-isolate` 等）に修正し、テストデータも実サーバー値にする。`unsupported` をサーバーが返すか UI から削除。

### U-02 [中] Web UI の設定競合判定・KV TTL・SQLite PITR 表示
- 該当: `apps/web/src/_errors.ts:60-63`、`apps/web/src/screens/config-page.tsx:196-203`、`internal/control/config_server.go:363-365, 381-383, 377-379`、`apps/web/src/screens/kv-page.tsx:193-198, 239-244`、`apps/web/src/_kv.ts:5-15`、`apps/web/src/screens/sqlite-page.tsx:360-367, 419-421`、`apps/web/src/screens/logs-page.tsx:230-256`
- 事実:
  - `isConflictError` は `FailedPrecondition` を含む。サーバーは削除保護 transition 拒否、OCI への artifact 指定、artifact 未発見にも `FailedPrecondition` を使うため、Web はこれらを「設定が競合しました。CLI など別の操作でリビジョンが更新されています。最新を再読込」と誤表示する（実際は設定内容の問題）。
  - KV の lease TTL は UI が「0 以上」を許し `parseTtlInput("0")` → 0n を送るが、サーバーは lease に 0 を `InvalidArgument` とする。
  - SQLite 画面は `pitr` が true なら「PITR 有効」と表示するが、サーバーは設定 echo のみ（K-01）。
  - Logs は FATAL フィルタ送信と query の attrs 検索前提（P-02）。
- 推奨: Web の conflict 判定を `Aborted`（本当の revision 競合）に限定し、`FailedPrecondition` は内容エラーとして表示。KV lease は 1 以上必須としてクライアント検証。PITR/未実装機能を UI で有効と表示しない。FATAL/query 文言を P-02 の決定に合わせる。

### U-03 [中] CLI と API の契約差・エラー/非原子性
- 該当: `internal/cli/cli.go:359-466, 557-585, 690-724, 495-528`、`internal/cli/format.go:31-51`、`internal/cli/client.go:22-45`、`internal/control/config_server.go:330-505`
- 事実:
  - `runPush` はローカルで `configspec.Parse` 後、artifact を全件アップロードしてから `PushConfig` を呼ぶ。Push が validation/transition/競合で失敗してもアップロード済み artifact は残る（orphan、世代が増える）。`--dry-run` は DiffConfig のみで upload しない点は正しい。
  - artifact を `os.ReadFile` で全件メモリに読み込み、`HTTPClient` は 2 分タイムアウト。256MB 上限を事前チェックせず、ファイルサイズ超過は送信中にサーバーの `ResourceExhausted` になり、メモリも消費する。
  - `PushCmd.Force` の help は「revision conflict を強制」だがサーバーは deletion_protection transition も迂回（P-01）。`runPush` は server 応答の `artifact` の filename/media_type を表示せず、ローカル値を表示。
  - `mb artifacts list` は `workload` 必須 arg だが、サーバーは空で全 workload を返せる。
  - `mb status --json` は protojson ではなく encoding/json（C-05）。
  - CLI の `writeError` は Connect エラーコードと raw message を表示し、SQL ドライバエラー等の内部詳細がそのまま出る（P-05）。CLI bearer interceptor は unary のみで、将来 streaming RPC を追加すると認証ヘッダが付かない。
- 推奨: push を「検証/diff → サーバー側一時領域または artifact 登録/activate」の順序にする、または失敗時に orphan を明示/掃除。artifact サイズ上限を読み込み前に検証し stream upload を検討。CLI の force/JSON/artifact 引数/エラー表示を API 契約に合わせる。auth interceptor を streaming 対応にする。

### U-04 [低] CLI テスト・Web テストのモックが実契約から乖離
- 該当: `apps/web/tests/_fake-clients.ts:218-260, 263-329`、`apps/web/tests/labels.test.ts:207-258`、`apps/web/tests/auth-screen.test.tsx:117-119, 142-189`、`internal/cli/cli_test.go:180-300, 474-535`、`tests/acceptance/*_test.go`
- 事実:
  - Web fake clients は `runtime: "wasm"`, `visibility: "private"`, digest `sha256:` prefix, `capacity` 等サーバー実値と異なる値を多用。fake の `oIDCLoginURL` モックとテスト期待値は absolute redirect を固定化（A-02）。`logLevelInfo` テストは trace/fatal を検証し、実サーバー拒否と整合しない。`errors.test` も FailedPrecondition を conflict として期待（U-02）。
  - CLI テストは Connect fake backend の応答を返すのみで、実サーバーの状態遷移/エラー/ETag/削除保護/force を検証しない。受け入れテストは Go クライアントのみで、レート制限を `enabled: false`、CORS をカスタム値、allow_requests_from を wildcard なしで構成するため、既定値・TS クライアント・Web UI・OIDC UI・pod HTTP ルーティング等の契約不整合を検出できない。
- 推奨: Web テストの fixture をサーバー出力形式（実 enum 文字列、生 hex digest、相対 redirect）に統一。CLI テストに実 `control.Server` を httptest で立てる統合ケースを追加（既存 acceptance helper を共有）。TS クライアント → Go サーバーの契約テストと既定 CORS/レート制限のテストを追加。

---

## 検証メモ（実測）

- `docs/architecture.md` の YAML サンプル: overlay test で `configspec.Parse` 成功（2019 bytes に canonicalize）。ただし `crdts`/`topics`/`pitr`/`queue` trigger は未実装、`search-indexer`/`notifier`/`auth_hook` は未検証のまま受理。
- Egress 空 allowlist: `egress: []` → `mode="allowlist", allowed=[], IsDeny=false`、control の `AllowEgress=true`。
- Config 受理検証: `allow_requests_from.methods: ["P*ST"]` は成功、`app: "*"` は「unknown workload」で失敗、`oidc.redirect_url: https://other.example/callback` は成功、`replicas: 0` は失敗。
- JSON Schema: 12775 bytes、`"description"` 0 件、`"default"` 0 件。root/struct の `additionalProperties: false`、egress の `oneOf` は存在。
- OIDC: overlay test で `provisionOIDCUser` がローカル admin（email 空）と同一 ID を返すことを確認。`sanitizeRedirectTarget("http://localhost/#/overview")` は拒否、`"/#/overview"` は受理。
- 依存: `apps/web/node_modules/@connectrpc/connect` は 2.4.1、`packages/api/node_modules/@connectrpc/connect` は 2.4.2 を指す symlink を確認。lockfile に両方存在。
- パッケージ: `packages/api/dist/index.js.map` は sourcesContent 11 件を保持。生成 TS は kebab リネーム済み。

## 推奨対応順序（要約）

1. A-01（OIDC 成り済まし）、A-02（Web OIDC 不能）、A-03（API token 既定 admin / 初期取得不能）。
2. R-01（workload から master.key 読み取り）、R-02（pod HTTP ルーティング）、R-03（egress）。
3. R-04（fast StorageClass/PVC）、R-06（memory/resource/OCI）、R-05（ログ batch drop）。
4. P-01（PushConfig 原子性/force/ETag）、C-01（connect 版統一）、C-02（CORS）、K-01/K-02（未実装設定の拒否・schema 説明）。
5. U-01/U-02/U-03 とテスト契約の整合。
