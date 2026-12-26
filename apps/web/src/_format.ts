const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB"] as const;

function toNumber(value: bigint | number): number {
  return typeof value === "bigint" ? Number(value) : value;
}

/** バイト数を読みやすい単位に整形します。 */
export function formatBytes(value: bigint | number): string {
  const numeric = toNumber(value);
  if (!Number.isFinite(numeric) || numeric <= 0) {
    return "0 B";
  }

  let scaled = numeric;
  let unitIndex = 0;
  while (scaled >= 1024 && unitIndex < BYTE_UNITS.length - 1) {
    scaled /= 1024;
    unitIndex += 1;
  }

  const unit = BYTE_UNITS[unitIndex] ?? "B";
  if (unitIndex === 0) {
    return `${Math.round(scaled)} B`;
  }

  return `${scaled.toFixed(1)} ${unit}`;
}

function clamp(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) {
    return min;
  }

  return Math.min(max, Math.max(min, value));
}

/** 使用率を 0〜100 の範囲に丸めます。 */
export function clampPercent(value: number): number {
  return clamp(value, 0, 100);
}

/** 使用済み・合計から百分率を計算します（0〜100）。 */
export function percentOf(used: bigint | number, total: bigint | number): number {
  const totalNumber = toNumber(total);
  if (!Number.isFinite(totalNumber) || totalNumber <= 0) {
    return 0;
  }

  return clampPercent((toNumber(used) / totalNumber) * 100);
}

/** 百分率を小数第 1 位まで整形します。 */
export function formatPercent(value: number): string {
  return `${clampPercent(value).toFixed(1)}%`;
}

/** ロードアベレージを小数第 2 位まで整形します。 */
export function formatLoad(value: number): string {
  if (!Number.isFinite(value) || value < 0) {
    return "0.00";
  }

  return value.toFixed(2);
}

/** 稼働時間（秒）を日本語の日・時間・分・秒に整形します。 */
export function formatUptime(seconds: bigint | number): string {
  const total = Math.max(0, Math.floor(toNumber(seconds)));
  if (!Number.isFinite(total)) {
    return "0秒";
  }

  const days = Math.floor(total / 86_400);
  const hours = Math.floor((total % 86_400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const parts: string[] = [];
  if (days > 0) {
    parts.push(`${days}日`);
  }
  if (hours > 0 || days > 0) {
    parts.push(`${hours}時間`);
  }
  if (minutes > 0 || hours > 0 || days > 0) {
    parts.push(`${minutes}分`);
  }
  if (parts.length < 2) {
    parts.push(`${secs}秒`);
  }

  return parts.join(" ");
}

function pad2(value: number): string {
  return String(value).padStart(2, "0");
}

/** RFC3339 の時刻文字列をローカル時刻で整形します。 */
export function formatTimestamp(value: string): string {
  const trimmed = value.trim();
  if (trimmed === "") {
    return "—";
  }

  const date = new Date(trimmed);
  if (Number.isNaN(date.getTime())) {
    return trimmed;
  }

  const year = date.getFullYear();
  const month = pad2(date.getMonth() + 1);
  const day = pad2(date.getDate());
  const hours = pad2(date.getHours());
  const minutes = pad2(date.getMinutes());
  const seconds = pad2(date.getSeconds());

  return `${year}/${month}/${day} ${hours}:${minutes}:${seconds}`;
}

/** ダイジェストを短縮表示します。 */
export function shortDigest(digest: string): string {
  const trimmed = digest.trim();
  if (trimmed === "") {
    return "—";
  }
  if (trimmed.length <= 12) {
    return trimmed;
  }

  return `${trimmed.slice(0, 12)}…`;
}
