import type { Page } from "playwright/test";

export type DiagnosticKind = "console" | "http5xx" | "pageerror" | "requestfailed";

export interface DiagnosticIssue {
  readonly kind: DiagnosticKind;
  readonly text: string;
}

export interface Diagnostics {
  allow(pattern: RegExp): void;
  assertClean(allow?: readonly RegExp[]): void;
  attachPage(page: Page, label?: string): void;
  issues(): readonly DiagnosticIssue[];
}

export function formatDiagnostics(issues: readonly DiagnosticIssue[]): string {
  return issues.map((issue) => `- [${issue.kind}] ${issue.text}`).join("\n");
}

export function assertDiagnosticsClean(
  issues: readonly DiagnosticIssue[],
  allow: readonly RegExp[] = [],
): void {
  const unexpected = issues.filter((issue) => {
    const rendered = `[${issue.kind}] ${issue.text}`;

    return !allow.some((pattern) => pattern.test(rendered) || pattern.test(issue.text));
  });
  if (unexpected.length === 0) {
    return;
  }
  throw new Error(
    `browser diagnostics reported ${unexpected.length} unexpected issue(s):\n${formatDiagnostics(unexpected)}`,
  );
}

export function createDiagnostics(): Diagnostics {
  const issues: DiagnosticIssue[] = [];
  const allowPatterns: RegExp[] = [];
  const seen = new Set<string>();
  let pageIndex = 0;

  const record = (kind: DiagnosticKind, text: string): void => {
    const key = `${kind}:${text}`;
    if (seen.has(key)) {
      return;
    }
    seen.add(key);
    issues.push({
      kind,
      text,
    });
  };

  const attachPage = (page: Page, label?: string): void => {
    pageIndex += 1;
    const pageLabel = label ?? `page-${pageIndex}`;
    page.on("console", (message) => {
      const type = message.type();
      if (type === "error" || type === "warning") {
        record("console", `[${pageLabel}] ${type}: ${message.text()}`);
      }
    });
    page.on("pageerror", (error) => {
      const stack = (error.stack ?? "").split("\n").slice(0, 6).join("\n");
      record("pageerror", `[${pageLabel}] ${error.message}${stack === "" ? "" : `\n${stack}`}`);
    });
    page.on("requestfailed", (request) => {
      const url = request.url();
      if (!/^https?:/u.test(url)) {
        return;
      }
      const failure = request.failure()?.errorText ?? "unknown failure";
      record("requestfailed", `[${pageLabel}] ${request.method()} ${url}: ${failure}`);
    });
    page.on("response", (response) => {
      if (response.status() >= 500) {
        record(
          "http5xx",
          `[${pageLabel}] ${response.status()} ${response.request().method()} ${response.url()}`,
        );
      }
    });
  };

  return {
    allow(pattern) {
      allowPatterns.push(pattern);
    },
    issues: () => issues,
    attachPage,
    assertClean(allow = []) {
      assertDiagnosticsClean(issues, [...allowPatterns, ...allow]);
    },
  };
}
