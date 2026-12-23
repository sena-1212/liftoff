import { Selector, type SelectorProps } from '@astryxdesign/core/Selector';

/** 목록이 언제나 상자 바로 아래에 상자 너비로 열리는 선택 상자. */
export function Select(props: SelectorProps) {
  return <Selector placement="below" {...props} />;
}
