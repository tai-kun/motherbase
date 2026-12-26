import { sql } from "@codemirror/lang-sql";
import { yaml } from "@codemirror/lang-yaml";
import { Annotation, Compartment, EditorState } from "@codemirror/state";
import {
  EditorView,
  lineNumbers,
  highlightActiveLine,
  highlightActiveLineGutter,
} from "@codemirror/view";
import type { JSX } from "@solidjs/web";
import { minimalSetup } from "codemirror";
import { onSettled, createEffect } from "solid-js";

import { ElementRef } from "../_element-ref.js";

import styles from "./code-editor.module.css";

const externalUpdate = Annotation.define<boolean>();

const editorTheme = EditorView.theme({
  "&": {
    color: "var(--color-text)",
    height: "100%",
    fontSize: "13px",
    backgroundColor: "var(--color-code-bg)",
  },
  ".cm-content": {
    padding: "10px 0",
    caretColor: "var(--color-text)",
    fontFamily: "var(--font-mono)",
  },
  ".cm-gutters": {
    color: "var(--color-text-muted)",
    border: "none",
    backgroundColor: "var(--color-surface-sunken)",
  },
  ".cm-tooltip": {
    color: "var(--color-text)",
    border: "1px solid var(--color-border)",
    backgroundColor: "var(--color-surface-raised)",
  },
  "&.cm-focused": {
    outline: "2px solid var(--color-focus)",
    outlineOffset: "-2px",
  },
  ".cm-activeLine": {
    backgroundColor: "var(--color-accent-soft)",
  },
  ".cm-activeLineGutter": {
    backgroundColor: "var(--color-accent-soft)",
  },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground": {
    backgroundColor: "var(--color-accent-soft)",
  },
});

export interface CodeEditorProps {
  readonly value: string;
  readonly language: "yaml" | "sql";
  readonly ariaLabel: string;
  readonly onChange: (value: string) => void;
  readonly readOnly?: boolean | undefined;
  readonly compact?: boolean | undefined;
}

function readOnlyExtensions(readOnly: boolean) {
  return [EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)];
}

/** 構文ハイライト付きの CodeMirror 6 エディターです。 */
export function CodeEditor(props: CodeEditorProps): JSX.Element {
  const hostRef = new ElementRef<HTMLDivElement>();
  const viewRef = new ElementRef<EditorView>();
  const readOnlyCompartment = new Compartment();

  onSettled(() => {
    const host = hostRef.value;
    if (host === undefined) {
      return;
    }
    const languageExtension = props.language === "yaml" ? yaml() : sql();
    const state = EditorState.create({
      doc: props.value,
      extensions: [
        minimalSetup,
        lineNumbers(),
        highlightActiveLine(),
        highlightActiveLineGutter(),
        languageExtension,
        EditorView.lineWrapping,
        readOnlyCompartment.of(readOnlyExtensions(props.readOnly ?? false)),
        EditorView.contentAttributes.of({
          "aria-label": props.ariaLabel,
          "aria-multiline": "true",
        }),
        EditorView.updateListener.of((update) => {
          if (
            update.docChanged &&
            !update.transactions.some(
              (transaction) => transaction.annotation(externalUpdate) === true,
            )
          ) {
            props.onChange(update.state.doc.toString());
          }
        }),
        editorTheme,
      ],
    });
    viewRef.assign(
      new EditorView({
        state,
        parent: host,
      }),
    );
    return () => {
      viewRef.value?.destroy();
      viewRef.clear();
    };
  });

  createEffect(
    () => props.readOnly ?? false,
    (readOnly) => {
      const view = viewRef.value;
      if (view === undefined) {
        return;
      }
      view.dispatch({
        effects: readOnlyCompartment.reconfigure(readOnlyExtensions(readOnly)),
      });
    },
  );

  createEffect(
    () => props.value,
    (value) => {
      const view = viewRef.value;
      if (view === undefined) {
        return;
      }
      const current = view.state.doc.toString();
      if (current !== value) {
        view.dispatch({
          changes: {
            to: current.length,
            from: 0,
            insert: value,
          },
          annotations: externalUpdate.of(true),
        });
      }
    },
  );

  return (
    <div
      ref={hostRef.assign}
      class={[styles["editor"], props.compact === true ? styles["compact"] : undefined]}
    />
  );
}
