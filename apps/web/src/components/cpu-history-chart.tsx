import { SolidUplot } from "@dschz/solid-uplot";
import type { JSX } from "@solidjs/web";
import { createMemo } from "solid-js";

import { historyChartData } from "../_metrics.js";
import { useThemePreference } from "../_theme.client.js";
import { safeSyncRectPlugin } from "./_uplot-safe-sync-rect.js";

import styles from "./cpu-history-chart.module.css";

export interface CpuHistoryChartProps {
  readonly values: readonly number[];
}

const CHART_WIDTH = 240;
const CHART_HEIGHT = 56;
const FALLBACK_LINE_COLOR = "#3b63fb";
const FALLBACK_FILL_COLOR = "rgba(59, 99, 251, 0.14)";

function cssColor(variable: string, fallback: string): string {
  if (typeof window === "undefined") {
    return fallback;
  }
  const value = window.getComputedStyle(document.documentElement).getPropertyValue(variable).trim();

  return value === "" ? fallback : value;
}

function supportsCanvas2D(): boolean {
  if (typeof document === "undefined") {
    return false;
  }
  const canvas = document.createElement("canvas");

  return canvas.getContext("2d") !== null;
}

/** CPU 使用率の履歴を uPlot で描画します。 */
export function CpuHistoryChart(props: CpuHistoryChartProps): JSX.Element {
  const themePreference = useThemePreference();
  const colors = createMemo(() => {
    void themePreference();

    return {
      fill: cssColor("--color-chart-fill", FALLBACK_FILL_COLOR),
      line: cssColor("--color-chart-line", FALLBACK_LINE_COLOR),
    };
  });

  if (!supportsCanvas2D()) {
    return (
      <div role="img" class={styles["chart"]} aria-label="CPU 使用率の推移">
        <p class={styles["fallback"]}>Canvas 2D が利用できないためグラフを表示できません。</p>
      </div>
    );
  }

  return (
    <div role="img" class={styles["chart"]} aria-label="CPU 使用率の推移">
      <SolidUplot
        axes={[]}
        data={historyChartData(props.values)}
        class={styles["plot"] ?? ""}
        width={CHART_WIDTH}
        cursor={{ show: false }}
        height={CHART_HEIGHT}
        legend={{ show: false }}
        scales={{
          x: { time: false },
          y: { range: () => [0, 100] },
        }}
        series={[
          {},
          {
            get fill() {
              return colors().fill;
            },
            label: "CPU 使用率",
            width: 2,
            points: { show: false },
            get stroke() {
              return colors().line;
            },
          },
        ]}
        plugins={[safeSyncRectPlugin]}
        autoResize
      />
    </div>
  );
}
