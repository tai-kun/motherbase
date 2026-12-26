/** JSX の ref コールバックで要素参照を受け渡すための小さなホルダーです。 */
export class ElementRef<T> {
  value: T | undefined;

  readonly assign = (next: T): void => {
    this.value = next;
  };

  clear(): void {
    this.value = undefined;
  }
}
