import { render } from "@solidjs/web";
import { TanStackDevtools } from "@tanstack/solid-devtools";

/** Mount the TanStack Devtools shell in development builds. */
export function mountDevtools(): void {
  if (!import.meta.env.DEV) {
    return;
  }
  const container = document.createElement("div");
  document.body.append(container);
  render(() => <TanStackDevtools />, container);
}
