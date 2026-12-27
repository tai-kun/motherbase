import { clampPercent } from "./_format.js";

const SPARKLINE_WIDTH = 240;
const SPARKLINE_HEIGHT = 56;
const VERTICAL_PADDING = 4;

/** CPU 使用率の履歴から SVG の polyline points を生成します。 */
export function sparklinePoints(
  values: readonly number[],
  width = SPARKLINE_WIDTH,
  height = SPARKLINE_HEIGHT,
): string {
  if (values.length === 0) {
    return "";
  }
  const usableHeight = Math.max(1, height - VERTICAL_PADDING * 2);
  const toY = (value: number): number => {
    const raw = height - VERTICAL_PADDING - (clampPercent(value) / 100) * usableHeight;

    return Math.min(height, Math.max(0, raw));
  };
  if (values.length === 1) {
    const y = toY(values[0] ?? 0).toFixed(1);

    return `0,${y} ${width.toString()},${y}`;
  }
  const step = width / (values.length - 1);

  return values
    .map((value, index) => `${(index * step).toFixed(1)},${toY(value).toFixed(1)}`)
    .join(" ");
}

/** スパークラインの塗りつぶし用ポリゴン points を生成します。 */
export function sparklineAreaPoints(
  values: readonly number[],
  width = SPARKLINE_WIDTH,
  height = SPARKLINE_HEIGHT,
): string {
  const line = sparklinePoints(values, width, height);
  if (line === "") {
    return "";
  }

  return `0,${height.toString()} ${line} ${width.toString()},${height.toString()}`;
}

/** 最新の CPU 値を履歴配列に追加し、上限件数で切り詰めます。 */
export function appendHistory(history: readonly number[], value: number, maxPoints = 60): number[] {
  const safeMax = Math.max(1, Math.floor(maxPoints));

  return [...history, Number.isFinite(value) ? value : 0].slice(-safeMax);
}

/** CPU 履歴を uPlot が扱う [x, y] の整列データへ変換します。 */
export function historyChartData(values: readonly number[]): [number[], number[]] {
  const xValues = values.map((_, index) => index);

  return [xValues, [...values]];
}
