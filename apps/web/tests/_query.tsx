import type { JSX } from "@solidjs/web";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";

import { mount } from "./_render.js";
import type { MountedView } from "./_render.js";

function createPageQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        refetchOnWindowFocus: false,
      },
    },
  });
}

/** ページ単体テスト用に、本番の Shell と同一設定の QueryClientProvider でラップしてマウントします。 */
export function mountWithQueryClient(ui: () => JSX.Element): MountedView {
  const queryClient = createPageQueryClient();

  return mount(() => <QueryClientProvider client={queryClient}>{ui()}</QueryClientProvider>);
}
