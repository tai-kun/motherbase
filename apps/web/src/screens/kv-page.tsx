import type { MotherbaseClients } from "@motherbase/api";
import type { JSX } from "@solidjs/web";
import { Show, createSignal } from "solid-js";

import { textToBytes } from "../_base64.js";
import { describeError } from "../_errors.js";
import { formatBytes } from "../_format.js";
import { formatExpiry, decodeKvValue, parseTtlInput, parseLeaseTtlInput } from "../_kv.js";
import { Badge, Modal, Banner } from "../components/ui.js";

import shared from "../components/page.module.css";
import styles from "./kv-page.module.css";

export interface KvPageProps {
  readonly clients: MotherbaseClients;
}

interface GetResult {
  readonly namespace: string;
  readonly key: string;
  readonly found: boolean;
  readonly valueText: string;
  readonly binary: boolean;
  readonly sizeBytes: number;
  readonly expiresAt: string;
}

interface LeaseInfo {
  readonly namespace: string;
  readonly name: string;
  readonly holder: string;
  readonly leaseId: string;
  readonly fencingToken: bigint;
  readonly expiresAt: string;
}

interface Notice {
  readonly tone: "info" | "success" | "warning" | "error";
  readonly text: string;
}

type Action = "get" | "set" | "delete" | "acquire" | "renew" | "release";

/** KV の取得・保存・削除とリース操作を行う画面です。 */
export function KvPage(props: KvPageProps): JSX.Element {
  const [kvNamespace, setKvNamespace] = createSignal("");
  const [key, setKey] = createSignal("");
  const [ttlText, setTtlText] = createSignal("0");
  const [valueText, setValueText] = createSignal("");
  const [busy, setBusy] = createSignal<Action | null>(null);
  const [error, setError] = createSignal<string | null>(null);
  const [notice, setNotice] = createSignal<Notice | null>(null);
  const [getResult, setGetResult] = createSignal<GetResult | null>(null);
  const [deleteOpen, setDeleteOpen] = createSignal(false);
  const [deleteError, setDeleteError] = createSignal<string | null>(null);

  const [leaseNamespace, setLeaseNamespace] = createSignal("");
  const [leaseName, setLeaseName] = createSignal("");
  const [leaseHolder, setLeaseHolder] = createSignal("");
  const [leaseTtlText, setLeaseTtlText] = createSignal("30");
  const [leaseInfo, setLeaseInfo] = createSignal<LeaseInfo | null>(null);

  const resetMessages = (): void => {
    setError(null);
    setNotice(null);
    setDeleteError(null);
  };

  const validateKey = (): { key: string; namespace: string } | null => {
    const namespace = kvNamespace().trim();
    const trimmedKey = key().trim();
    if (namespace === "" || trimmedKey === "") {
      setError("名前空間とキーを入力してください。");

      return null;
    }

    return {
      key: trimmedKey,
      namespace,
    };
  };

  const handleGet = async (): Promise<void> => {
    resetMessages();
    const target = validateKey();
    if (target === null) {
      return;
    }
    setBusy("get");
    try {
      const response = await props.clients.kv.get(target);
      const decoded = decodeKvValue(response.value);
      setGetResult({
        key: target.key,
        found: response.found,
        binary: decoded.binary,
        expiresAt: response.expiresAt,
        namespace: target.namespace,
        sizeBytes: response.value.length,
        valueText: decoded.text,
      });
    } catch (error_) {
      setGetResult(null);
      setError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  const handleSet = async (): Promise<void> => {
    resetMessages();
    const target = validateKey();
    if (target === null) {
      return;
    }
    const ttlSeconds = parseTtlInput(ttlText());
    if (ttlSeconds === null) {
      setError("TTL は 0 以上の整数（秒）で入力してください。");

      return;
    }
    setBusy("set");
    try {
      const response = await props.clients.kv.set({
        ...target,
        value: textToBytes(valueText()),
        ttlSeconds,
      });
      setNotice({
        text: `キー「${target.key}」を保存しました（有効期限: ${formatExpiry(response.expiresAt)}）。`,
        tone: "success",
      });
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  const openDelete = (): void => {
    resetMessages();
    if (validateKey() === null) {
      return;
    }
    setDeleteOpen(true);
  };

  const handleDelete = async (): Promise<void> => {
    const target = validateKey();
    if (target === null) {
      return;
    }
    setBusy("delete");
    setDeleteError(null);
    try {
      const response = await props.clients.kv.delete(target);
      setDeleteOpen(false);
      setGetResult(null);
      setNotice({
        text: response.deleted
          ? `キー「${target.key}」を削除しました。`
          : `キー「${target.key}」は存在しませんでした。`,
        tone: response.deleted ? "success" : "info",
      });
    } catch (error_) {
      setDeleteError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  const validateLeaseTarget = (): { name: string; holder: string; namespace: string } | null => {
    const namespace = leaseNamespace().trim();
    const name = leaseName().trim();
    const holder = leaseHolder().trim();
    if (namespace === "" || name === "" || holder === "") {
      setError("リースの名前空間・名前・ホルダーを入力してください。");

      return null;
    }

    return {
      name,
      holder,
      namespace,
    };
  };

  const handleAcquire = async (): Promise<void> => {
    resetMessages();
    const target = validateLeaseTarget();
    if (target === null) {
      return;
    }
    const ttlSeconds = parseLeaseTtlInput(leaseTtlText());
    if (ttlSeconds === null) {
      setError("リースの TTL は 1 以上の整数（秒）で入力してください。");

      return;
    }
    setBusy("acquire");
    try {
      const response = await props.clients.kv.leaseAcquire({
        ...target,
        ttlSeconds,
      });
      if (!response.acquired) {
        setNotice({
          text:
            leaseInfo() === null
              ? "リースを取得できませんでした（既に保持されています）。"
              : "リースを取得できませんでした（既に保持されています）。保持中のリース情報は維持しています。",
          tone: "warning",
        });

        return;
      }
      setLeaseInfo({
        ...target,
        leaseId: response.leaseId,
        fencingToken: response.fencingToken,
        expiresAt: response.expiresAt,
      });
      setNotice({
        text: `リース「${target.name}」を取得しました（有効期限: ${formatExpiry(response.expiresAt)}）。`,
        tone: "success",
      });
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  const handleRenew = async (): Promise<void> => {
    resetMessages();
    const current = leaseInfo();
    if (current === null) {
      setError("更新するリースがありません。先にリースを取得してください。");

      return;
    }
    const ttlSeconds = parseLeaseTtlInput(leaseTtlText());
    if (ttlSeconds === null) {
      setError("リースの TTL は 1 以上の整数（秒）で入力してください。");

      return;
    }
    setBusy("renew");
    try {
      const response = await props.clients.kv.leaseRenew({
        name: current.name,
        leaseId: current.leaseId,
        namespace: current.namespace,
        ttlSeconds,
      });
      if (!response.renewed) {
        setLeaseInfo(null);
        setNotice({
          text: "リースの更新に失敗しました。期限切れまたは失効したため、保持中の表示を解除しました。再度取得してください。",
          tone: "warning",
        });

        return;
      }
      setLeaseInfo({
        ...current,
        expiresAt: response.expiresAt,
      });
      setNotice({
        text: `リース「${current.name}」を更新しました（有効期限: ${formatExpiry(response.expiresAt)}）。`,
        tone: "success",
      });
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  const handleRelease = async (): Promise<void> => {
    resetMessages();
    const current = leaseInfo();
    if (current === null) {
      setError("解放するリースがありません。先にリースを取得してください。");

      return;
    }
    setBusy("release");
    try {
      const response = await props.clients.kv.leaseRelease({
        name: current.name,
        leaseId: current.leaseId,
        namespace: current.namespace,
      });
      if (!response.released) {
        setLeaseInfo(null);
        setNotice({
          text: "リースの解放に失敗しました。すでに失効または解放されているため、保持中の表示を解除しました。",
          tone: "warning",
        });

        return;
      }
      setLeaseInfo(null);
      setNotice({
        text: `リース「${current.name}」を解放しました。`,
        tone: "success",
      });
    } catch (error_) {
      setError(describeError(error_));
    } finally {
      setBusy(null);
    }
  };

  return (
    <div class={shared["page"]}>
      <header class={shared["pageHeader"]}>
        <div class={shared["pageHeading"]}>
          <h1 class={shared["pageTitle"]}>KV</h1>
          <p class={shared["pageDescription"]}>
            キーバリューストアの値とリースを管理します。値は UTF-8 テキストとして保存します。UTF-8
            ではない値は Base64 で表示されるため、編集・再保存すると内容が変わります。
          </p>
        </div>
      </header>

      <Show when={error()}>
        <Banner tone="error" onDismiss={() => setError(null)}>
          {error()}
        </Banner>
      </Show>
      <Show when={notice()}>
        {(current) => (
          <Banner tone={current().tone} onDismiss={() => setNotice(null)}>
            {current().text}
          </Banner>
        )}
      </Show>

      <div class={shared["gridTwo"]}>
        <section class={shared["card"]} aria-labelledby="kv-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="kv-heading" class={shared["cardTitle"]}>
                キーバリュー
              </h2>
              <p class={shared["cardSubtitle"]}>取得・保存・削除（TTL は秒、0 は無期限）</p>
            </div>
            <Show when={busy() === "get"}>
              <Badge tone="info">取得中…</Badge>
            </Show>
          </div>
          <div class={shared["cardBody"]}>
            <div class={shared["toolbar"]}>
              <div class={shared["field"]}>
                <label for="kv-namespace" class={shared["fieldLabel"]}>
                  名前空間
                </label>
                <input
                  id="kv-namespace"
                  type="text"
                  class={shared["input"]}
                  value={kvNamespace()}
                  placeholder="例: cache"
                  onInput={(event) => setKvNamespace(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="kv-key" class={shared["fieldLabel"]}>
                  キー
                </label>
                <input
                  id="kv-key"
                  type="text"
                  class={shared["input"]}
                  value={key()}
                  placeholder="例: session:42"
                  onInput={(event) => setKey(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="kv-ttl" class={shared["fieldLabel"]}>
                  TTL（秒・0 は無期限）
                </label>
                <input
                  id="kv-ttl"
                  type="text"
                  class={shared["input"]}
                  value={ttlText()}
                  inputmode="numeric"
                  onInput={(event) => setTtlText(event.currentTarget.value)}
                />
              </div>
            </div>
            <div class={shared["field"]}>
              <label for="kv-value" class={shared["fieldLabel"]}>
                値
              </label>
              <textarea
                id="kv-value"
                rows={5}
                class={shared["textarea"]}
                value={valueText()}
                placeholder="保存するテキスト"
                onInput={(event) => setValueText(event.currentTarget.value)}
              />
            </div>
            <div class={styles["actions"]}>
              <button
                type="button"
                class={[shared["button"], shared["buttonPrimary"]]}
                disabled={busy() !== null}
                onClick={() => void handleGet()}
              >
                {busy() === "get" ? "取得中…" : "取得"}
              </button>
              <button
                type="button"
                class={shared["button"]}
                disabled={busy() !== null}
                onClick={() => void handleSet()}
              >
                {busy() === "set" ? "保存中…" : "保存"}
              </button>
              <button
                type="button"
                class={[shared["button"], shared["buttonDanger"]]}
                disabled={busy() !== null}
                onClick={() => openDelete()}
              >
                削除…
              </button>
            </div>
            <Show when={getResult()}>
              {(result) => (
                <div class={styles["resultPanel"]}>
                  <Show
                    when={result().found}
                    fallback={
                      <Banner tone="info">
                        キー「{result().key}」は名前空間「{result().namespace}
                        」に見つかりませんでした。
                      </Banner>
                    }
                  >
                    <div class={styles["resultHeader"]}>
                      <strong>
                        {result().namespace} / {result().key}
                      </strong>
                      <Badge tone="success">発見</Badge>
                    </div>
                    <dl class={shared["metaGrid"]}>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>サイズ</dt>
                        <dd class={shared["metaValue"]}>{formatBytes(result().sizeBytes)}</dd>
                      </div>
                      <div class={shared["metaItem"]}>
                        <dt class={shared["metaTerm"]}>有効期限</dt>
                        <dd class={shared["metaValue"]}>{formatExpiry(result().expiresAt)}</dd>
                      </div>
                    </dl>
                    <Show when={result().binary}>
                      <Banner tone="warning">
                        この値は UTF-8 テキストではないため Base64
                        で表示しています。テキスト欄へ貼り付けて保存すると内容が変わるため、再保存は避けてください。
                      </Banner>
                    </Show>
                    <span class={shared["fieldLabel"]}>
                      {result().binary ? "値（Base64 表示）" : "値（UTF-8）"}
                    </span>
                    <pre class={styles["valueBlock"]}>
                      {result().valueText === "" ? "（空の値）" : result().valueText}
                    </pre>
                  </Show>
                </div>
              )}
            </Show>
          </div>
        </section>

        <section class={shared["card"]} aria-labelledby="lease-heading">
          <div class={shared["cardHeader"]}>
            <div>
              <h2 id="lease-heading" class={shared["cardTitle"]}>
                リース
              </h2>
              <p class={shared["cardSubtitle"]}>分散ロックの取得・更新・解放</p>
            </div>
            <Show when={busy() === "acquire" || busy() === "renew" || busy() === "release"}>
              <Badge tone="info">処理中…</Badge>
            </Show>
          </div>
          <div class={shared["cardBody"]}>
            <div class={shared["toolbar"]}>
              <div class={shared["field"]}>
                <label for="lease-namespace" class={shared["fieldLabel"]}>
                  名前空間
                </label>
                <input
                  id="lease-namespace"
                  type="text"
                  class={shared["input"]}
                  value={leaseNamespace()}
                  placeholder="例: jobs"
                  onInput={(event) => setLeaseNamespace(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="lease-name" class={shared["fieldLabel"]}>
                  リース名
                </label>
                <input
                  id="lease-name"
                  type="text"
                  class={shared["input"]}
                  value={leaseName()}
                  placeholder="例: nightly-job"
                  onInput={(event) => setLeaseName(event.currentTarget.value)}
                />
              </div>
            </div>
            <div class={shared["toolbar"]}>
              <div class={shared["field"]}>
                <label for="lease-holder" class={shared["fieldLabel"]}>
                  ホルダー
                </label>
                <input
                  id="lease-holder"
                  type="text"
                  class={shared["input"]}
                  value={leaseHolder()}
                  placeholder="例: worker-1"
                  onInput={(event) => setLeaseHolder(event.currentTarget.value)}
                />
              </div>
              <div class={shared["field"]}>
                <label for="lease-ttl" class={shared["fieldLabel"]}>
                  TTL（秒・1 以上）
                </label>
                <input
                  id="lease-ttl"
                  type="text"
                  class={shared["input"]}
                  value={leaseTtlText()}
                  inputmode="numeric"
                  onInput={(event) => setLeaseTtlText(event.currentTarget.value)}
                />
              </div>
            </div>
            <div class={styles["actions"]}>
              <button
                type="button"
                class={[shared["button"], shared["buttonPrimary"]]}
                disabled={busy() !== null}
                onClick={() => void handleAcquire()}
              >
                {busy() === "acquire" ? "取得中…" : "リース取得"}
              </button>
              <button
                type="button"
                class={shared["button"]}
                disabled={busy() !== null || leaseInfo() === null}
                onClick={() => void handleRenew()}
              >
                {busy() === "renew" ? "更新中…" : "更新"}
              </button>
              <button
                type="button"
                class={[shared["button"], shared["buttonDanger"]]}
                disabled={busy() !== null || leaseInfo() === null}
                onClick={() => void handleRelease()}
              >
                {busy() === "release" ? "解放中…" : "解放"}
              </button>
            </div>
            <Show when={leaseInfo()}>
              {(lease) => (
                <div class={styles["resultPanel"]}>
                  <div class={styles["resultHeader"]}>
                    <strong>
                      {lease().namespace} / {lease().name}
                    </strong>
                    <Badge tone="info">保持中</Badge>
                  </div>
                  <dl class={shared["metaGrid"]}>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>リース ID</dt>
                      <dd class={[shared["metaValue"], shared["mono"], shared["breakAll"]]}>
                        {lease().leaseId || "—"}
                      </dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>フェンシングトークン</dt>
                      <dd class={shared["metaValue"]}>{lease().fencingToken.toString()}</dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>ホルダー</dt>
                      <dd class={shared["metaValue"]}>{lease().holder}</dd>
                    </div>
                    <div class={shared["metaItem"]}>
                      <dt class={shared["metaTerm"]}>有効期限</dt>
                      <dd class={shared["metaValue"]}>{formatExpiry(lease().expiresAt)}</dd>
                    </div>
                  </dl>
                </div>
              )}
            </Show>
          </div>
        </section>
      </div>

      <Show when={deleteOpen()}>
        <Modal
          tone="danger"
          title="キーの削除"
          footer={
            <>
              <button
                type="button"
                class={shared["button"]}
                disabled={busy() === "delete"}
                onClick={() => setDeleteOpen(false)}
              >
                キャンセル
              </button>
              <button
                type="button"
                class={[shared["button"], shared["buttonDanger"]]}
                disabled={busy() === "delete"}
                onClick={() => void handleDelete()}
              >
                {busy() === "delete" ? "削除中…" : "削除する"}
              </button>
            </>
          }
          onClose={() => {
            if (busy() !== "delete") {
              setDeleteOpen(false);
            }
          }}
        >
          <Show when={deleteError()}>
            <Banner tone="error">{deleteError()}</Banner>
          </Show>
          <p>
            名前空間「<strong>{kvNamespace().trim()}</strong>」のキー「
            <strong>{key().trim()}</strong>」を削除します。この操作は元に戻せません。
          </p>
        </Modal>
      </Show>
    </div>
  );
}
