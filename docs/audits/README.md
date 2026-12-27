# MotherBase 独立監査レポート索引（2026-12-20）

## この資料について

- 目的: 16 の独立した検証視点でプロジェクト全体を敵対的に棚卸しした結果を、次の作業担当者が再利用できる形で保存する。
- 実施日: 2026-12-20
- 方法: 各視点を別々の検証サブエージェントへ委任。すべて **リポジトリ読取専用**（スクラッチのみ `/tmp/opencode/` 配下、リポジトリ変更なし）で、実装担当の自己申告・既存テストの green を根拠とせず、実際のコード・設定・ホスト状態・実行結果を確認した。
- 状態: **監査のみ完了。修正は未着手。** 本索引の所見はすべて修正前スナップショットであり、着手前に現在のコードで再確認すること。
- 重要度表記: Critical / High / Medium / Low。レポート内の `Needs Validation` はコード根拠はあるが実環境・外部条件の確認が不足している事項なので、確定事実として扱わないこと。
- 重複: 同じ根本原因（例: 共有 PVC 露出、OIDC 乗っ取り、同一 origin XSS、8080 衝突、クリーンクローン不能）が複数視点で独立に確認されている。これは裏付けが強い一方、修正時は 1 つの根本原因としてまとめて扱うこと。
- 秘密情報検査: 全レポートを gitleaks でスキャンし検出なしを確認済み。
- 原本: 監査直後は `/tmp/opencode/audits/` にあったが、恒久資料として本ディレクトリへコピーした。

## 最初に読む順序

1. `../../HANDOFF.md`（全体像・環境・禁止事項・着手順）
2. `15-process-incident.md`（なぜ前回の最終ゲートが見逃したか）
3. `01-spec-conformance.md`（M1 要件・技術スタックとの差異）
4. `03-security.md`（最優先のセキュリティ問題）
5. `02-environment-ports.md`（ホスト環境・8080 衝突・事前検査）
6. `12-docs-operator-ux.md`（文書・初回導線・アプリ開発者契約）
7. `09-test-quality.md`（テスト・カバレッジ・検証ゲートの実効性）
8. 担当領域のレポート（04〜08, 10, 11, 13, 14, 16）

## レポート一覧

| No | レポート | 視点 | 代表的な確定所見 |
| :--- | :--- | :--- | :--- |
| 01 | [01-spec-conformance.md](01-spec-conformance.md) | M1 要件・技術スタック・プロセス要件適合 | 共有 PVC による ACL 迂回（Critical）、未実装設定の黙認、UI スタック欠落、Wasm Binding 不能、OCI 制約、fast StorageClass 不在、`chi` 等未採用 |
| 02 | [02-environment-ports.md](02-environment-ports.md) | ホスト環境・ポート・衝突安全性 | **8080 を別プロジェクト `cutius-dev` が占有**、inotify 上限 128 と利用逼迫、既存 k3d クラスタ誤再利用リスク、kubeconfig 汚染・一時ファイル残存、固定ポート/全公開 LB |
| 03 | [03-security.md](03-security.md) | セキュリティ脅威モデル | OIDC 乗っ取り（Critical）、共有 PVC、同一 origin/S3 stored XSS、無制限 body/gzip、Argon2 DoS、rate-limit 偽 Bearer 回避、S3 認証前 512MB 読込、operator→admin 昇格、Tailscale/XFF 偽装 |
| 04 | [04-frontend-ui.md](04-frontend-ui.md) | UI 仕様適合・挙動・a11y・UX | `ui-sdk` 皆無（Critical）、OIDC ログイン必ず失敗（実ブラウザ再現）、TanStack/Spectrum 2/uPlot/solid-flow 不採用、Passkey 登録/成果物アップロード UI なし、状態競合、破壊的 SQL 確認回避、a11y 不備、モックがバグを固定 |
| 05 | [05-core-control.md](05-core-control.md) | Core/Control 正確性・不変条件 | OIDC 乗っ取り、OIDC login CSRF、インストーラーの master key 上書き、secrets 並行 Set 破損、WatchLogs 欠落、ETag 不整合、PushConfig 非原子性、YAML merge key 既定巻き戻り、ログページング |
| 06 | [06-data-plane.md](06-data-plane.md) | SQLite / KV / S3 データ基盤 | `PRAGMA query_only=''` による RO バイパス、トランザクションの接続プール残留、PRAGMA 汚染、削除保護/DB ライフサイクル、KV janitor 無効/fencing リセット、S3 UTF-8 キー orphan・非原子書込み・全量メモリ・List 全件走査 |
| 07 | [07-runtime.md](07-runtime.md) | workerd / wazero / pod-wrapper / protocol | 共有 PVC 露出（Critical）、isolate-runner 無認証・NP なし、workerd slot/プロセスリーク、1 リクエストで共有 workerd kill、ストリーミング不可、Wasm Binding 不能、OCI 欠落、静的長期トークン、PID1/孤児/setsid ガード回避、probe 不在 |
| 08 | [08-gateway-mesh-k8s.md](08-gateway-mesh-k8s.md) | Gateway / Zero-Trust Mesh / K8s | 共有 PVC（Critical）、isolate-runner バイパス（Critical）、rate-limit 回避、内部 invoke ACL パスバイパス、probe 不在、control RWO+RollingUpdate、TLS と内部通信破綻/未反映、名前衝突、Reconcile 順序/エラー、OCI、RBAC 過剰 |
| 09 | [09-test-quality.md](09-test-quality.md) | テスト品質・カバレッジ・検証ゲート | workerd 実テスト常時 skip、受入テストが fake Kube/runner 依存、Go カバレッジなし、実クラスタ/実ブラウザ/実プロトコル境界未検証、k3d 欠陥の回帰層なし、モックが不具合を仕様化 |
| 10 | [10-dev-foundation.md](10-dev-foundation.md) | ts-template 回帰・mise・Go 静的検証・AGENTS | **クリーンクローンで API dist 不在により 978 エラー**、README 起動手順不成立、skills 失敗握り潰し/検証 no-op、Node EOL/OSV 更新退行、Connect 2.4.1/2.4.2 混在、Vitest 探索漏れ、Linux 専用 Go、AGENTS 自動強制なし |
| 11 | [11-supply-chain-legal.md](11-supply-chain-legal.md) | 供給網・ライセンス・コンテナ | `sqlite-vec-go` 無ライセンス（Critical）、プロジェクト LICENSE/NOTICE 不在、k3s `curl \| sh` 無固定、bootstrap token ログ/stdout、Docker タグ/checksum 未固定、arm64 不可、`.env` 混入、K8s ハードニング不足 |
| 12 | [12-docs-operator-ux.md](12-docs-operator-ux.md) | 文書・オペレーター/アプリ開発者 UX | クイックスタート新規 clone 失敗（Critical）、**初回 API トークン取得不能（Critical）**、セットアップ/CLI/TLS/公開 URL/ S3 署名 URL の誤り、k3s/既存クラスタ/回復手順なし、Binding 等の開発者契約未文書、未実装機能の現在形記載 |
| 13 | [13-api-protocol.md](13-api-protocol.md) | Proto / Connect / 内部プロトコル整合性 | OIDC 乗っ取り、Web OIDC 不能、API token 既定 admin/初回取得不能、共有 PVC、Pod HTTP/PORT 契約不備、egress 不整合、fast StorageClass、未実装設定黙認、Connect 版重複、CORS `Connect-Timeout-Ms` 欠落、スキーマ説明不足 |
| 14 | [14-reliability-observability.md](14-reliability-observability.md) | 信頼性・容量・並行性・観測性 | 共有 PVC、無制限 body/Argon2 DoS、内部 endpoint が公開 rate-limit に巻き込まれ 20rps 制限、workerd/wasm のリーク・kill、PushConfig 長時間ロック/起動時 reconcile ブロック、readiness/installer 資格情報、容量枯渇、観測性・benchmark 不在 |
| 15 | [15-process-incident.md](15-process-incident.md) | インシデント根本原因・リリースゲート失敗 | 仕様→受入基準のトレーサビリティ不在、green=完了と誤認、環境/クリーンクローン/実クラスタ/実ブラウザ/供給網の検証欠落、未承認逸脱の見逃し、並列委任の相互レビュー欠落、是正プロセス案 |
| 16 | [16-reproducibility-platform.md](16-reproducibility-platform.md) | クリーンクローン・移植性・再現性 | 未コミット 331 ファイルで clone 不能、setup 後 API dist 不在で失敗、README `build:image`→`./dist/mb` 不成立、Docker arm64 不可、`.env` 混入、GOTMPDIR/gcc/git/curl 前提不足、Linux 専用 Go、`emptyOutDir:false` の古い資産埋込み |

## 横断的な根本原因（重複をまとめた見取り図）

1. **テナント分離の設計破綻**: 全ワークロードへの共有 PVC マウント、isolate-runner の無認証到達、NetworkPolicy 欠落、管理 UI とワークロード/S3 の同一 origin。→ 01 C1 / 03 F-02〜F-04,F-16 / 07 R-01,R-02 / 08 F-01,F-02 / 13 R-01 / 14 C-01。
2. **認証・権限の境界破綻**: OIDC の subject 未保存・既存 admin 結合、UI の OIDC redirect 不整合、perimeter 全員 admin/ヘッダー偽装、operator→admin 昇格、初回トークン導線不能。→ 03 F-01,F-08,F-09,F-17 / 04 F-02 / 05 C-1,C-2 / 12 CRIT-2 / 13 A-01〜A-03。
3. **未認証 DoS と無制限資源**: body/gzip/timeout、Argon2、S3 512MB、rate-limit 回避、SQLite クエリ資源、KV/log/artifact/S3 蓄積、workerd/wazero リーク。→ 03 F-05〜F-07 / 06 / 07 / 08 F-03 / 14。
4. **原子的でない制御・データ更新**: secrets 並行更新、installer の master key 上書き、PushConfig 非原子性/ETag/再試行不能、S3 二ファイル更新、削除保護と force の混同。→ 05 C-3〜C-7 / 06 CFG,S3-3 / 08 F-11 / 14 C-10。
5. **K8s/TLS/導入の実運用不備**: probe/readiness、RWO+RollingUpdate、fast StorageClass、TLS と内部通信、k3s image/公開 URL/443、Reconcile 順序・エラー。→ 01 H5,H8 / 08 F-05〜F-09 / 12 HIGH-3,4 / 13 R-02,R-04。
6. **環境・再現性の盲点**: 8080 を `cutius-dev` が占有、inotify 128、k3d 誤再利用/kubeconfig 汚染、クリーンクローン不能、README 手順不成立、arm64 不可、Docker context に `.env`。→ 02 / 10 H-01,H-02 / 12 CRIT-1 / 15 / 16。
7. **仕様逸脱と未実装の混在**: UI スタック（ui-sdk/TanStack/Spectrum 2/uPlot/solid-flow）、`chi` 等未採用、未実装 trigger/CRDT/Topic/PITR/egress/GPU/Wasm/OCI の黙認、UI 機能欠落。→ 01 / 04 / 12 / 13。
8. **検証・供給網の信頼不足**: 実 workerd テスト skip、fake Kube/runner 受入、実ブラウザ/実クラスタ/プロトコル境界なし、モックがバグを固定、Go ライセンス/カバレッジなし、`luist18` 無ライセンス、Docker/k3s 未固定。→ 09 / 11 / 15 / 16。

## 修正時の運用

- 各所見は修正後に「対応する回帰テスト（可能なら実クラスタ/実ブラウザ/実サーバー境界）」を追加し、本レポートの該当項目との対応を最終報告に記載する。
- 本ディレクトリのレポートは削除・上書きしない。修正完了後も「監査時点の証拠」として保持し、追加監査は新しいファイル（例: `docs/audits/2026-12-21/` 等）に分けると履歴を追いやすい。
- 「Needs Validation」項目は、実環境で確認できた場合のみ確定所見へ昇格する。逆にコード根拠が明確な Critical/High は、修正・回帰テストなしに完了扱いにしない。
