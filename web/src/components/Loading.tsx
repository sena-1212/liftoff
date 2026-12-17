import { Spinner } from '@astryxdesign/core/Spinner';
import css from './Loading.module.css';

/** 내 정보나 화면의 파일을 읽는 동안의 화면. 금방 끝나면 보이지 않게, 조금 늦게 나타난다. */
export function Loading() {
  return (
    <main className={css.loading}>
      <Message />
    </main>
  );
}

/** 보던 화면 위를 덮는 `Loading`. */
export function LoadingOver() {
  return (
    <div className={`${css.loading} ${css.over}`}>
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
