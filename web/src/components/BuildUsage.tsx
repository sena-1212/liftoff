import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { useId } from 'react';
import type { Usage } from '../api';
import { formatResetTime, isExhausted } from '../deploymentText';
import css from './BuildUsage.module.css';

/** 이번 달에 쓴 빌드 시간과 상한, 초기화 시각. */
export function BuildUsage({ usage }: { usage: Usage }) {
  const title = useId();
  const { used_minutes: used, limit_minutes: limit, reset_at: resetAt } = usage;
  return (
    <section className={css.usage} aria-labelledby={title}>
      <div className={css.head}>
        <h2 id={title}>이번 달 빌드 시간</h2>
        <p>
          {used}분 / {limit}분
        </p>
      </div>
      <ProgressBar
        label="이번 달 빌드 시간 사용량"
        isLabelHidden
        value={used}
        max={limit}
        variant={isExhausted(usage) ? 'warning' : 'accent'}
      />
      <p className={css.reset}>{formatResetTime(resetAt)}에 초기화됩니다.</p>
    </section>
  );
}
