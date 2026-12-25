import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import type { Usage } from '../api';
import { formatDay, isExhausted } from '../deploymentText';
import css from './BuildUsage.module.css';

/** 지금 주기에 쓴 빌드 시간과 상한, 초기화 날짜. */
export function BuildUsage({ usage }: { usage: Usage }) {
  const { used_minutes: used, limit_minutes: limit, reset_at: resetAt } = usage;
  return (
    <section className={css.usage} aria-label="빌드 시간">
      <span>
        빌드 시간{' '}
        <strong>
          {used} / {limit}분
        </strong>
      </span>
      <div className={css.bar}>
        <ProgressBar
          label="빌드 시간 사용량"
          isLabelHidden
          value={used}
          max={limit}
          variant={isExhausted(usage) ? 'warning' : 'accent'}
        />
      </div>
      <VisuallyHidden> · </VisuallyHidden>
      <span>{formatDay(resetAt)} 초기화</span>
    </section>
  );
}
