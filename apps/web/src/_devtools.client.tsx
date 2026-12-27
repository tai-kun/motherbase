import { render } from "@solidjs/web";
import type { Component } from "solid-js";
import { createComponent } from "solid-js";

export interface DevtoolsModule {
  readonly TanStackDevtools: Component<Record<string, never>>;
}

/** Mount the TanStack Devtools shell in development builds. */
export function mountDevtools(module: DevtoolsModule): void {
  if (!import.meta.env.DEV) {
    return;
  }
  const container = document.createElement("div");
  document.body.append(container);
  render(() => createComponent(module.TanStackDevtools, {}), container);
}
