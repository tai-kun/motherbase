import { EditorView } from "@codemirror/view";
import { createSignal } from "solid-js";
import { vi, test, expect, describe } from "vite-plus/test";

import { CodeEditor } from "../src/components/code-editor.js";
import { mount } from "./_render.js";

void describe("CodeEditor", () => {
  test("CodeMirror をマウントし、YAML の変更を通知する", async () => {
    // Arrange
    const onChange = vi.fn();
    const view = mount(() => (
      <CodeEditor
        value={"workloads: {}\n"}
        language="yaml"
        readOnly={false}
        ariaLabel="YAML エディター"
        onChange={onChange}
      />
    ));

    // Act
    const editorElement = view.container.querySelector<HTMLElement>(".cm-editor");
    const content = view.container.querySelector<HTMLElement>(".cm-content");
    expect(editorElement).not.toBeNull();
    expect(content?.getAttribute("aria-label")).toBe("YAML エディター");
    const editor = editorElement === null ? null : EditorView.findFromDOM(editorElement);
    editor?.dispatch({
      changes: {
        to: 0,
        from: 0,
        insert: "# comment\n",
      },
    });

    // Assert
    await vi.waitFor(() => {
      expect(onChange).toHaveBeenCalledWith("# comment\nworkloads: {}\n");
    });
  });

  test("SQL 言語・compact・readOnly と外部 value 更新を反映する", async () => {
    // Arrange
    const [value, setValue] = createSignal("SELECT 1;");
    const onChange = vi.fn();
    const view = mount(() => (
      <CodeEditor
        value={value()}
        compact
        language="sql"
        readOnly
        ariaLabel="SQL エディター"
        onChange={onChange}
      />
    ));
    const editorElement = view.container.querySelector<HTMLElement>(".cm-editor");

    // Act
    setValue("SELECT 2;");
    const editor = editorElement === null ? null : EditorView.findFromDOM(editorElement);
    await vi.waitFor(() => {
      expect(editor?.state.doc.toString()).toBe("SELECT 2;");
    });
    const contentEditable = view.container
      .querySelector(".cm-content")
      ?.getAttribute("contenteditable");

    // Assert
    expect(view.container.firstElementChild?.className).toContain("compact");
    expect(editor?.state.readOnly).toBe(true);
    expect(contentEditable).toBe("false");
    expect(onChange).not.toHaveBeenCalled();
  });

  test("同じ値の再設定ではドキュメントを書き換えない", async () => {
    // Arrange
    const [value, setValue] = createSignal("SELECT 1;", { equals: false });
    const onChange = vi.fn();
    const view = mount(() => (
      <CodeEditor value={value()} language="sql" ariaLabel="SQL エディター" onChange={onChange} />
    ));
    const editorElement = view.container.querySelector<HTMLElement>(".cm-editor");
    const editor = editorElement === null ? null : EditorView.findFromDOM(editorElement);
    editor?.dispatch({ selection: { anchor: 3 } });
    expect(editor?.state.selection.main.head).toBe(3);

    // Act
    setValue("SELECT 1;");
    await Promise.resolve();

    // Assert
    expect(editor?.state.doc.toString()).toBe("SELECT 1;");
    expect(editor?.state.selection.main.head).toBe(3);
    expect(onChange).not.toHaveBeenCalled();
  });
});
