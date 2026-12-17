import { Spinner } from '@astryxdesign/core/Spinner';
import css from './Loading.module.css';

/** 내 정보를 읽는 동안의 화면. 금방 끝나면 보이지 않게, 조금 늦게 나타난다. */
export function Loading() {
  return (
    <main className={css.loading}>
      <div role="status">
        <Spinner size="md" aria-hidden="true" />
        불러오는 중
      </div>
    </main>
  );
}
