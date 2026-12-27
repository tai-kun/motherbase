import { formatBytes } from "./_format.js";

export const ARTIFACT_MAX_UPLOAD_BYTES = 256 * 1024 * 1024;

const MEDIA_TYPE_PATTERN = /^[a-z0-9][a-z0-9!#$&^_.+-]*\/[a-z0-9][a-z0-9!#$&^_.+-]*$/iu;

export interface ArtifactFileInfo {
  readonly name: string;
  readonly size: number;
  readonly type?: string | undefined;
}

function extensionOf(filename: string): string {
  const dot = filename.lastIndexOf(".");

  return dot < 0 ? "" : filename.slice(dot).toLowerCase();
}

function runtimeFileError(runtime: string, filename: string): string | null {
  switch (runtime.trim().toLowerCase()) {
    case "oci-pod": {
      return "oci-pod ワークロードは成果物アップロードに対応していません。";
    }
    case "wasm":
    case "wasm-isolate": {
      return extensionOf(filename) === ".wasm"
        ? null
        : "Wasm ワークロードには .wasm ファイルを選択してください。";
    }
    case "js-isolate":
    case "js-pod": {
      const extension = extensionOf(filename);

      return extension === ".js" || extension === ".mjs"
        ? null
        : "JavaScript ワークロードには .js または .mjs ファイルを選択してください。";
    }
    default: {
      return null;
    }
  }
}

/** アップロードする成果物ファイルとメディアタイプを検証します。 */
export function validateArtifactUpload(
  file: ArtifactFileInfo,
  mediaType: string,
  runtime: string,
): string | null {
  const filename = file.name.trim();
  if (filename === "") {
    return "アップロードするファイルを選択してください。";
  }
  if (filename === "." || filename === ".." || /[\\/\0]/u.test(filename)) {
    return "ファイル名が不正です。";
  }
  if (file.size <= 0) {
    return "空のファイルはアップロードできません。";
  }
  if (file.size > ARTIFACT_MAX_UPLOAD_BYTES) {
    return `ファイルサイズが上限（${formatBytes(ARTIFACT_MAX_UPLOAD_BYTES)}）を超えています。`;
  }
  const trimmedMediaType = mediaType.trim();
  if (trimmedMediaType !== "" && !MEDIA_TYPE_PATTERN.test(trimmedMediaType)) {
    return "メディアタイプは type/subtype 形式で入力してください。";
  }

  return runtimeFileError(runtime, filename);
}

/** アップロード時のメディアタイプを上書き値・ファイル宣言値・拡張子の順に決定します。 */
export function resolveArtifactMediaType(
  file: ArtifactFileInfo,
  overrideMediaType: string,
): string {
  const override = overrideMediaType.trim();
  if (override !== "") {
    return override;
  }
  const declared = file.type?.trim() ?? "";
  if (declared !== "") {
    return declared;
  }
  switch (extensionOf(file.name)) {
    case ".js":
    case ".mjs": {
      return "text/javascript";
    }
    case ".wasm": {
      return "application/wasm";
    }
    default: {
      return "application/octet-stream";
    }
  }
}
