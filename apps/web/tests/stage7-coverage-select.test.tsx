import { vi, test, expect, describe } from "vite-plus/test";

import { Select } from "../src/components/select.js";
import type { SelectOption } from "../src/components/select.js";
import { setFieldValue, selectBySelector } from "./_dom.js";
import { mount } from "./_render.js";

const ROLES: readonly SelectOption[] = [
  {
    label: "閲覧者",
    value: "viewer",
  },
  {
    label: "操作者",
    value: "operator",
  },
  {
    label: "管理者",
    value: "admin",
    disabled: true,
  },
];

void describe("Stage 7 カバレッジ: Select", () => {
  test("ラベル・選択変更・class 結合を描画し、変更で onValueChange が呼ばれる", () => {
    // Arrange
    const onValueChange = vi.fn<(value: string) => void>();
    const view = mount(() => (
      <Select
        id="role-select"
        name="role"
        class="extra-select"
        label="ロール"
        value="viewer"
        options={ROLES}
        fieldClass="extra-field"
        onValueChange={onValueChange}
        aria-label="ロール選択"
      />
    ));

    // Assert: label の for と select の id が対応し、class が結合される
    const select = selectBySelector(view.container, "select#role-select");
    expect(select.name).toBe("role");
    const label = view.container.querySelector('label[for="role-select"]');
    expect(label?.textContent).toContain("ロール");
    expect(view.container.querySelector("div.extra-field")).not.toBeNull();
    expect(select.className).toContain("extra-select");
    expect(select.getAttribute("aria-label")).toBe("ロール選択");

    // Act: 選択を変更する
    setFieldValue(select, "operator");

    // Assert
    expect(onValueChange).toHaveBeenCalledWith("operator");
  });

  test("label 省略・aria-labelledby・disabled option・required・defaultValue を描画する", () => {
    // Arrange / Act
    const view = mount(() => (
      <Select options={ROLES} required defaultValue="operator" aria-labelledby="external-label" />
    ));
    const select = selectBySelector(view.container, "select");

    // Assert: ラベル省略時は label 要素が出ない
    expect(view.container.querySelector("label")).toBeNull();
    expect(select.required).toBe(true);
    expect(select.getAttribute("aria-labelledby")).toBe("external-label");
    // value 未指定なので defaultValue が使われる
    expect(select.value).toBe("operator");
    // disabled option は disabled 属性を持つ
    const adminOption = [...select.options].find((option) => option.value === "admin");
    expect(adminOption?.disabled).toBe(true);
  });

  test("options が空でも壊れず、value が null なら空文字にフォールバックする", () => {
    // Arrange / Act
    const view = mount(() => <Select value={null} options={[]} />);
    const select = selectBySelector(view.container, "select");

    // Assert
    expect(select.options).toHaveLength(0);
    expect(select.value).toBe("");
  });

  test("disabled の select も値変更を onValueChange に委譲する", () => {
    // Arrange
    const onValueChange = vi.fn<(value: string) => void>();
    const view = mount(() => (
      <Select value="viewer" options={ROLES} disabled onValueChange={onValueChange} />
    ));
    const select = selectBySelector(view.container, "select");

    // Assert
    expect(select.disabled).toBe(true);

    // Act
    setFieldValue(select, "operator");

    // Assert: onChange は onValueChange に委譲される（disabled 属性はネイティブ制約）
    expect(onValueChange).toHaveBeenCalledWith("operator");
  });

  test("class に空文字を渡しても余計な空白が入らない", () => {
    // Arrange / Act
    const view = mount(() => <Select class="" options={ROLES} fieldClass="" />);

    // Assert
    const select = selectBySelector(view.container, "select");
    expect(select.className.trim()).not.toMatch(/\s{2,}/u);
  });
});
