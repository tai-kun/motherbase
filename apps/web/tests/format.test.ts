import { test, expect, describe } from "vite-plus/test";

import {
  percentOf,
  formatLoad,
  formatBytes,
  shortDigest,
  clampPercent,
  formatUptime,
  formatPercent,
  formatTimestamp,
} from "../src/_format.js";

void describe("formatBytes", () => {
  test.for([
    {
      input: 0,
      expected: "0 B",
    },
    {
      input: -5,
      expected: "0 B",
    },
    {
      input: Number.NaN,
      expected: "0 B",
    },
    {
      input: 512,
      expected: "512 B",
    },
    {
      input: 1024,
      expected: "1.0 KiB",
    },
    {
      input: 1024 * 1024 * 1.5,
      expected: "1.5 MiB",
    },
    {
      input: 1024n ** 3n * 2n,
      expected: "2.0 GiB",
    },
    {
      input: 1024n ** 4n,
      expected: "1.0 TiB",
    },
    {
      input: 1024n ** 5n,
      expected: "1024.0 TiB",
    },
  ])("$input -> $expected", ({ input, expected }) => {
    // Act / Assert
    expect(formatBytes(input)).toBe(expected);
  });
});

void describe("使用率ヘルパー", () => {
  test("clampPercent は 0〜100 と NaN を安全に扱う", () => {
    // Assert
    expect(clampPercent(-3)).toBe(0);
    expect(clampPercent(120)).toBe(100);
    expect(clampPercent(42.5)).toBe(42.5);
    expect(clampPercent(Number.NaN)).toBe(0);
  });

  test("percentOf は割合を計算し、合計が 0 以下なら 0 を返す", () => {
    // Assert
    expect(percentOf(50n, 200n)).toBe(25);
    expect(percentOf(10, 0)).toBe(0);
    expect(percentOf(10, -1)).toBe(0);
    expect(percentOf(500, 100)).toBe(100);
  });

  test("formatPercent と formatLoad を整形する", () => {
    // Assert
    expect(formatPercent(33.333)).toBe("33.3%");
    expect(formatPercent(150)).toBe("100.0%");
    expect(formatLoad(1.234)).toBe("1.23");
    expect(formatLoad(-1)).toBe("0.00");
    expect(formatLoad(Number.NaN)).toBe("0.00");
  });
});

void describe("formatUptime", () => {
  test.for([
    {
      input: 0,
      expected: "0秒",
    },
    {
      input: 45,
      expected: "45秒",
    },
    {
      input: 125,
      expected: "2分 5秒",
    },
    {
      input: 3661,
      expected: "1時間 1分",
    },
    {
      input: 90_061n,
      expected: "1日 1時間 1分",
    },
    {
      input: -10,
      expected: "0秒",
    },
  ])("$input 秒 -> $expected", ({ input, expected }) => {
    // Act / Assert
    expect(formatUptime(input)).toBe(expected);
  });

  test("非有限の値は 0秒 を返す", () => {
    // Assert
    expect(formatUptime(Number.POSITIVE_INFINITY)).toBe("0秒");
  });
});

void describe("formatTimestamp", () => {
  test("空文字はダッシュを返す", () => {
    // Assert
    expect(formatTimestamp("  ")).toBe("—");
  });

  test("不正な日付は入力をそのまま返す", () => {
    // Assert
    expect(formatTimestamp("not-a-date")).toBe("not-a-date");
  });

  test("ローカル時刻でゼロ詰め整形する", () => {
    // Arrange
    const date = new Date(2026, 0, 2, 3, 4, 5);

    // Act / Assert
    expect(formatTimestamp(date.toISOString())).toBe("2026/01/02 03:04:05");
  });
});

void describe("shortDigest", () => {
  test("空のダイジェストはダッシュ", () => {
    // Assert
    expect(shortDigest(" ")).toBe("—");
  });

  test("短いダイジェストはそのまま、長い場合は省略する", () => {
    // Assert
    expect(shortDigest("abc")).toBe("abc");
    expect(shortDigest("0123456789abcdef")).toBe("0123456789ab…");
  });
});
