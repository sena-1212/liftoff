import { useLayoutEffect, useRef } from 'react';
import { useLocation } from 'react-router';

/** 지금과, 화면이 바뀔 때마다 부른다. 그만두게 하는 함수를 돌려준다. */
function watchScreen(look: () => void): () => void {
  const observer = new MutationObserver(look);
  observer.observe(document.body, { childList: true, subtree: true });
  look();
  return () => observer.disconnect();
}

/**
 * 갈 곳을 잃은 초점을 화면 제목으로 옮긴다. 제목이 늦게 나오거나 내용을 읽은 뒤 다시 그려져도 따라가고,
 * 사용자가 누르거나 키를 치면 그만둔다. 그만두게 하는 함수를 돌려준다.
 */
export function focusTitle(): () => void {
  const unwatch = watchScreen(() => {
    if (document.activeElement !== document.body) return;
    document.querySelector('h1')?.focus({ preventScroll: true });
  });
  const stop = () => {
    unwatch();
    document.removeEventListener('pointerdown', stop, true);
    document.removeEventListener('keydown', stop, true);
  };
  document.addEventListener('pointerdown', stop, true);
  document.addEventListener('keydown', stop, true);
  return stop;
}

/** 경로가 바뀌면 새 제목으로 초점을 옮긴다. 처음 연 화면과, 제목을 보이기 전에 보내진 화면은 그대로 둔다. */
export function useTitleFocus(): void {
  const { pathname } = useLocation();
  const hasOpened = useRef(false);
  // 바뀐 화면을 앞 화면의 것으로 보지 않게, 감시가 불리기 전에 바꾼다.
  // biome-ignore lint/correctness/useExhaustiveDependencies: 경로가 바뀔 때만 옮긴다.
  useLayoutEffect(() => {
    if (hasOpened.current) return focusTitle();
    return watchScreen(() => {
      hasOpened.current ||= document.querySelector('h1') !== null;
    });
  }, [pathname]);
}
