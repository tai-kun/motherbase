import { test, expect, describe } from "vite-plus/test";

import { appendHistory, sparklinePoints, sparklineAreaPoints } from "../src/_metrics.js";

void describe("スパークライン", () => {
  test("空の履歴では空文字を返す", () => {
    // Assert
    expect(sparklinePoints([])).toBe("");
    expect(sparklineAreaPoints([])).toBe("");
  });

  test("1 サンプルは水平線として描画する", () => {
    // Act
    const points = sparklinePoints([50], 200, 100);

    // Assert
    expect(points).toBe("0,50.0 200,50.0");
  });

  test("複数サンプルを幅いっぱいに配置し、0〜100% にクランプする", () => {
    // Act
    const points = sparklinePoints([0, 50, 100, 150, -10], 100, 52);

    // Assert
    expect(points).toBe("0.0,48.0 25.0,26.0 50.0,4.0 75.0,4.0 100.0,48.0");
  });

  test("塗りつぶしポリゴンはベースラインを含む", () => {
    // Act
    const area = sparklineAreaPoints([0, 100], 100, 50);

    // Assert
    expect(area).toBe("0,50 0.0,46.0 100.0,4.0 100,50");
  });

  test("高さが小さくても破綻しない", () => {
    // Act / Assert
    expect(sparklinePoints([50], 10, 2)).toBe("0,0.0 10,0.0");
  });
});

void describe("appendHistory", () => {
  test("値を追加し、上限件数で古いものを切り捨て、非有限値は 0 にする", () => {
    // Act / Assert
    expect(appendHistory([10, 20], 30, 3)).toEqual([10, 20, 30]);
    expect(appendHistory([10, 20, 30], 40, 3)).toEqual([20, 30, 40]);
    expect(appendHistory([], 10, 0)).toEqual([10]);
    expect(appendHistory([], Number.NaN)).toEqual([0]);
  });
});
