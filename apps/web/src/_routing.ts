export const ROUTES = [
  "overview",
  "config",
  "workloads",
  "sqlite",
  "secrets",
  "logs",
  "kv",
  "s3",
  "tokens",
  "passkeys",
] as const;

export type RouteId = (typeof ROUTES)[number];

export const DEFAULT_ROUTE: RouteId = "overview";

export interface RouteMeta {
  readonly id: RouteId;
  readonly label: string;
  readonly description: string;
  readonly icon: string;
}

const OVERVIEW_META: RouteMeta = {
  id: "overview",
  icon: "◉",
  label: "概要",
  description: "ホストの状態とワークロードの要約",
};

export const ROUTE_META: readonly RouteMeta[] = [
  OVERVIEW_META,
  {
    id: "config",
    icon: "≡",
    label: "設定",
    description: "YAML 設定の編集・検証・反映",
  },
  {
    id: "workloads",
    icon: "▣",
    label: "ワークロード",
    description: "配備状況と成果物の管理",
  },
  {
    id: "sqlite",
    icon: "▤",
    label: "SQLite",
    description: "データベースの参照とクエリ",
  },
  {
    id: "secrets",
    icon: "✦",
    label: "シークレット",
    description: "暗号化シークレットの世代管理",
  },
  {
    id: "logs",
    icon: "≋",
    label: "ログ",
    description: "構造化ログの検索とライブ追尾",
  },
  {
    id: "kv",
    icon: "◈",
    label: "KV",
    description: "キーバリューとリースの管理",
  },
  {
    id: "s3",
    icon: "▭",
    label: "S3",
    description: "オブジェクトストレージの管理",
  },
  {
    id: "tokens",
    icon: "⚿",
    label: "API トークン",
    description: "API トークンの発行と失効",
  },
  {
    id: "passkeys",
    icon: "◎",
    label: "パスキー",
    description: "パスキーの登録",
  },
];

/** ルート ID が定義済みか判定します。 */
export function isRouteId(value: string): value is RouteId {
  return (ROUTES as readonly string[]).includes(value);
}

/** ハッシュ文字列からルート ID を取得します。未定義の場合は概要へフォールバックします。 */
export function parseHash(hash: string): RouteId {
  const cleaned = hash.replace(/^#\/?/u, "");
  const segment = cleaned.split(/[/?#]/u, 1)[0]?.trim() ?? "";

  return isRouteId(segment) ? segment : DEFAULT_ROUTE;
}

/** ハッシュ文字列が定義済みルートを指すか判定します。 */
export function isRouteHash(hash: string): boolean {
  if (!hash.startsWith("#/")) {
    return false;
  }
  const segment = hash.slice(2).split(/[/?#]/u, 1)[0]?.trim() ?? "";

  return isRouteId(segment);
}

export interface RelativeLocation {
  readonly pathname: string;
  readonly search: string;
  readonly hash: string;
}

/** 現在のロケーションからサーバーへ渡す相対リダイレクト先を組み立てます。 */
export function relativeRedirectTarget(location: RelativeLocation): string {
  const pathname = location.pathname.startsWith("/") ? location.pathname : `/${location.pathname}`;
  const safePathname = pathname.startsWith("//") || pathname.startsWith("/\\") ? "/" : pathname;

  return `${safePathname}${location.search}${location.hash}`;
}

/** ルート ID をハッシュ文字列に変換します。 */
export function routeToHash(route: RouteId): string {
  return `#/${route}`;
}

/** ルート ID に対応する表示情報を返します。 */
export function routeMeta(route: RouteId): RouteMeta {
  const found = ROUTE_META.find((item) => item.id === route);

  return found ?? OVERVIEW_META;
}
