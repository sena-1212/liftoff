import { Spinner } from '@astryxdesign/core/Spinner';
import css from './Loading.module.css';

/** 금방 끝나면 보이지 않게, 조금 늦게 나타난다. */
export function Loading() {
  return (
    <div className={css.loading} role="status">
      <Spinner size="md" aria-hidden="true" />
      불러오고 있어요
    </div>
  );
}
