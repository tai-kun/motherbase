import { create } from "@bufbuild/protobuf";
import { ArtifactSchema, WorkloadStatusSchema } from "@motherbase/api";
import { test, expect, describe } from "vite-plus/test";

import {
  formatReplicas,
  summarizeWorkloads,
  rollbackGenerationOptions,
} from "../src/_workloads.js";

void describe("summarizeWorkloads", () => {
  test("状態別に件数を集計し、未知の状態はその他にまとめる", () => {
    // Arrange
    const workloads = [
      create(WorkloadStatusSchema, { status: "deployed" }),
      create(WorkloadStatusSchema, { status: "DEPLOYED " }),
      create(WorkloadStatusSchema, { status: "pending" }),
      create(WorkloadStatusSchema, { status: "error" }),
      create(WorkloadStatusSchema, { status: "missing_artifact" }),
      create(WorkloadStatusSchema, { status: "unsupported" }),
      create(WorkloadStatusSchema, { status: "unknown" }),
      create(WorkloadStatusSchema, { status: "" }),
    ];

    // Act
    const summary = summarizeWorkloads(workloads);

    // Assert
    expect(summary.find((card) => card.key === "deployed")?.count).toBe(2);
    expect(summary.find((card) => card.key === "pending")?.count).toBe(1);
    expect(summary.find((card) => card.key === "error")?.count).toBe(1);
    expect(summary.find((card) => card.key === "missing_artifact")?.count).toBe(1);
    expect(summary.find((card) => card.key === "unsupported")?.count).toBe(1);
    expect(summary.find((card) => card.key === "other")?.count).toBe(2);
  });

  test("空の一覧でも 5 つのカードを返す", () => {
    // Act
    const summary = summarizeWorkloads([]);

    // Assert
    expect(summary).toHaveLength(5);
    expect(summary.every((card) => card.count === 0)).toBe(true);
  });
});

void describe("rollbackGenerationOptions", () => {
  test("直前の世代と古い成果物の世代を重複なく並べる", () => {
    // Arrange
    const workload = create(WorkloadStatusSchema, { activeGeneration: 4n });
    const artifacts = [
      create(ArtifactSchema, {
        digest: "abcdef0123456789",
        filename: "app-v3.wasm",
        generation: 3n,
      }),
      create(ArtifactSchema, {
        digest: "dup",
        filename: "duplicate.wasm",
        generation: 3n,
      }),
      create(ArtifactSchema, {
        digest: "",
        filename: "",
        generation: 2n,
      }),
      create(ArtifactSchema, {
        active: true,
        filename: "active.wasm",
        generation: 4n,
      }),
      create(ArtifactSchema, {
        filename: "zero.wasm",
        generation: 0n,
      }),
      create(ArtifactSchema, {
        filename: "future.wasm",
        generation: 5n,
      }),
    ];

    // Act
    const options = rollbackGenerationOptions(workload, artifacts);

    // Assert
    expect(options).toHaveLength(3);
    expect(options[0]).toEqual({
      label: "直前の世代（自動選択）",
      value: 0n,
    });
    expect(options[1]).toEqual({
      label: "世代 3（app-v3.wasm・abcdef012345…）",
      value: 3n,
    });
    expect(options[2]).toEqual({
      label: "世代 2（成果物・—）",
      value: 2n,
    });
  });

  test("古い成果物がなければ直前の世代だけを返す", () => {
    // Arrange
    const workload = create(WorkloadStatusSchema, { activeGeneration: 1n });

    // Act / Assert
    expect(rollbackGenerationOptions(workload, [])).toEqual([
      {
        label: "直前の世代（自動選択）",
        value: 0n,
      },
    ]);
  });
});

void describe("表示ヘルパー", () => {
  test("formatReplicas は 0 のときダッシュを返す", () => {
    // Arrange
    const zero = create(WorkloadStatusSchema, {
      readyReplicas: 0,
      desiredReplicas: 0,
    });
    const active = create(WorkloadStatusSchema, {
      readyReplicas: 2,
      desiredReplicas: 3,
    });

    // Assert
    expect(formatReplicas(zero)).toBe("—");
    expect(formatReplicas(active)).toBe("2 / 3");
  });
});
