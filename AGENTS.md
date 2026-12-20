# Rules

## Filenames

- TS/CSS: `kebab-case`
- Internal TS: prefix `_`
- Runtime suffixes: `.client.ts(x)` (browser), `.server.ts(x)` (server), `.node.ts(x)` (Node.js), `.bun.ts(x)` (Bun)

## Comments

No comments by default. Express "what" via naming, small functions, and refactoring—delete step-by-step summaries. Allow only "why", tool directives, or test structure:

1. **External quirks**: Non-obvious behavior from unchangeable libraries/platforms (e.g., `// Delay scroll 100ms for Safari render bug`).
2. **Tool directives**: Suppress linter/formatter/TS warnings/errors; reason recommended (e.g., `// oxlint-disable-next-line no-console`, `// @ts-expect-error Missing lib types`).
3. **Public API**: Doc comments for exported contracts—params, returns, throws (e.g., `/** Get profile by user ID. */`).
4. **Context links**: Issue/RFC links for constraints/rationale not evident in code (e.g., `// Spec constraint: https://example.com/rfc/0012`).
5. **Test structure**: AAA section delimiters (`// Arrange`, `// Act`, `// Assert`).
