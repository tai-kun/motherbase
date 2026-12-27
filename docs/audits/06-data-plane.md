# 06 Data Plane 監査レポート（Shared SQLite / KVS・Lease / S3 互換ストレージ）

- 対象: `internal/data/sqlitedb`、`internal/data/kv`、`internal/data/s3`、`internal/configspec` の database/kv/bucket 型・検証、`internal/control` の配線・設定反映、`internal/secrets` / `internal/artifacts` / `internal/store` との永続化共存、`proto/motherbase/v1/{sqlite,kv,s3,config}.proto`、各テスト。
- 方法: リポジトリは読み取り専用のまま、`/tmp/opencode/audit-data-repo` にコピーして `go test` と追加の adversarial scratch テスト（`/tmp/opencode/audit-data-*`）を実行。既存テストは全件成功（`CGO_ENABLED=0` の pure Go ビルドで確認）。以下の所見は、特記ない限り scratch テストで再現済み、またはコード上の経路が一意に確認できるもの。
- 重大度: **High** = 共有データの整合性・認可境界・可用性を跨利用者で破壊可能、**Medium** = データ損失/情報漏洩/機能不整合/DoW の現実的経路、**Low** = 限定条件・防御強化・仕様整合。

## サマリ

| ID | 重大度 | 所見 | 主要箇所 |
|---|---|---|---|
| SQL-1 | **High** | `PRAGMA query_only=''` で authorizer を素通りし、RO Query が temp schema に書き込み・本テーブルをシャドウできる | `internal/data/sqlitedb/sqlitedb.go:266-293, 401-409` |
| SQL-2 | **High** | `BEGIN`/`BEGIN IMMEDIATE`/`SAVEPOINT` が接続プールに残留し、別利用者の書き込みが未コミット Tx に巻き込まれる。RO `BEGIN`+SELECT はスナップショットを固定し stale read と WAL 肥大化を起こす | `internal/data/sqlitedb/sqlitedb.go:401-405, 471-475`、`sql.go:18-40` |
| SQL-3 | Medium | PRAGMA 拒否リストが不足。RO で `hard_heap_limit` による panic、`busy_timeout=0` 等の接続状態汚染、RW で `foreign_keys=OFF` が後続の全書き込みに持続 | `internal/data/sqlitedb/sqlitedb.go:266-293` |
| SQL-4 | Medium | JSON 数値の int64 超えが黙って float 化（精度損失）、SQLite の Inf が `null` に変換、出力サイズ/クエリコスト上限なし | `internal/data/sqlitedb/sql.go:118-134, 183-187`、`sqlitedb.go:420-438` |
| SQL-5 | Medium | `DeleteDatabase` と実行中接続の競合（待機なしで Close/ファイル削除）、設定削除時のプール未クローズ、DB ファイル残存・再追加で復活 | `internal/data/sqlitedb/sqlitedb.go:159-174, 494-534` |
| CFG-1 | Medium | `deletion_protection` は API/設定 push で実装済みだが、`force` が revision conflict 回避と保護解除を兼用。設定からの削除はファイルを消さず API 削除不能な orphan になり、再追加でデータ復活 | `internal/control/config_server.go:360-365`、`internal/configspec/validate.go:615-645`、`sqlitedb.go:494-534` |
| CFG-2 | Medium | `pitr: true` は検証・保存・表示されるが PITR/WAL アーカイブ実装が一切なく黙って受理 | `internal/configspec/types.go:144`、`validate.go:215-230`、`sqlitedb.go:322` |
| KV-1 | Medium | 制御プレーン配線で `JanitorInterval` 未設定＝本番は期限切れ掃除なし。期限切れ entry/lease がアクセスされるまで残留し、`fences` は janitor 有効でも永久に残る。namespace 削除でもデータ/lease が残存 | `internal/control/control.go:380-391`、`internal/data/kv/kv.go:74-101, 138-159, 236-262` |
| KV-2 | Medium | fencing token はプロセス再起動で 1 にリセット、namespace 再追加では旧状態保持、int64 overflow で負値に巻き戻る。Close 後も操作可能 | `internal/data/kv/kv.go:120-128, 248-249` |
| S3-1 | Medium | 無効 UTF-8/制御文字キーが JSON/XML で U+FFFD に化け、metadata と hash が不一致になり一覧から削除不能・orphan 化 | `internal/data/s3/storage.go:75-98, 101-123`、`http.go:123-156` |
| S3-2 | Medium | 本番は `/s3/` を `http.ServeMux` にマウントするため、`.`/`..`/重複スラッシュ/先頭スラッシュを含むキーの presigned URL が 307 redirect され署名不一致で取得不能 | `internal/control/http.go:24-58`、`internal/gateway/gateway.go:264-288` |
| S3-3 | Medium | object と meta を別ファイルで順次 rename、fsync なし。途中失敗/クラッシュで新 content + 旧 ETag/Size/ContentType、orphan meta（一覧に出るが Get 404）、orphan object が発生 | `internal/data/s3/storage.go:46-99, 125-135, 143-171` |
| S3-4 | Medium | object/body を全量メモリへ読込。未認証の header auth で `X-Amz-Content-Sha256` 欠落時に署名検証前に最大 512 MiB 読込。HEAD も全量読込、Connect は read max なし | `internal/data/s3/sigv4.go:389-431`、`storage.go:101-123`、`http.go:158-193`、`control/http.go:41-46` |
| S3-5 | Medium | List は `max-keys`/continuation 等を無視し、1000 件超でも全件返却・`IsTruncated=false`・`MaxKeys=1000` 固定。全 meta をメモリに読みソート | `internal/data/s3/http.go:123-155`、`storage.go:143-171` |
| S3-6 | Medium | bucket 設定削除はデータを orphan 化するだけで削除 API/GC なし。再追加で旧 object が復活 | `internal/data/s3/s3.go:136-146`、`storage.go` |
| S3-7 | Low | presigned URL に未来日付の skew 検証なし、重複 `X-Amz-Signature` を許容、署名対象ヘッダの順序/重複検証なし。presigned URL は発行主体の認可失効後も最大 7 日有効 | `internal/data/s3/sigv4.go:264-318, 124-165`、`s3.go:310-348` |
| S3-8 | Low | 共有 static S3 鍵で HTTP 経路はバケット単位認可なし、Connect エラーで OS パス漏洩、DataDir fallback で 0700 にならない場合あり、symlink 追従、`writeFileAtomic` 非 fsync、`-journal` の chmod 漏れ | `internal/control/control.go:129-166, 395-405`、`s3.go`、`storage.go:46-73` |
| MISC-1 | Low | SQLite の `extensions` 宣言は実効性なし（常に FTS5/vec 有効）。SQLite エラーはすべて InvalidArgument、ListDatabases は絶対パス公開。KV/S3 の Close や namespace 認可は概ね良好だが運用上の制約あり | `internal/data/sqlitedb/sqlitedb.go:20-23, 257-263, 66-75`、`validate.go:225-229` |
| MISC-2 | Low | 共有 DataDir のディスク容量を SQLite/S3/KV/制御 DB/artifact が共有。クォータ・GC・バックアップなし | `internal/control/control.go`、`internal/store`、`internal/artifacts` |

---

## High

### SQL-1: `PRAGMA query_only=''` による authorizer バイパスと RO 接続の temp schema 汚染

- **該当箇所**: `internal/data/sqlitedb/sqlitedb.go:266-293`（`authorizer`）、`sqlitedb.go:401-409`（Query）、`sqlitedb.go:243-255`（RO pool）、`sqlitedb.go:213-227`（DSN）。
- **確認した挙動**: `authorizer` は `AUTH_PRAGMA` で `name4th == ""` を「引数なしの読み取り」とみなし無条件 `AUTH_OK` を返す。SQLite は `PRAGMA query_only=''` のように**空文字列引数**を渡しても authorizer の第 4 引数が空文字列になるため、`deniedPragmas` の判定に到達しない。実測:
  - `QUERY PRAGMA query_only=''` → `err=nil`、直後の `PRAGMA query_only` が `[[0]]`。
  - 続けて `CREATE TEMP TABLE shadow(x)`、`INSERT INTO temp.shadow VALUES('fake')` が成功。
  - `CREATE TEMP TABLE docs(x)` で本テーブル `docs` を shadow し、以降の `SELECT x FROM docs` が同じ pooled RO 接続で `[["fake-doc"]]` を返し続ける（`main.docs` は `[["real"]]` のまま）。`CREATE TEMP TRIGGER ... ON main.docs` も作成成功。
  - 本 DB への書き込みは `mode=ro` により `attempt to write a readonly database` で拒否されるが、temp DB は書き込み可能。
- **シナリオ**: read 権限のみの Viewer / capability reader が `Query` で空文字列 PRAGMA を送る。単発の読み取り権限で、資格情報不要のままサーバ側の接続セッションに temp table/trigger を永続化させる。以後、同じ RO pooled 接続に割り当てられた他利用者・管理 UI の `SELECT` が攻撃者の偽テーブルを読む。temp table に巨大データを入れればディスク/メモリ消費も可能。
- **影響**: 共有 SQLite の読み取りデータ完全性・テナント間分離の破壊（spoofing）、接続プール汚染の持続、temp store による DoS。`query_only` を外しても `mode=ro` が主 DB の永続改変を止めるため永続 DB 改変には至らないが、RO 接続の防御層が破られている。
- **修正案**:
  1. `AUTH_PRAGMA` で `name4th == ""` の早期 return をやめ、`deniedPragmas[strings.ToLower(name3rd)]` を引数有無に関係なく拒否する（読み取りも許可するなら読み取り専用 pragma を明示 allowlist にする）。
  2. より根本的には PRAGMA を許可リスト化し、`AUTH_CREATE_TEMP_TABLE`/`AUTH_INSERT` 等の temp 書き込みを RO authorizer で拒否する二重防御（RW/RO で別 authorizer を渡す）。
  3. 可能なら Query は `sqlite3_limit`/接続設定含め要求ごとにセッションをリセットするか、RO 接続で temp schema を残さない。
- **追加すべきテスト**: `PRAGMA query_only=''`, `""`, 空白/クォート変種、`=0`, `(0)`, `main.` 修飾、大小文字、`writable_schema=''`, `trusted_schema=''` を全て拒否すること。バイパス後に `CREATE TEMP TABLE` が拒否され、`SELECT` が本来の main テーブルを読むこと。authorizer の `AUTH_PRAGMA` 全引数パターンのテーブルテスト。

### SQL-2: 生の transaction 文が接続プールに残留し、別利用者の書き込みと RO snapshot を汚染する

- **該当箇所**: `internal/data/sqlitedb/sqlitedb.go:401-405, 450-491`、`internal/data/sqlitedb/sql.go:18-40`（単文検証は `BEGIN`/`SAVEPOINT` を通す）、`sqlitedb.go:234-235`（RW pool MaxOpenConns=1）、`sqlitedb.go:248-249`（RO pool 4）。`ncruces/go-sqlite3` driver の `ResetSession` は接続再利用時に raw SQL の open transaction を rollback しない（driver 実装確認済み）。
- **確認した挙動**:
  - RW: 利用者 A が `Exec("BEGIN")` → 利用者 B が `Exec("INSERT INTO t VALUES (1)")` → RO の `SELECT count(*)` は `[[0]]`（未コミット）→ 利用者 C の `Exec("COMMIT")` が成功し `[[1]]` になる。`BEGIN IMMEDIATE` と `SAVEPOINT sp1`/`RELEASE` でも同様に、後続の別 RPC が同じ未コミット Tx/Savepoint に参加し、他利用者の COMMIT で初めて確定することを確認。RW pool は 1 接続なので、書き込み権限者が `BEGIN` を返して放置すると、以後の全書き込みが単一の未コミット Tx に溜まる。
  - RO: `Query("BEGIN")` → `Query("SELECT count(*) FROM t")` で snapshot 固定（`[[1]]`）→ RW で `INSERT` commit（main は 2 行）→ 以後の RO Query が同じ pooled 接続で `[[1]]` を返し続ける。`ROLLBACK` 後に `[[2]]` へ更新。
- **シナリオ**: 任意の write 権限主体（workload capability writer 等）が `Exec("BEGIN")` を送って応答だけ受ける。2 人目以降の正規書き込みは成功応答を受け取るが未コミット Tx 内に入り、read レプリカ/RO には見えず、A の `ROLLBACK` やプロセス再起動で**確認済み書き込みが消える**。A が `COMMIT` すれば B のトランザクション境界を勝手に確定させる。RO 側では read 権限主体が `BEGIN`+`SELECT` で古い snapshot を固定し、stale read と WAL の checkpoint 抑止（WAL 無限肥大化）を起こせる。
- **影響**: トランザクション原子性・分離・永続性の破壊、クロステナント書き込みの損失/混入、stale read、WAL/ディスク DoS。poll された接続上で任意の `BEGIN`/`COMMIT`/`ROLLBACK`/`SAVEPOINT`/`RELEASE` が可能。
- **修正案**:
  1. `validateStatement` で transaction 制御文（`BEGIN`, `COMMIT`, `END`, `ROLLBACK`, `SAVEPOINT`, `RELEASE`）を拒否する（API に複数 RPC トランザクション機能がないため）。
  2. あるいは RPC 実行のたびに `provider.Raw().GetAutocommit()` を確認し、非 autocommit なら必ず `ROLLBACK` してから pooled 接続へ返す。`database/sql` の `Conn` ではなく `BeginTx`/`Commit`/`Rollback` を使う設計に統一する。
  3. RO pool は明示的 read-only Tx 管理、または pool 返却時に snapshot を解放する。
- **追加すべきテスト**: `Exec`/`Query` で `BEGIN`, `BEGIN IMMEDIATE`, `BEGIN EXCLUSIVE`, `SAVEPOINT`, `RELEASE`, `ROLLBACK`, `COMMIT`, `END` を送り、全て拒否または接続返却前に rollback されること。A の `BEGIN` 後に B の書き込みが RO から即時可視になり、B の COMMIT 後に永続化することを確認。RO で `BEGIN`+`SELECT` 後に writer が commit しても、次の Query が新しい値を読むこと（pool の全 4 接続で）。WAL サイズが増え続けないこと。

---

## Medium

### SQL-3: PRAGMA 拒否リスト不足による接続セッション状態の汚染・panic・スキーマ制約無効化

- **該当箇所**: `internal/data/sqlitedb/sqlitedb.go:266-293`（拒否は 5 個のみ）、`sqlitedb.go:257-264`（初期化時の authorizer のみ、セッション reset なし）。
- **確認した挙動**:
  - RO Query で `PRAGMA hard_heap_limit=100000` が成功。直後の Query で `sqlite3: out of memory` の **panic** が発生した（scratch test では recover で捕捉。HTTP では gateway の recover 等で 500 になるが、service を直接呼ぶ経路ではプロセス/goroutine に panic が伝播）。複数接続で再現可能。
  - `PRAGMA busy_timeout=0` が成功し、その pooled 接続の以後の Query で `busy_timeout` が `[[0]]` に変化（DSN の 10000ms が消える）。`PRAGMA case_sensitive_like=ON`、`cache_size=-100000`、`mmap_size=1GB` も RO Query で成功。
  - RW Exec で `PRAGMA foreign_keys=OFF` が成功。その後、別 RPC からの FK 違反 INSERT が成功し、RW 接続の `PRAGMA foreign_keys` は `0` のまま（pool は 1 接続なので全以後の書き込みに影響）。
- **シナリオ**: read 権限のみの利用者が接続状態を変更し、他利用者のクエリ性能/タイムアウト/メモリを破壊。write 権限主体は `foreign_keys=OFF`・`ignore_check_constraints=ON` 等を設定し、他利用者の後続書き込みの整合性制約を黙って無効化できる（一次防御は書込権限者に既にあるが、他主体への波及と暗黙のデータ破損が問題）。`journal_mode`/`locking_mode` 等の未拒否 pragma も接続/DB のロック挙動を変えうる。
- **影響**: 未捕捉 panic/プロセス不安定、共有接続のタイムアウト・メモリ・文字照合・FK 制約の予期しない変化、データ整合性破損。
- **修正案**: `deniedPragmas` を拡張するだけでなく、**読み取り専用 pragma allowlist** にする（例: `table_info`, `table_list`, `index_list`, `foreign_key_list`, `database_list` 等の安全な読み取りのみ許可、設定系はすべて拒否）。DDL/DML 用 RW でもセッション設定変更 pragma を拒否し、接続返却時に状態をリセットする。SQLite authorizer の `AUTH_PRAGMA` で設定引数有無を問わず設定 pragma を拒否。
- **追加すべきテスト**: 全 SQLite PRAGMA を列挙して設定系が拒否されること、`PRAGMA foreign_keys=OFF` 後の FK 検査が維持されること、RO で `hard_heap_limit`/`cache_size`/`busy_timeout` 等が拒否され他接続に影響しないこと、panic が発生しないこと。

### SQL-4: 数値変換のデータ損失（int64 超の float 化、Inf の null 化）とレスポンス/クエリ資源上限の欠如

- **該当箇所**: `internal/data/sqlitedb/sql.go:118-134`（`json.Number` の int64 失敗後 float64 へフォールバック）、`sql.go:183-187`（NaN/Inf→`null`）、`sqlitedb.go:420-438`（max_rows のみでセル/レスポンスサイズ上限なし）。
- **確認した挙動**:
  - `params_json=[9223372036854775808,9223372036854775808]` (int64 max+1) はエラーにならず `real,9223372036854776000` として SQLite に渡り、精度が失われる。`-9223372036854775809` も同様。
  - `SELECT 1e999` 等の SQLite REAL Inf は `SELECT 1e999, -1e999` で `[[null,null]]` として返る。SQL NULL と区別不能。
  - `max_rows=1` でも `SELECT printf('%1000000d',1)` は約 1,000,004 bytes の JSON を返し、1,000 行 × 巨大値でレスポンスが GB 級になりうる。BLOB は base64 で約 1.33 倍に膨張。`zeroblob` の `length()` は小さいが実際の取得は全量メモリ。
  - SQLite のクエリは row limit に関わらずステップ実行前に全件走査/ソート/再帰 CTE を実行でき、サーバ側タイムアウトや progress handler がない（context cancel のみ）。Connect の read max も未設定（gateway maxBodyBytes=0）。
- **影響**: 数値 ID/金額等の静かな精度損失、Inf の NULL 混同によるアプリケーション誤動作、read 権限だけでのメモリ/CPU/ディスク DoS。
- **修正案**: int64 範囲外の整数 JSON は `InvalidArgument` で拒否（`strconv.ParseInt` 失敗時に `ParseFloat` へ落とさない）。Inf は明示エラーまたは型付き表現にし、`null` に潰さない。レスポンス総バイト数/セルサイズ上限、`sqlite3_limit`（LENGTH/STRING/BLOB/SQL_LENGTH）設定、query timeout/progress callback、Connect `WithReadMaxBytes`、gateway `MaxBodyBytes` を設定する。
- **追加すべきテスト**: 境界整数（int64 min/max±1）、指数表記、Inf/NaN の往復、巨大 BLOB/文字列/1,000 行レスポンスの ResourceExhausted、再帰 CTE/巨大 cross join の timeout/キャンセル、各行サイズ上限。

### SQL-5 / CFG-1: 削除保護・設定反映・DB ライフサイクル（force の兼用、orphan、再追加復活、実行中削除競合）

- **該当箇所**: `internal/data/sqlitedb/sqlitedb.go:159-174`（プールキャッシュに spec 再照合なし）、`sqlitedb.go:494-534`（DeleteDatabase）、`internal/control/control.go:368-378`、`internal/control/config_server.go:360-365`、`internal/configspec/validate.go:615-645`、`configspec/types.go:140-146`。
- **確認/整理した挙動**:
  - `PushConfig` は `ValidateTransition` で保護 DB の削除/`deletion_protection: false` を拒否し、`DeleteDatabase` は admin human かつ `force=false` なら `FailedPrecondition` を返す。保存 config を再読込する restart 後も、同じ検証経路で保護は維持される（コードレビュー＋既存 persistence/config テスト）。
  - ただし `PushConfigRequest.force` は **base_revision 不一致の上書き**と **deletion_protection バイパス**の両方に使われる（`config_server.go:360` と `:363`）。競合解決のために `force=true` を付けただけで、保護 DB の削除/保護解除が同時に許可される。proto に `force` の意味の説明もない。
  - 設定から DB を削除してもファイルは残る（既存テスト `TestSpecLifecycleLazyOpenAndMissingDatabase` が明示）。削除後は `databaseSpec(name)` が false になり `DeleteDatabase` も NotFound になるため、**API から orphan ファイルを削除できない**。同じ名前を再追加すると旧データがそのまま復活することを scratch test で確認（`keep` テーブルの値 42 が復活）。保護 DB を `force=true` で設定削除した場合も物理削除されない。
  - `getPools` は名前ごとに `*dbPools` を永続キャッシュし、設定変更/削除時に close しない。削除済み DB の RW/RO 接続・WAL/SHM FD がサービス終了まで残る。再追加では旧プールを再利用する。`Extensions` 変更なども再生成されない。
  - `DeleteDatabase` は `s.mu` を保持して `pools.ro.Close()`/`pools.rw.Close()` の後にファイルを unlink するが、`database/sql.DB.Close()` は実行中クエリ/Tx の完了を待たない。実行中 `conn` は unlinked inode 上で動き続け、応答成功した書き込みが消える。並行 reopen では新 DB の `-wal`/`-shm` が作成された後に旧接続が名前ベースで sidecar を削除/checkpoint する競合可能性もある（コード上の TOCTOU）。深い再現テストは未実施。
  - `ListDatabases` は `SizeBytes` を主 DB ファイルのみ `os.Stat` し、WAL 中の未 checkpoint データや `UpdatedAt` の更新を反映しない。絶対ファイルパスをクライアントへ返す。
- **影響**: 保護解除の意図せぬ同時実行、設定削除後のデータ滞留・削除不能・復活、設定削除済み DB のリソースリーク、実行中削除との競合によるデータ損失/破損リスク、監視メタデータの不正確さ。
- **修正案**: `PushConfig` の force を用途別に分離（例: `force_revision` と `force_delete_protection`、または保護解除は明示的な別 API/確認）。設定削除時のデータ削除/保持を明確に定義し、保持なら orphan を削除できる管理 API を用意、削除ならファイルと sidecar を確実に削除。設定 push 時に SQLite/KV/S3 のリソースを照合し、削除 namespace のプールを close/GC。`DeleteDatabase` は DB ごとの排他ロック/参照カウントで実行中操作を drain してから close、close 完了後に unlink（sqlite の WAL 削除順序も考慮）。`ListDatabases` は WAL サイズを含めるか仕様を明記。
- **追加すべきテスト**: 保護 DB 削除 + stale `force=true` の組み合わせ、保護 DB の設定削除→再追加、削除済み DB に対する DeleteDatabase の仕様、プールが close されることの FD/WAL 検証、実行中長クエリと DeleteDatabase の並行テスト（race detector）、再起動後の保護状態。

### CFG-2: `pitr: true` は黙って受理されるが PITR 実装がない

- **該当箇所**: `internal/configspec/types.go:144`、`internal/configspec/validate.go:215-230`（PITR に関する検証なし）、`internal/data/sqlitedb/sqlitedb.go:322`（`DatabaseInfo.Pitr` へ echo するだけ）、`docs/architecture.md:67,98-105`、`docs/roadmap.md:22`（PITR は将来/実装済みと記載）。
- **確認**: repo 全体で `PITR`/`pitr` の実装利用は型・検証・schema・docs・ListDatabases 表示・テストのみ。WAL のアーカイブ、復元、ブランチ、リテンション処理は存在しない。`pitr: true` は `Validate` を通過し保存・表示される。
- **影響**: 利用者がバックアップ/ポイントインタイム復旧を期待して設計するが、実際には WAL は単一ファイルのまま checkpoint され、誤削除や破損から戻せない。ドキュメント上の機能保証と実装が乖離。
- **修正案**: 未実装なら `ValidationError` で未対応を明示（または設定を拒否/警告）、ドキュメントを roadmap 表記に統一。実装するなら WAL 継続アーカイブ・世代管理・復元 API/CLI・保持期間とテストを追加。
- **追加テスト**: `pitr: true` の設定 push の期待挙動（拒否/実機能）、PITR 復元の integration test。

### KV-1: 本番で janitor が無効、fence map は永久リーク、namespace 削除でも状態残存

- **該当箇所**: `internal/control/control.go:380-391`（`kv.Options` に `JanitorInterval` なし＝0）、`internal/data/kv/kv.go:74-101`（interval>0 の時だけ janitor 起動）、`kv.go:138-159`（sweep は items/leases のみ、fences 非削除）、`kv.go:236-262`（`fences` にエントリ作成）、`internal/data/kv/service.go:54-60`（spec 存在チェックのみ）。
- **確認した挙動** (`scratch test`):
  - `JanitorInterval` 0 の Store で TTL 1s の key と lease を設定し 10s 進めても、count entries=2 / fences=1 のまま。別 key の Get では掃除されない。
  - Janitor を 1ms で有効にすると items/leases は 0 になるが `fences` は 1 のまま（期限切れ lease を削除しても fence は永久保持）。
  - store を `Close()` 後も `Set`/`Get` が成功する。
  - Service から namespace を spec で削除するとアクセスは NotFound になるが、Store の key/lease/fences はそのまま。再追加で旧値/旧 lease/fence が復活する（Service は namespace の存在しか見ない）。
  - 0 より大きい任意 TTL、負値拒否、`ttl_seconds` の MaxInt64 ガードは Service で正しく実装されている（`service.go:83-91`）。
- **影響**: write 権限主体がユニーク key/lease 名を大量に作ると、期限切れ後もメモリが解放されず OOM。fence map は janitor を有効にしても救済不能。namespace の論理削除が実際の状態削除にならず、lease/認可変更後の旧状態が再利用される。無制限の key/value サイズ（Service/Connect 読み取り上限なし）も相まって単一プロセス DoS。
- **修正案**: 制御プレーン配線で janitor を有効化（適切な間隔・ログ）。期限切れ掃除を確実にし、fence は無制限 map にせず、名前ごとの永続カウンタの上限・tombstone 設計・namespace 削除時のクリア等を定義（fencing 単調性とメモリのトレードオフを明記）。key/value/namespace ごとのサイズ・件数上限、Connect `WithReadMaxBytes`、namespace 削除時のパージ API/フックを追加。Close 後は操作を拒否する一貫した挙動に。
- **追加テスト**: 本番と同じ `JanitorInterval=0` での期限切れメモリ検証（現テストは 2ms を明示的に渡しておりギャップを隠す）、fences の掃除/上限、namespace 削除→再追加、Store/Service Close 後の挙動、大量 unique key/lease のメモリ・上限テスト、Copy/alias と並行実行（既存は良好）。

### KV-2: fencing token の再起動リセット・overflow 巻き戻り・holder 仕様

- **該当箇所**: `internal/data/kv/kv.go:236-262`（`fence := sh.fences[k]+1`、メモリのみ）、`kv.go:248-249`、`kv.go:120-128`（Close は janitor 停止のみ）。
- **確認した挙動**: fence を `MaxInt64` に設定した状態で `LeaseAcquire` すると token が `-9223372036854775808` にoverflow して返る（scratch test）。fence/lease はすべてメモリ保持で、プロセス再起動や `New()` 再作成で消え、最初の取得 token は 1 から再開する。同一 holder 名でもアクティブ lease 中は `LeaseAcquire` が失敗する（既存テストが仕様として確認。holder は情報属性で、再取得には `lease_id` による renew が必要）。Renew/Release は lease_id のみで holder を検証しない（bearer token 方式）。`Close()` 後も取得/解放可能。
- **影響**: in-memory 設計として揮発はドキュメント化されているが、「monotonic fencing leases」と謳う以上、制御プレーン再起動で token が 1 に戻ると、永続リソース側が旧 token を記録している場合に新 holder が拒否される（可用性）か、旧 holder と新 holder の token 順序が逆転して fencing 保証が壊れる。overflow は実用上 2^63 回取得で現実概率は極小だが、コードにガードがない。
- **修正案**: token の overflow 時は取得を拒否/エラーにし、負値に巻き戻さない（uint64 と proto 表現を検討）。プロセス再起動を跨ぐ fencing が必要なら epoch を token に含めるか永続化（少なくとも「揮発性」を API/ドキュメントで明示し、restart で全 lease 失効を前提にした利用を強制）。namespace 削除時の fence/lease クリア方針を定義。Close 後の API を閉じる。
- **追加テスト**: overflow 境界、再起動相当の store 再作成、namespace 削除→再追加、Close 後操作、Renew/Release の同時競合と時間境界。

### S3-1: キーの UTF-8/制御文字未検証による metadata 破壊・削除不能 orphan

- **該当箇所**: `internal/data/s3/storage.go:38-44`（hash パスは安全）、`storage.go:75-98`（`json.Marshal(meta)`、Key 無検証）、`storage.go:101-123`（meta.Key と要求 key の一致検証なし）、`http.go:123-155`（XML 出力）、`s3.go:239-257` / `proc PutObjectRequest`（string フィールド検証なし）。
- **確認した挙動**:
  - Connect `PutObject` に `key="bad\xffkey"`（無効 UTF-8）を渡すと `err=nil` で保存成功。disk 上の meta JSON は `json.Marshal` が無効バイトを U+FFFD に置換するため `Key="bad\uFFFDkey"` になる。
  - `ListObjects` は `"bad\ufffdkey"`（bytes `62 61 64 ef bf bd 6b 65 79`）を返す。`GetObject` を元の無効バイト key で呼ぶと meta.Key は置換済みだが content は返る。
  - 一覧で返った key で `DeleteObject` すると hash が異なる別キーを削除し、元の meta/object ファイルは 1 個ずつ残る（Delete 成功応答）。以後、一覧から元オブジェクトを参照・削除する手段がない。
  - 制御文字（`\x00`, `\x01` 等）も HTTP percent-decoded key や Connect で保存可能。`encoding/xml` は制御文字/無効 UTF-8 を U+FFFD に置換するため HTTP List XML の `<Key>` も異なる文字列になる（Go `encoding/xml` で確認）。meta が壊れていると `storeListLocked` は bucket 全体の list を 500 にする（`storage.go:157-164`）。
- **影響**: オブジェクトデータ/メタデータの不一致、一覧結果の虚偽表示、削除不能 orphan による課金/ストレージリーク、アプリのクライアントが存在しない key を扱う。バケット共有者間でデータ整合性を破壊可能。
- **修正案**: API/HTTP 入口で key を厳格検証（`utf8.ValidString`、NUL/制御文字禁止または XML 1.0 互換の扱い、長さ上限）。meta に保存した `Key` が要求 key と一致することを `storeGet`/`storeDelete`/`List` で検証。HTTP List は `encoding-type=url` 対応または XML で表現可能なキーに制限。既存の不正キーは起動時/GC で隔離・警告。
- **追加テスト**: 無効 UTF-8/制御文字/NUL key の Put/Get/List/Delete 往復、List XML と Connect List の一致、壊れた meta JSON がある bucket の一覧挙動、SFTP/HTTP `%FF`/`%00` 経路のテスト。

### S3-2: `http.ServeMux` のパス正規化で dot-segment/二重スラッシュ等の S3 キーが 307 redirect され取得不能

- **該当箇所**: `internal/control/http.go:24-49`（`http.NewServeMux` に `/s3/` を登録）、`internal/gateway/gateway.go:264-288`（reserved path 判定後に delegate）、`s3/http.go:60-87`（raw path を bucket/key に分解）、`s3/sigv4.go:226-240`（raw path を署名検証）。
- **確認した挙動**: scratch test で `BaseURL` を実サーバに一致させ、`http.NewServeMux()` の `/s3/` に `HTTPHandler` を登録して検証。
  - key `ok.txt`, `trailing/` は 200（直接 handler でも 200）。
  - key `dir/../escape.txt`, `a/./b.txt`, `double//slash.txt`, `/leading.txt` は直接 handler では 200 だが、ServeMux 経由では **307 Temporary Redirect** で `/s3/assets/escape.txt` 等へ正規化され、redirect 先へ進むと `SignatureDoesNotMatch` 403。presigned URL も同様。
  - ストレージ自体は key を SHA-256 化するためファイルシステム逃げ（traversal）はないが、署名付き URL/標準 S3 クライアントの URL path 仕様と壊れる。
- **影響**: S3 の正当なキー（S3 は `..`/`.` セグメントや連続 `/` を保持する）を作成できるのに、HTTP API/presigned URL で取得/削除/アップロードできない。Connect 経由で作成したオブジェクトが HTTP クライアントから到達不能になる interoperability バグ。tampered URL も redirect により別パスへ送られる。
- **修正案**: `/s3/` の raw RequestURI ベースのディスパッチを `http.ServeMux` のパス clean より前に行う（gateway/control の最外殻で `strings.HasPrefix(rawPath, "/s3/")` を直接 `s3.HTTPHandler` へ渡す、または ServeMux を使わないカスタムルータ）。gateway の `isReservedPath` も raw path 基準に統一。S3 path は S3 仕様どおり正規化しないことをテストで固定。
- **追加テスト**: dot segments/`//`/先頭 `/`/末尾 `/`/`%2e%2e`/`%2F`/unicode/`+`/space キーを ServeMux + gateway 経由の presigned GET/PUT/HEAD/DELETE で roundtrip。ヘッダ認証でも同様。

### S3-3: object/meta の二ファイル書込みの原子性欠如・fsync なし・orphan 発生

- **該当箇所**: `internal/data/s3/storage.go:46-73`（`writeFileAtomic`: temp write→chmod→close→rename、fsync なし、ディレクトリ fsync なし）、`storage.go:75-99`（object rename 後に meta rename）、`storage.go:125-135`（meta 削除後に object 削除）、`storage.go:143-171`（meta のみで一覧、object の存在検証なし）。
- **確認した挙動**:
  - `PutObject("k","old")` 後、crash で object だけ新 content `"new-content-longer"` に置換された状態を再現すると、`storeGet` は `err=nil`, `meta.Size=3`, `meta.ETag="1496..."`（旧）, content len=18（新）を返す。Connect GetObject の ObjectInfo と Content が食い違い、HTTP GET は実際の Content-Length=len(content) と旧 ETag を返す。meta 書込み失敗時も Put RPC は内部エラーを返すが object は既に更新されている。
  - object を手動削除せず meta だけ存在させると `ListObjects` は `orphan` size=99 を一覧に出すが `GetObject` は NotFound。逆に object だけ存在（meta 書込み前 crash）なら一覧・Get から見えず orphan ファイルが残る。`storeDelete` で meta 削除成功後に object 削除失敗でも同様。
  - `.tmp-*` は通常エラー時は remove されるが、プロセス crash 時は object/meta ディレクトリに残り、GC/掃除処理はない（`storeListLocked` は `.` 始まり meta を無視するが object dir は永久残存）。
  - `writeFileAtomic` は `tmp.Sync()`、rename 後の parent dir fsync をしていないため、電源断/カーネル crash で rename やデータ自体が失われうる。
- **影響**: ETag/Size/ContentType の不整合によるキャッシュ汚染・クライアント検証失敗、クラッシュ後の orphan による容量リーク、削除成功応答後の object 残存、二重書込みの非原子性。単一 Service の mutex 内では読み書きの interleave は防ぐが、クラッシュ/書込みエラー/複数インスタンス/外部削除では無防備。
- **修正案**: content を immutable な content-hash/version ファイルへ temp write + fsync + rename し、その後 metadata（content ファイル名/ETag/Size を含む）を単一 atomic rename + fsync する。`storeGet` は meta の参照先を読む（途中で新 content だけが見えることがない）。起動時/定期 GC で未参照 file、meta のない object、孤立 `.tmp-*` を回収。`storeListLocked` は meta 検証失敗を bucket 全体エラーにせず隔離/警告できるように。可能なら同一ディレクトリの単一ファイル形式も検討。
- **追加テスト**: 二段階書込みの各段階で失敗/停止を注入した状態で Get/List/Put の不変条件、meta なし object/orphan meta の一覧・削除、parent dir fsync と再起動、壊れた meta の挙動、複数 Service インスタンスでの競合。

### S3-4: 全量メモリ読込みと未認証時の 512 MiB 事前読込みによる DoS

- **該当箇所**: `internal/data/s3/sigv4.go:28`（`maxObjectBytes=512<<20`）、`sigv4.go:389-405`（`X-Amz-Content-Sha256` 欠落時に `readLimitedBody` を署名比較前に実行）、`sigv4.go:419-431`（`io.ReadAll(LimitReader(max+1))`）、`storage.go:101-123`（`os.ReadFile` で object 全量）、`http.go:158-177`（HEAD でも `storeGet` で全量読込）、`http.go:179-193`、`http.go:123-155`（全 meta を XML marshal）、`internal/control/http.go:41-46`（Connect ハンドラに read max なし、gateway `MaxBodyBytes` 未設定）。
- **確認/分析**:
  - S3 HTTP の header auth で `X-Amz-Content-Sha256` を省略した場合、Authorization の署名検証より前に body を最大 512 MiB+1 まで `io.ReadAll` する。認証失敗の未認証攻撃者が、任意の偽 Authorization ヘッダ + 512 MiB body でメモリを消費させられる。`UNSIGNED-PAYLOAD` 指定時は検証前に読まないが、省略が経路になる。
  - PUT は body を全部メモリ→ `storePut` で書込み、GET は object 全部を `os.ReadFile`、HEAD も `storeGet` で全量読込、List は全 meta を読み込み XML を全量 marshal。Connect `PutObject`/`GetObject`/SQLite Query/KV Set は Connect の default `ReadMaxBytes=0`（無制限）で、gateway も制限なし。ShareData の DeleteDatabase や control.db と同一 DataDir のディスク/メモリを圧迫。
  - 1 リクエストあたりの上限は S3 HTTP 512 MiB だけで、並列数制限はない。
- **影響**: 未認証/読み取り権限でのメモリ枯渇 OOM、プロセス停止・GC 圧迫、巨大オブジェクトの HEAD/list による不要なディスク IO、共有 DataDir/制御プレーンへの影響。
- **修正案**: S3 HTTP は認証を先に完結できるよう `X-Amz-Content-Sha256` 必須化（または署名検証を body 読込みなしで行うなら付録の署名検証順序見直し）、body を temp file へストリーミングしハッシュを計算、サイズは `Content-Length` 事前検査 + 上限可変化。GET/HEAD はファイルをストリーミング/`Stat` のみでヘッダ返却、Connect は `WithReadMaxBytes` と gateway `MaxBodyBytes` を設定、List はページング/上限でメモリ O(ページ)。並列度制限も検討。
- **追加テスト**: 未認証 513 MiB body（Content-Length 既知/未知）が早期 413/403 で拒否されメモリを確保しないこと、上限超過 PUT、HEAD が content を読まないこと（ファイルを壊しても HEAD が成功する等）、Connect read max、並列大きな PUT/GET のメモリ上限。

### S3-5: List のページング・MaxKeys 不正と全件走査

- **該当箇所**: `internal/data/s3/http.go:123-155`（`MaxKeys:1000` 固定、`IsTruncated` 常に false、`max-keys`/`continuation-token`/`start-after`/`delimiter` 未対応）、`storage.go:143-171`（全 meta を読み込み・全件ソート）、`s3.go:219-237`（Connect List も全件返却）。
- **確認した挙動**: 1005 object を作成し、HTTP `GET /s3/assets?list-type=2&max-keys=2` を署名付きで実行すると、200 で `KeyCount=1005`, `MaxKeys=1000`, `IsTruncated=false`, `Contents` 1005 件が返る（scratch test）。
- **影響**: S3 クライアントがページングを前提にできない・1000 件超のバケットで仕様違反、`max-keys` でレスポンスを絞れないため巨大 XML/メモリ消費、Connect List も全件返しで DoS/UI 停止。オブジェクト数増加で List が O(n) ディスク読み込み。
- **修正案**: `max-keys`（上限 1000）、`continuation-token`/`marker`の cursor、`KeyCount`/`IsTruncated`/`NextContinuationToken` を実装。必要なら `delimiter`/`encoding-type=url`。Connect `ListObjects` にも `limit`/`page_token` または最大件数制限を追加。メモリ内全件ソートをやめ、ページ単位で読む（index 化/segment 化も検討）。
- **追加テスト**: 0/1/1000/1001/複数ページの List、`max-keys=0/1/1000/1001/-1`、prefix + pagination、並行 put/delete 中のページ一貫性、XML の `IsTruncated`/Next token。

### S3-6: bucket 設定削除・再追加で orphan データが残存/復活

- **該当箇所**: `internal/data/s3/s3.go:136-146`（`bucketExists` は spec map のみ）、`storage.go:143-171`（ディレクトリは残る）、`s3.go` に DeleteBucket なし、`control/config_server.go` push 時のデータサービスへの通知なし。
- **確認した挙動**: `assets` bucket に object を put → `spec.Buckets` から `assets` を削除すると GetObject は NotFound、ListBuckets から消える。同じ名前を再追加すると以前の object がそのまま取得できる（scratch test）。`objectDir/metaDir` 配下のファイルは一切削除されない。HTTP 側も bucketExists で 404 になるだけ。S3 KV/SQLite と同様、config 削除時にデータサービスのクリーンアップ/照合はない。
- **影響**: 論理削除したバケットの機密データがディスク上に無期限残留し、再作成時に意図せず再公開される。削除 API がないため管理者が purge できない。ディスク容量も解放されない。
- **修正案**: bucket ライフサイクルを明確化（削除で物理削除するか、保持を明示して DeleteBucket/purge API を設ける）。設定 push 時に resource reconciler で removed bucket を処理し、保持なら GC/期限/監査を用意。再追加時の挙動をドキュメント化・テスト。
- **追加テスト**: bucket 削除→再追加、orphan ディレクトリの清掃、DeleteBucket API がある場合の権限・非空 bucket 拒否/再帰削除、並行 object 操作との競合。

---

## Low / 補足所見

### S3-7: SigV4 の境界検証の不足（未来日付 presign、重複 Signature、署名ヘッダ順序）

- `internal/data/s3/sigv4.go:264-318`: `verifyPresigned` は `now < requestTime + expires` のみ確認し、未来方向の skew 検証がない。サーバ署名鍵で `X-Amz-Date` を 1 年後にした独自署名 URL を検証したところ **200 で取得できた**（scratch test）。通常の `CreateSignedURL` は現在時刻で署名するため攻撃条件は署名鍵保持者/時計異常に限定されるが、header auth は ±15 分 skew を強制しているので不整合。修正: presigned にも `now` より未来過ぎる `requestTime` を拒否（許容 skew を定義）。
- `sigv4.go:302` は `X-Amz-Signature` を canonical query から全除外する一方 `query.Get` は先頭値を使用。有効署名の後に第 2 の `&X-Amz-Signature=fff...` を追加した URL は 200 で通り（scratch test）、先頭を無効値にした場合は 403。重複 auth パラメータを拒否（`len(values)!=1`）すべき。プロキシ/サーバ間の first/last 解釈差の余地を無くす。
- `parseSignedHeaders`（`sigv4.go:124-145`）は signed headers のソート/重複/許可文字を検証しない。AWS 仕様の小文字・ソート済みを強制し、`host` 必須に加え必要なら `x-amz-date`/`x-amz-*` の署名要件を明確化。既存テストは自作 SigV4 helper のみで AWS 公式 test vector/AWS SDK との相互運用テストがない。
- presigned の有効期限はちょうど境界 `now == requestTime+expires` で 403（AccessDenied）になることを確認（境界仕様としてテストに明記）。`CreateSignedURL` の最大 7 日は capability/session の失効・認可変更後も有効な bearer URL を発行できるため、ゼロトラスト設計上は主体的な失効/上限（capability TTL 以下に制限、revocation リスト、バケット単位認可の再確認等）を検討。静的 S3 access key は `InternalSecret` 由来の全バケット共通鍵であり、HTTP 経路には principal 単位認可がない（`control.go:395-405`）点も運用上のリスクとして明記。

### S3-8 / MISC-1: 認証境界・情報漏洩・ファイル権限・その他

- **ファイル権限**: SQLite main/WAL/SHM は実測 `0640`（`sqlitedb.go:181-208`）、S3 object/meta は temp を `0640` に chmod（`storage.go:65`）、artifacts は `0640`（`artifacts.go:148`）、master.key/control.db は `0600`（`secrets.go:104, 128`、`store.go:60-75`）。通常は DataDir が `0700` で隔離される（`control.go:139-166`）。ただし `ensurePrivateDataDirWith` は chmod が EPERM/EACCES/EROFS の場合に既存権限のまま書込み可能なら継続するため、group/world 読取可能な共有 PVC では SQLite/S3/artifact が 0640 の group 読取になる。秘密鍵・control.db は 0600 なので暗号文自体は直接読まれないが、平文 artifact/SQLite/S3 の漏洩面になる。警告ログ/失敗扱いを検討。
- **symlink**: `openPools` は `O_CREATE|O_RDWR` で symlink を追従し、`os.Chmod` も追随。S3 の `writeFileAtomic`/`ReadFile` も同様。DataDir 0700 前提では攻撃条件はローカル書込み権限だが、`O_NOFOLLOW`/`Lstat` 検証の防御を追加。SQLite の `-journal` は open 時 chmod 対象外（`sqlitedb.go:201` は `""`, `-wal`, `-shm` のみ）で、rollback journal が作られた場合の権限保証が漏れる。
- **エラー情報**: S3 HTTP の XML エラーは固定文言で内部パス漏洩なし（確認）。一方 Connect S3/SQLite の内部エラーは `internalS3Error`/`internalError` が OS エラー（例: `open /data/...: permission denied`、SQLite メッセージ）をそのまま返すため、認可済みとはいえパス/環境情報が漏れる。また SQLite は busy/disk-full 等も `InvalidArgument`（`auth.go:66-74`）に分類され監視/クライアント挙動が不適切。`ListDatabases` は絶対パスとサイズを返す仕様（`sqlitedb.go:317-330`）も情報開示として確認。
- **拡張機能宣言の実効性なし**: `connInitializer` は常に `fts5.Register` し、`internal/data/sqlitedb/sqlitedb.go:20` の blank import で `sqlite-vec-go` が `sqlite3.AutoExtension` 登録。`DatabaseSpec.Extensions` が空でも `CREATE VIRTUAL TABLE ... USING fts5(...)` と `SELECT vec_version()` が成功することを確認。`validate.go:225-229` は値が fts5/sqlite-vec であることだけ検証する。仕様上「宣言した拡張のみ有効」を意図するなら、DB ごとの connection initializer で登録を制御する必要がある（現状は低リスクの仕様乖離）。
- **KV/SQLite/S3 の Close/namespace/認可**: KV の namespace 認可は `authorize`（resource `kv:<namespace>`）→ spec 存在確認の順で、既存 auth matrix とコードにバイパスなし。値は Set/Get で clone され alias race なし（既存テスト・コード確認）。SQLite の `Query`/`Exec` 認可 matrix、S3 の Connect auth matrix、S3 HTTP の SigV4 改ざん/expiry/content-type/access key/region/skew 検査は既存テストで良好。KV `Store.Close`/S3 `Close` は no-op に近く、KV は Close 後も操作可（リソース状態の一貫性なし）。`KVService` は `Close` 後に `Set/Get` が成功することを確認。
- **S3 BaseURL/Public URL**: `s3.New` は path/query/fragment を拒否し `baseURL` を正規化（`s3.go:66-71`）。control の `normalizeHTTPURL` は `PublicBaseURL`/`ControlPlaneURL` の path を許可するため、path 付き URL を `PublicBaseURL` にすると `s3.New` で起動エラーになる。設定検証の整合性を取るべき。S3 presign URL は `baseHost` 署名なので、`Host` が書き換わるプロキシ構成では失敗する（テスト・ドキュメントに明記）。Content-Type による HTTP ヘッダー CRLF 注入は Go の sanitize で無害化されることを実測確認（`text/plain\r\nX-Injected: yes` → スペース置換）。
- **S3 その他**: S3 HTTP の `ListBuckets` 統計は meta.Size 合計であり実ファイル/WAL/orphan とずれる。`ListObjects` は metadata が壊れた 1 ファイルで bucket 全体が 500（S3-1/S3-3 関連）。S3 `List` の ETag は MD5 引用符付き、ソートは key 昇順で正常（有効 UTF-8 について）。S3 の `ReadMaxBytes`/streaming 以外は基本 CRUD/並行テストで問題なし。`DeleteObject` は meta→object の順で削除し、途中失敗時は orphan object 残留（S3-3）。
- **SQLite その他**: SQL 単文検証は `; SELECT 1` / `;; SELECT 1` を許可（先頭の空文のみ、実行は 1 文なので実害なし）。`SELECT 1; /* unterminated` も受理されるがドライバも trailing comment として無視し実行文は 1 つ。`--` コメントは CR では終了せず LF で終了（SQLite と一致、実測 `SELECT 1; --\rSELECT 2` は最初の SELECT のみ、`--\r\nDELETE` 等は複文拒否）。NUL を含む複文は拒否、`ATTACH`/`DETACH`/`VACUUM INTO` 変種/`load_extension`/`writable_schema=ON`/`trusted_schema=ON`/`temp_store_directory` 設定は拒否を確認（`load_extension` は `SQLITE_OMIT_LOAD_EXTENSION` で関数自体不在）。CTE 書込み/DDL は RO で拒否。`PRAGMA optimize` は RO Query で成功（副作用の実害は未確認）。`Exec` の `CREATE TABLE ... AS SELECT` は許可（RW 権限として想定内）。`ListTables` は FTS5 の shadow table も列挙するが読み取り専用で害なし。SQLite pure Go/WASM で FTS5 日本語 MATCH と sqlite-vec KNN が `CGO_ENABLED=0` で動作することを確認。
- **数値/型**: JSON 出力の BLOB は `{"$base64":"..."}`、空 BLOB、NULL、bool/BOOLEAN/DATETIME の基本変換は動作（既存＋probe 確認）。Inf→null と int64 overflow 以外の大きな問題は未検出。params_json の trailing token/非配列/余分な要素/base64 不正は拒否。
- **secrets/artifacts/DataDir 共存**: `control.db`（0600）と `master.key`（0600）は `DataDir` 直下、SQLite は `DataDir/databases/<name>.db`（0640）、S3 は `DataDir/s3/{objects,meta}/<bucket>/<sha256>`（0640）、artifacts は `DataDir/artifacts/<workload>/<digest>/<filename>`（0640）でパス衝突なし。S3/SQLite のユーザー入力ファイル名はハッシュ/検証され、master.key/control.db/artifacts へ到達する経路はない。ただし全サービスが同一ディスク/容量を共有し、S3/SQLite の無制限データで DataDir を満杯にすると control.db（設定・秘密・監視）や artifact の書込みも失敗する（クォータ/監視/容量保護なし）。artifacts 側も `writeFileAtomic` に fsync がなく（`artifacts.go:128-159`）、クラッシュ耐久性の考慮は同様に必要。

---

## 確認済みの良好点（テストで確認）

- SQLite: pure Go（`CGO_ENABLED=0`）で FTS5 日本語検索・sqlite-vec KNN 動作。RO Query の通常 DML/DDL/CTE 書込み拒否、`ATTACH`/`VACUUM INTO`/`load_extension`/temp table（バイパス前）、認可 matrix、delete protection（通常 API）、再起動後の永続化、lazy open、requested key の path confinement、DB/WAL/SHM の 0640 権限。
- KV: TTL の境界（expiresAt ちょうどで失効）、負値/上限検証、CRUD、lease acquire/renew/release の基本排他・fence 連番・期限後再取得、認可 matrix、値のコピー（input/output alias なし）、janitor を明示設定した場合の sweep、Close の多重呼び出し安全性。
- S3: `New` の入力検証、CRUD/上書き/prefix/filter/sort、暗号化なしバイナリ内容の往復、Connect 認可 matrix、オリジン/署名/メソッド/content-type/expiry 改ざん拒否、header auth の payload hash mismatch/unsigned payload、skew/access key/region 拒否、HTTP XML エラー固定文言、`../` キーのファイルシステム封じ込め（ハッシュ保存）、traversal 非発生、Content-Type CRLF の Go sanitize、`Content-Type` presign 条件、Unicode/space/`+` キーの presigned roundtrip、単一 Service 内の同時 Put/Get/List の直列化。

---

## テスト品質とギャップ

- **SQLite (`sqlitedb_test.go`)**:
  - 強み: FTS5/vec、params/BLOB、max_rows、RO 拒否 DML/ATTACH/VACUUM/4 種 pragma、認可 matrix、保護/強制削除、lazy open/removal、restart、並行 read/write、Connect integration。
  - 欠け: `PRAGMA` の空引数/省略/修飾/大小文字等の全バリエーション、session state 永続と reset、`BEGIN`/`SAVEPOINT` 等の Tx 文、RO snapshot/WAL 肥大、DeleteDatabase と実行中クエリ/Tx の競合、設定削除→再追加とプール close、force と revision conflict の組み合わせ、PITR の実効性、拡張宣言の強制、値サイズ/行サイズ/クエリ timeout、int64 overflow/Inf/NaN、symlink/権限 fallback、`-journal` 権限、エラー分類。
- **KV (`kv_test.go`)**:
  - 強み: TTL 境界/負値、lease contention/fence/期限/解放、認可 matrix、並行 CRUD、copy alias、janitor（明示 interval 時）と Close、nil authz。
  - 欠け: 制御プレーン既定（`JanitorInterval=0`）での期限切れ残留、`fences` の永続リーク、namespace 削除/再追加、Close 後操作、overflow、プロセス再起動相当、大規模 key/value/DoS 上限、holder 再取得/同一性仕様、clock jump/カスタム Now。
- **S3 (`s3_test.go`)**:
  - 強み: 入力検証/CRUD/一覧/prefix/auth matrix/presign の改ざん・expiry・HEAD・content-type、header auth payload hash/unsigned/key/region/skew、canonical query unit、並行 put/get/list、bucket removed の非公開化、raw meta shape。
  - 欠け: HTTP テストが `httptest.NewServer(svc.HTTPHandler())` で **ServeMux/gateway を迂回**しており S3-2 を検出できない。無効 UTF-8/制御文字 key、crash/部分書込みの整合性、1000 件超 list/pagination/max-keys、未来日付 presign/重複 Signature/expiry 境界、body size/streaming/HEAD 読込量、未認証時の pre-auth body 読込み、Content-Type 異常、AWS SDK/公式 SigV4 vector との相互運用、複数 Service 同時利用、bucket 削除→再追加/orphan GC、`ListXml` の制御文字/XML 正規化、Connect read max。
- **横断**: 本番配線（`internal/control/data_test.go`）は `main`/`cache`/`assets` の happy path と viewer 拒否程度で、上記の失敗系・並行削除・設定再適用・HTTP `/s3/` の dot segment を含まない。`data_test.go` の S3 署名テストも 1 件の通常キーのみ。`go test -race` は筆者の追加 scratch ではなくリポジトリ標準タスクで `CGO_ENABLED=1` を使う設定だが、データプレーン固有の race（削除/設定変更/接続再利用）を狙うテストは未整備。

## 推奨する修正順序

1. **SQL-1 / SQL-2 / SQL-3**: まず read-only バイパス、raw Tx 残留、危険 PRAGMA/session reset を修正（同じ「接続セッション管理」根因なのでまとめて authorizer 許可リスト + Tx 文拒否 + 要求後の autocommit/temp cleanup を導入）。
2. **S3-1 / S3-2 / S3-3 / S3-5**: キー検証・HTTP パス保存・atomic metadata + fsync・List pagination を実装。
3. **CFG-1 / CFG-2 / S3-6 / SQL-5**: 削除保護の force 分離、設定削除ライフサイクルと GC/プール close、PITR の明示的未対応化/実装、Delete 競合の排他。
4. **KV-1 / KV-2**: janitor 有効化と fence/namespace ライフサイクル、上限・overflow・再起動仕様の明文化。
5. **S3-4 / SQL-4**: 資源上限（Connect read max、streaming、response size、SQL timeout）。
6. 低リスク所見（SigV4 境界、権限 fallback、情報漏洩、拡張宣言）を段階的に。
