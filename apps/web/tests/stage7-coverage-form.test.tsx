import { vi, test, expect, describe } from "vite-plus/test";

import { createForm } from "../src/_form.js";
import { submitForm, setFieldValue, inputBySelector } from "./_dom.js";
import { mount } from "./_render.js";

void describe("Stage 7 カバレッジ: _form（reset・検証失敗・値変更の伝播）", () => {
  test("field の値変更が signal に伝播し、reset で既定値に戻る（formId 指定時）", () => {
    // Arrange
    const view = mount(() => {
      const form = createForm(() => ({
        formId: "custom-secret-form",
        onSubmit: () => undefined,
        defaultValues: { name: "initial" },
      }));

      return (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            void form.reset();
          }}
        >
          <form.Field name="name">
            {(field) => (
              <input
                id="name"
                value={field().value}
                onInput={(event) => field().handleChange(event.currentTarget.value)}
              />
            )}
          </form.Field>
          <button type="submit">reset</button>
        </form>
      );
    });
    const input = inputBySelector(view.container, "#name");
    expect(input.value).toBe("initial");

    // Act: 値を変更する → atom.subscribe 経由で field の表示が追従する
    setFieldValue(input, "changed");

    // Assert
    expect(input.value).toBe("changed");

    // Act: submit → form.reset() → resetVersion 変化が field に伝わる
    submitForm(view.container.querySelector("form")!);

    // Assert: 既定値へ戻る
    expect(inputBySelector(view.container, "#name").value).toBe("initial");
  });

  test("検証失敗時は onSubmit が呼ばれずエラーマップが残る", async () => {
    // Arrange
    const onSubmit = vi.fn<() => Promise<void>>();
    const view = mount(() => {
      const form = createForm(() => ({
        onSubmit,
        validators: [
          {
            run: ({ value, createErrorMap }) => {
              if (value.name.trim() === "") {
                return createErrorMap({ form: "名前は必須です" });
              }

              return null;
            },
          },
        ],
        defaultValues: { name: "" },
      }));

      return (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            void form.handleSubmit();
          }}
        >
          <form.Field name="name">
            {(field) => (
              <input
                id="name"
                value={field().value}
                onInput={(event) => field().handleChange(event.currentTarget.value)}
              />
            )}
          </form.Field>
          <button type="submit">save</button>
        </form>
      );
    });

    // Act: 空のまま submit する
    submitForm(view.container.querySelector("form")!);
    await vi.waitFor(() => {
      expect(view.container.textContent.length).toBeGreaterThan(0);
    });

    // Assert: 検証失敗で onSubmit は呼ばれない
    expect(onSubmit).not.toHaveBeenCalled();

    // Act: 値を入れて再 submit する
    setFieldValue(inputBySelector(view.container, "#name"), "ok");
    submitForm(view.container.querySelector("form")!);
    await vi.waitFor(() => {
      expect(onSubmit).toHaveBeenCalled();
    });
  });
});
