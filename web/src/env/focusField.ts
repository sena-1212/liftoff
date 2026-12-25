/** 칸으로 초점을 옮기고 이유까지 보이게 스크롤한다. `focus()`는 칸이 배포 버튼 뒤에 있어도 보이는 것으로 여긴다. */
export function focusField(field: HTMLElement | null | undefined) {
  field?.focus({ preventScroll: true });
  field?.scrollIntoView({ block: 'nearest' });
}
