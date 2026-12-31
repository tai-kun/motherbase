import { create } from "@bufbuild/protobuf";
import { SolidUplot } from "@dschz/solid-uplot";
import {
  HostMetricsSchema,
  GetConfigResponseSchema,
  ListWorkloadsResponseSchema,
  GetHostMetricsResponseSchema,
} from "@motherbase/api";
import type { AlignedData } from "uplot";
import { vi, test, expect, describe } from "vite-plus/test";

import { appendHistory, historyChartData } from "../src/_metrics.js";
import { setThemePreference } from "../src/_theme.client.js";
import { CpuHistoryChart } from "../src/components/cpu-history-chart.js";
import { OverviewPage } from "../src/screens/overview-page.js";
import { waitFor } from "./_dom.js";
import { fakeWorkload, createFakeClients } from "./_fake-clients.js";
import { mountWithQueryClient } from "./_query.js";
import { mount } from "./_render.js";

// uPlot は Path2D に座標を追記して ctx.stroke(path) 等へ渡すだけのため、
// happy-dom 未実装の Path2D を no-op メソッドのみのスタブへ差し替える。
class Path2DStub {
  arc(): void {}

  arcTo(): void {}

  bezierCurveTo(): void {}

  closePath(): void {}

  ellipse(): void {}

  lineTo(): void {}

  moveTo(): void {}

  quadraticCurveTo(): void {}

  rect(): void {}
}

vi.stubGlobal("Path2D", Path2DStub);

// happy-dom は getContext("2d") を未実装（null を返す）ため、
// uPlot が呼び出す 2D 描画 API を受けられる最小限のスタブを注入する。

interface TextMetrics2d {
  readonly width: number;
}

interface Gradient2d {
  readonly addColorStop: (offset: number, color: string) => void;
}

interface CanvasTransform2d {
  readonly a: number;
  readonly b: number;
  readonly c: number;
  readonly d: number;
  readonly e: number;
  readonly f: number;
}

function stub2dContext(canvas: HTMLCanvasElement): CanvasRenderingContext2D {
  const stubbedReturns: Record<string, () => TextMetrics2d | Gradient2d | CanvasTransform2d> = {
    measureText: () => ({ width: 10 }),
    getTransform: () => ({
      a: 1,
      b: 0,
      c: 0,
      d: 1,
      e: 0,
      f: 0,
    }),
    createPattern: () => ({ addColorStop: () => {} }),
    createLinearGradient: () => ({ addColorStop: () => {} }),
    createRadialGradient: () => ({ addColorStop: () => {} }),
  };
  const handler: ProxyHandler<HTMLCanvasElement> = {
    get: (_target, property) => {
      if (property === "canvas") {
        return canvas;
      }
      const stubbed = stubbedReturns[String(property)];
      if (stubbed !== undefined) {
        return stubbed();
      }

      return () => undefined;
    },
    set: () => true,
  };

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- CanvasRenderingContext2D の完全実装は不可能なため、uPlot の呼び出し面だけ満たすスタブを割り当てる
  return new Proxy(canvas, handler) as CanvasRenderingContext2D & HTMLCanvasElement;
}

function canvas2dStub(this: HTMLCanvasElement, contextId: string): CanvasRenderingContext2D | null {
  if (contextId === "2d") {
    return stub2dContext(this);
  }

  return null;
}

function unavailable2dStub(_contextId: string): CanvasRenderingContext2D | null {
  return null;
}

function installCanvas2dStub(stub: typeof canvas2dStub): void {
  Object.assign(HTMLCanvasElement.prototype, { getContext: stub });
}

installCanvas2dStub(canvas2dStub);

function metricsResponse(cpuPercent = 42.5) {
  return create(GetHostMetricsResponseSchema, {
    metrics: create(HostMetricsSchema, {
      load1: 0.5,
      load5: 0.4,
      load15: 0.3,
      cpuCount: 8,
      hostname: "node-1",
      cpuPercent,
      collectedAt: "2026-01-02T03:04:05Z",
      diskUsedBytes: 85n,
      uptimeSeconds: 90_061n,
      diskTotalBytes: 100n,
      memoryUsedBytes: 100n,
      memoryTotalBytes: 100n,
    }),
  });
}

function buildCpuHistory(values: readonly number[]): number[] {
  return values.reduce<number[]>((history, value) => appendHistory(history, value), []);
}

void describe("uPlot グラフ", () => {
  test("SolidUplot が _metrics.ts 由来の [x, y] データを実 DOM の canvas に描画する", async () => {
    // Arrange
    const data = historyChartData(buildCpuHistory([12.5, 40, 66, 88]));
    const created: { chart: { readonly data: AlignedData } | null } = { chart: null };

    // Act
    const view = mount(() => (
      <SolidUplot
        data={data}
        width={240}
        height={56}
        scales={{ x: { time: false } }}
        series={[
          {},
          {
            label: "CPU 使用率",
            stroke: "var(--color-chart-line)",
          },
        ]}
        onCreate={(chart: { readonly data: AlignedData }) => {
          created.chart = chart;
        }}
      />
    ));

    // Assert
    await waitFor(() => {
      expect(created.chart).not.toBeNull();
    });
    expect(view.container.querySelector(".solid-uplot canvas")).not.toBeNull();
    expect(created.chart?.data).toEqual([
      [0, 1, 2, 3],
      [12.5, 40, 66, 88],
    ]);
  });

  test("CpuHistoryChart は _metrics.ts の履歴を自作 SVG ではなく uPlot の canvas で描画する", async () => {
    // Arrange
    const cpuHistory = buildCpuHistory([5, 35, 70, 95]);

    // Act
    const view = mount(() => <CpuHistoryChart values={cpuHistory} />);

    // Assert
    await waitFor(() => {
      expect(view.container.querySelector(".solid-uplot canvas")).not.toBeNull();
    });
    expect(view.container.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(
      "CPU 使用率の推移",
    );
    expect(view.container.querySelector("svg polyline")).toBeNull();
  });

  test("Canvas 2D が利用できない環境ではフォールバック表示になる", () => {
    // Arrange
    installCanvas2dStub(unavailable2dStub);
    try {
      // Act
      const view = mount(() => <CpuHistoryChart values={[10, 20, 30]} />);

      // Assert
      expect(view.container.querySelector(".solid-uplot")).toBeNull();
      expect(view.container.querySelector("canvas")).toBeNull();
      expect(view.container.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(
        "CPU 使用率の推移",
      );
      expect(view.container.textContent).toContain(
        "Canvas 2D が利用できないためグラフを表示できません。",
      );
    } finally {
      installCanvas2dStub(canvas2dStub);
    }
  });

  test("OverviewPage の CPU 履歴グラフは _metrics.ts の実データで uPlot 描画される", async () => {
    // Arrange
    const clients = createFakeClients();
    clients.host.getHostMetrics = vi.fn(async () => metricsResponse());
    clients.workloads.listWorkloads = vi.fn(async () =>
      create(ListWorkloadsResponseSchema, { workloads: [fakeWorkload()] }),
    );
    clients.config.getConfig = vi.fn(async () => create(GetConfigResponseSchema, {}));

    // Act
    const view = mountWithQueryClient(() => <OverviewPage clients={clients} />);

    // Assert
    await waitFor(() => {
      expect(view.container.querySelector(".solid-uplot canvas")).not.toBeNull();
    });
    expect(view.container.querySelector("svg polyline")).toBeNull();
    expect(view.container.querySelector("svg polygon")).toBeNull();
    expect(view.container.textContent).toContain("node-1");
  });

  test("CpuHistoryChart はテーマ切替後に CSS 変数色の最新値へ追従する", async () => {
    // Arrange
    let palette = {
      fill: "rgba(17, 34, 51, 0.12)",
      line: "#112233",
    };
    const readValues: { fill: string[]; line: string[] } = {
      fill: [],
      line: [],
    };
    const originalGetComputedStyle = window.getComputedStyle.bind(window);
    const spy = vi.spyOn(window, "getComputedStyle").mockImplementation((element, pseudoElt) => {
      const style = originalGetComputedStyle(element, pseudoElt);
      const originalGetPropertyValue = style.getPropertyValue.bind(style);
      vi.spyOn(style, "getPropertyValue").mockImplementation((name: string): string => {
        if (name === "--color-chart-line") {
          readValues.line.push(palette.line);
          return palette.line;
        }
        if (name === "--color-chart-fill") {
          readValues.fill.push(palette.fill);
          return palette.fill;
        }
        return originalGetPropertyValue(name);
      });
      return style;
    });

    try {
      setThemePreference("light");
      const view = mount(() => <CpuHistoryChart values={buildCpuHistory([10, 40, 80])} />);
      await waitFor(() => {
        expect(view.container.querySelector(".solid-uplot canvas")).not.toBeNull();
      });
      expect(readValues.line).toContain("#112233");
      expect(readValues.fill).toContain("rgba(17, 34, 51, 0.12)");

      // Act: テーマ切替に合わせて CSS 変数の値を差し替える
      palette = {
        fill: "rgba(68, 221, 170, 0.25)",
        line: "#44ddaa",
      };
      setThemePreference("dark");

      // Assert: テーマ変更後に最新の色を再取得している
      await waitFor(() => {
        expect(readValues.line.at(-1)).toBe("#44ddaa");
        expect(readValues.fill.at(-1)).toBe("rgba(68, 221, 170, 0.25)");
      });
    } finally {
      spy.mockRestore();
      setThemePreference("system");
    }
  });
});
