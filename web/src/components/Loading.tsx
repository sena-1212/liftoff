import { Spinner } from '@astryxdesign/core/Spinner';
import { useState } from 'react';
import css from './Loading.module.css';

/** 읽는 동안의 화면. 금방 끝나면 보이지 않게 조금 늦게 나타난다. */
export function Loading() {
  return (
    <main className={css.loading}>
      <Message />
    </main>
  );
}

/** 보던 화면의 본문을 덮는 `Loading`. 메뉴는 그대로 보이고 누를 수 있다. */
export function LoadingOver() {
  const [top] = useState(() => {
    const bottom = document.querySelector('header')?.getBoundingClientRect().bottom ?? 0;
    return Math.max(0, bottom);
  });
  return (
    <div className={`${css.loading} ${css.over}`} style={{ top }}>
      <Message />
    </div>
  );
}

function Message() {
  return (
    <div className={css.message} role="status">
      <Spinner size="md" aria-hidden="true" />
      불러오는 중
    </div>
  );
}
