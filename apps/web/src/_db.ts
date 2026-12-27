import type { Collection } from "@tanstack/solid-db";

// @tanstack/solid-db 1.0.0-rc.1.10 pulls @solid-primitives/trigger through @solid-primitives/map, which imports solid-js/web.
export { createCollection, localStorageCollectionOptions } from "@tanstack/db";

export type { Collection };
