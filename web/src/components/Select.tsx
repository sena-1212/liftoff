import { Selector, type SelectorProps } from '@astryxdesign/core/Selector';

/**
 * 화면들이 함께 쓰는 선택 상자. 목록은 언제나 상자 바로 아래에 상자 너비로 열린다.
 * 고른 항목을 상자 위에 겹쳐 여는 기본 동작은 화면마다 열리는 자리가 달라 보여 쓰지 않는다.
 */
export function Select(props: SelectorProps) {
  return <Selector placement="below" {...props} />;
}
