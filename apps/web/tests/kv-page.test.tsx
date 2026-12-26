import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  KVGetResponseSchema,
  KVSetResponseSchema,
  KVDeleteResponseSchema,
  LeaseRenewResponseSchema,
  LeaseAcquireResponseSchema,
  LeaseReleaseResponseSchema,
} from "@motherbase/api";
import { vi, test, expect, describe } from "vite-plus/test";

import { formatExpiry, decodeKvValue, parseTtlInput, parseLeaseTtlInput } from "../src/_kv.js";
import { KvPage } from "../src/screens/kv-page.js";
import { click, waitFor, findButton, setFieldValue, inputBySelector } from "./_dom.js";
import { createFakeClients } from "./_fake-clients.js";
import { mount } from "./_render.js";

void describe("KV ヘルパー", () => {
  test("parseTtlInput は空を 0、不正を null にする", () => {
    // Assert
    expect(parseTtlInput("")).toBe(0n);
    expect(parseTtlInput(" 30 ")).toBe(30n);
    expect(parseTtlInput("0")).toBe(0n);
    expect(parseTtlInput("-1")).toBeNull();
    expect(parseTtlInput("1.5")).toBeNull();
    expect(parseTtlInput("abc")).toBeNull();
  });

  test("parseLeaseTtlInput は 1 以上の整数だけを許可する", () => {
    // Assert
    expect(parseLeaseTtlInput("")).toBeNull();
    expect(parseLeaseTtlInput("0")).toBeNull();
    expect(parseLeaseTtlInput("-1")).toBeNull();
    expect(parseLeaseTtlInput("abc")).toBeNull();
    expect(parseLeaseTtlInput(" 1 ")).toBe(1n);
    expect(parseLeaseTtlInput("30")).toBe(30n);
  });

  test("decodeKvValue は UTF-8 をテキスト、非 UTF-8 を Base64 に変換する", () => {
    // Act
    const text = decodeKvValue(new TextEncoder().encode("hello"));
    const binary = decodeKvValue(new Uint8Array([0xff, 0x00, 0x41]));

    // Assert
    expect(text).toEqual({
      text: "hello",
      binary: false,
    });
    expect(binary).toEqual({
      text: "/wBB",
      binary: true,
    });
  });

  test("formatExpiry は空を無期限として扱う", () => {
    // Assert
    expect(formatExpiry("")).toBe("無期限");
    expect(formatExpiry("  ")).toBe("無期限");
    expect(formatExpiry("2026-01-02T03:04:05Z")).not.toBe("無期限");
  });
});

void describe("KvPage", () => {
  test("キーの取得・保存・削除と検証を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const get = vi
      .fn<typeof clients.kv.get>()
      .mockResolvedValueOnce(
        create(KVGetResponseSchema, {
          found: true,
          value: new TextEncoder().encode("hello"),
          expiresAt: "2026-01-03T00:00:00Z",
        }),
      )
      .mockResolvedValueOnce(create(KVGetResponseSchema, { found: false }))
      .mockRejectedValueOnce(new ConnectError("kv down", Code.Unavailable));
    clients.kv.get = get;
    const set = vi
      .fn<typeof clients.kv.set>()
      .mockResolvedValueOnce(create(KVSetResponseSchema, { expiresAt: "2026-01-03T00:00:00Z" }));
    clients.kv.set = set;
    const remove = vi
      .fn<typeof clients.kv.delete>()
      .mockRejectedValueOnce(new ConnectError("delete failed", Code.FailedPrecondition))
      .mockResolvedValueOnce(create(KVDeleteResponseSchema, { deleted: true }))
      .mockResolvedValueOnce(create(KVDeleteResponseSchema, { deleted: false }));
    clients.kv.delete = remove;
    const view = mount(() => <KvPage clients={clients} />);

    // Act / Assert
    click(findButton(view.container, "取得"));
    expect(view.container.textContent).toContain("名前空間とキーを入力してください。");
    click(findButton(view.container, "通知を閉じる"));
    click(findButton(view.container, "取得"));
    expect(view.container.textContent).toContain("名前空間とキーを入力してください。");

    setFieldValue(inputBySelector(view.container, "#kv-namespace"), " cache ");
    setFieldValue(inputBySelector(view.container, "#kv-key"), " greeting ");
    click(findButton(view.container, "取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("hello");
    });
    expect(get).toHaveBeenLastCalledWith({
      key: "greeting",
      namespace: "cache",
    });
    expect(view.container.textContent).toContain("発見");
    expect(view.container.textContent).toContain("5 B");

    click(findButton(view.container, "取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("見つかりませんでした");
    });

    click(findButton(view.container, "取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(kv down)");
    });
    click(findButton(view.container, "通知を閉じる"));

    setFieldValue(inputBySelector(view.container, "#kv-ttl"), "abc");
    setFieldValue(inputBySelector(view.container, "#kv-value"), "saved value");
    click(findButton(view.container, "保存"));
    expect(view.container.textContent).toContain("TTL は 0 以上の整数（秒）で入力してください。");

    setFieldValue(inputBySelector(view.container, "#kv-ttl"), "60");
    click(findButton(view.container, "保存"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("キー「greeting」を保存しました");
    });
    expect(set).toHaveBeenCalledWith({
      key: "greeting",
      value: new TextEncoder().encode("saved value"),
      namespace: "cache",
      ttlSeconds: 60n,
    });

    click(findButton(view.container, "削除…"));
    expect(document.body.textContent).toContain("キーの削除");
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(document.body.textContent).toContain("(delete failed)");
    });
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("キー「greeting」を削除しました。");
    });
    expect(remove).toHaveBeenLastCalledWith({
      key: "greeting",
      namespace: "cache",
    });

    click(findButton(view.container, "削除…"));
    click(findButton(document.body, "削除する"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("キー「greeting」は存在しませんでした。");
    });

    setFieldValue(inputBySelector(view.container, "#kv-key"), "");
    click(findButton(view.container, "削除…"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  test("非 UTF-8 の値は破損させず Base64 表示にする", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.kv.get = vi.fn(async () =>
      create(KVGetResponseSchema, {
        found: true,
        value: new Uint8Array([0xff, 0x00, 0x41]),
        expiresAt: "2026-01-03T00:00:00Z",
      }),
    );
    const view = mount(() => <KvPage clients={clients} />);

    // Act
    setFieldValue(inputBySelector(view.container, "#kv-namespace"), "cache");
    setFieldValue(inputBySelector(view.container, "#kv-key"), "binary");
    click(findButton(view.container, "取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("/wBB");
    });

    // Assert
    expect(view.container.textContent).toContain("値（Base64 表示）");
    expect(view.container.textContent).toContain("UTF-8 テキストではないため Base64");
    expect(view.container.textContent).not.toContain("\uFFFD");
    expect(inputBySelector(view.container, "#kv-value").value).toBe("");
  });

  test("リースの取得・更新・解放と失敗時の状態を処理する", async () => {
    // Arrange
    const clients = createFakeClients();
    const acquire = vi
      .fn<typeof clients.kv.leaseAcquire>()
      .mockRejectedValueOnce(new ConnectError("lease down", Code.Unavailable))
      .mockResolvedValueOnce(create(LeaseAcquireResponseSchema, { acquired: false }))
      .mockResolvedValueOnce(
        create(LeaseAcquireResponseSchema, {
          leaseId: "lease-1",
          acquired: true,
          expiresAt: "2026-01-03T00:00:00Z",
          fencingToken: 7n,
        }),
      )
      .mockResolvedValueOnce(create(LeaseAcquireResponseSchema, { acquired: false }))
      .mockResolvedValueOnce(
        create(LeaseAcquireResponseSchema, {
          leaseId: "lease-2",
          acquired: true,
          expiresAt: "2026-01-03T02:00:00Z",
          fencingToken: 8n,
        }),
      )
      .mockResolvedValueOnce(
        create(LeaseAcquireResponseSchema, {
          leaseId: "lease-3",
          acquired: true,
          expiresAt: "2026-01-03T03:00:00Z",
          fencingToken: 9n,
        }),
      );
    clients.kv.leaseAcquire = acquire;
    const renew = vi
      .fn<typeof clients.kv.leaseRenew>()
      .mockRejectedValueOnce(new ConnectError("renew failed", Code.Unavailable))
      .mockResolvedValueOnce(
        create(LeaseRenewResponseSchema, {
          renewed: true,
          expiresAt: "2026-01-03T01:00:00Z",
        }),
      )
      .mockResolvedValueOnce(create(LeaseRenewResponseSchema, { renewed: false }));
    clients.kv.leaseRenew = renew;
    const release = vi
      .fn<typeof clients.kv.leaseRelease>()
      .mockRejectedValueOnce(new ConnectError("release failed", Code.Unavailable))
      .mockResolvedValueOnce(create(LeaseReleaseResponseSchema, { released: false }))
      .mockResolvedValueOnce(create(LeaseReleaseResponseSchema, { released: true }));
    clients.kv.leaseRelease = release;
    const view = mount(() => <KvPage clients={clients} />);

    // Act / Assert
    click(findButton(view.container, "リース取得"));
    expect(view.container.textContent).toContain(
      "リースの名前空間・名前・ホルダーを入力してください。",
    );
    expect(findButton(view.container, "更新").disabled).toBe(true);
    expect(findButton(view.container, "解放").disabled).toBe(true);

    setFieldValue(inputBySelector(view.container, "#lease-namespace"), "jobs");
    setFieldValue(inputBySelector(view.container, "#lease-name"), "nightly");
    setFieldValue(inputBySelector(view.container, "#lease-holder"), "worker-1");
    setFieldValue(inputBySelector(view.container, "#lease-ttl"), "bad");
    click(findButton(view.container, "リース取得"));
    expect(view.container.textContent).toContain(
      "リースの TTL は 1 以上の整数（秒）で入力してください。",
    );
    setFieldValue(inputBySelector(view.container, "#lease-ttl"), "0");
    click(findButton(view.container, "リース取得"));
    expect(view.container.textContent).toContain(
      "リースの TTL は 1 以上の整数（秒）で入力してください。",
    );
    expect(acquire).not.toHaveBeenCalled();
    setFieldValue(inputBySelector(view.container, "#lease-ttl"), "30");
    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(lease down)");
    });
    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リースを取得できませんでした");
    });
    expect(findButton(view.container, "更新").disabled).toBe(true);
    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リース「nightly」を取得しました");
    });
    expect(acquire).toHaveBeenLastCalledWith({
      name: "nightly",
      holder: "worker-1",
      namespace: "jobs",
      ttlSeconds: 30n,
    });
    expect(view.container.textContent).toContain("lease-1");
    expect(view.container.textContent).toContain("7");

    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("保持中のリース情報は維持しています");
    });
    expect(view.container.textContent).toContain("lease-1");
    expect(findButton(view.container, "更新").disabled).toBe(false);
    expect(findButton(view.container, "解放").disabled).toBe(false);

    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(renew failed)");
    });
    expect(view.container.textContent).toContain("lease-1");
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リース「nightly」を更新しました");
    });
    expect(renew).toHaveBeenLastCalledWith({
      name: "nightly",
      leaseId: "lease-1",
      namespace: "jobs",
      ttlSeconds: 30n,
    });
    expect(view.container.textContent).toContain("lease-1");
    click(findButton(view.container, "更新"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リースの更新に失敗しました");
    });
    expect(view.container.textContent).not.toContain("lease-1");
    expect(view.container.textContent).not.toContain("フェンシングトークン");
    expect(findButton(view.container, "更新").disabled).toBe(true);
    expect(findButton(view.container, "解放").disabled).toBe(true);

    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("lease-2");
    });
    expect(view.container.textContent).toContain("8");
    click(findButton(view.container, "解放"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("(release failed)");
    });
    expect(view.container.textContent).toContain("lease-2");
    expect(findButton(view.container, "解放").disabled).toBe(false);
    click(findButton(view.container, "解放"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リースの解放に失敗しました");
    });
    expect(view.container.textContent).not.toContain("lease-2");
    expect(view.container.textContent).not.toContain("フェンシングトークン");
    expect(findButton(view.container, "更新").disabled).toBe(true);
    expect(findButton(view.container, "解放").disabled).toBe(true);

    click(findButton(view.container, "リース取得"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("lease-3");
    });
    click(findButton(view.container, "解放"));
    await waitFor(() => {
      expect(view.container.textContent).toContain("リース「nightly」を解放しました。");
    });
    expect(release).toHaveBeenLastCalledWith({
      name: "nightly",
      leaseId: "lease-3",
      namespace: "jobs",
    });
    expect(findButton(view.container, "更新").disabled).toBe(true);
    expect(findButton(view.container, "解放").disabled).toBe(true);
  });
});
