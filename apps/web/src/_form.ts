// oxlint-disable quality/no-chained-type-assertions, typescript/no-unsafe-type-assertion -- Thin compatibility adapter around @tanstack/form-core while @tanstack/solid-form 2.0-alpha resolves incompatible Solid 1 helpers
import type { JSX } from "@solidjs/web";
import type {
  FormApi,
  FormOptions,
  TanStackFormApi,
  GetFormErrorTypes,
  DefaultSolidFormComponentMap,
} from "@tanstack/solid-form";
import { shallow } from "@tanstack/solid-store";
import type { Accessor, Component } from "solid-js";
import {
  untrack,
  onCleanup,
  createMemo,
  createSignal,
  createUniqueId,
  createRenderEffect,
} from "solid-js";

// @tanstack/solid-form 2.0.0-alpha.4 resolves solid-store 0.11.x, which imports the removed solid-js/web subpath on Solid 2.
import { InternalFormApi } from "../../../node_modules/.pnpm/node_modules/@tanstack/form-core/dist/internals.js";

type CreateFormHook = <
  TFormData,
  const TValidatorConfig extends unknown[],
  TValidators,
  TSubmitReturn,
  TSubmitMeta = undefined,
>(
  options: Accessor<
    FormOptions<TFormData, TValidatorConfig, TValidators, TSubmitReturn, unknown, TSubmitMeta>
  >,
) => TanStackFormApi<
  FormApi<TFormData, GetFormErrorTypes<TValidators, TSubmitReturn>, TSubmitMeta>,
  DefaultSolidFormComponentMap
>;

interface Subscription {
  unsubscribe: () => void;
}

interface FieldRuntime<TValue = unknown> {
  readonly value: TValue;
  readonly meta: unknown;
  readonly atom: {
    subscribe: (listener: () => void) => Subscription;
  };
  _update: (options: unknown, scope: "field") => void;
  _register: () => () => void;
}

interface FormRuntime {
  readonly _atoms: {
    readonly resetVersion: {
      get: () => number;
      subscribe: (listener: (version: number) => void) => Subscription;
    };
  };
  _getOrCreateFieldApi: (options: { readonly name: string }, scope: "field") => FieldRuntime;
  _update: (options: unknown) => void;
  mount: () => () => void;
}

interface FieldProps {
  readonly name: string;
  readonly children: (field: Accessor<FieldRuntime>) => JSX.Element;
}

function createInternalField(
  options: () => FieldProps & { readonly form: FormRuntime },
): Accessor<FieldRuntime> {
  const initialForm = untrack(options).form;
  const [resetVersion, setResetVersion] = createSignal(initialForm._atoms.resetVersion.get());
  const resetSubscription = initialForm._atoms.resetVersion.subscribe((version) => {
    setResetVersion(version);
  });
  onCleanup(() => resetSubscription.unsubscribe());
  const fieldApi = createMemo(() => {
    const currentOptions = options();
    resetVersion();

    return currentOptions.form._getOrCreateFieldApi({ name: currentOptions.name }, "field");
  });
  createRenderEffect(
    () => ({
      field: fieldApi(),
      options: options(),
    }),
    ({ field, options: nextOptions }) => {
      field._update(nextOptions, "field");
    },
  );
  createRenderEffect(
    () => fieldApi(),
    (field) => field._register(),
  );

  return fieldApi;
}

function createField(
  options: () => FieldProps & { readonly form: FormRuntime },
): Accessor<FieldRuntime> {
  const fieldApi = createInternalField(options);
  const initial = fieldApi();
  const [selected, setSelected] = createSignal(
    {
      meta: initial.meta,
      value: initial.value,
    },
    {
      equals: shallow,
      ownedWrite: true,
    },
  );
  createRenderEffect(
    () => fieldApi(),
    (field) => {
      setSelected(() => ({
        meta: field.meta,
        value: field.value,
      }));
      const subscription = field.atom.subscribe(() => {
        setSelected(() => ({
          meta: field.meta,
          value: field.value,
        }));
      });

      return () => subscription.unsubscribe();
    },
  );

  return createMemo(
    () => {
      selected();

      return fieldApi();
    },
    { equals: false },
  );
}

const createFormImpl: CreateFormHook = (options) => {
  const solidFormId = createUniqueId();
  const resolveOptions = () => {
    const current = options();

    return current.formId === undefined
      ? {
          ...current,
          formId: solidFormId,
        }
      : current;
  };
  const form = untrack(() => new InternalFormApi(resolveOptions() as never));
  const runtime = form as unknown as FormRuntime;
  createRenderEffect(
    () => resolveOptions(),
    (next) => {
      runtime._update(next);
    },
  );
  const unmount = runtime.mount();
  onCleanup(unmount);

  const solidFormApi = form as unknown as {
    Field?: Component<FieldProps>;
  };
  solidFormApi.Field = function TanStackFormField(props: FieldProps): JSX.Element {
    const field = createField(() => ({
      ...props,
      form: runtime,
    }));

    return props.children(field);
  };

  return form as never;
};

/** Create a Solid-reactive TanStack Form instance with TanStack Form validators and submission support. */
export function createForm<
  TFormData,
  const TValidatorConfig extends unknown[],
  TValidators,
  TSubmitReturn,
  TSubmitMeta = undefined,
>(
  options: Accessor<
    FormOptions<TFormData, TValidatorConfig, TValidators, TSubmitReturn, unknown, TSubmitMeta>
  >,
): TanStackFormApi<
  FormApi<TFormData, GetFormErrorTypes<TValidators, TSubmitReturn>, TSubmitMeta>,
  DefaultSolidFormComponentMap
> {
  return createFormImpl(options);
}
