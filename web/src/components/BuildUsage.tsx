import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import type { Usage } from '../api';
import { formatDay, isExhausted } from '../deploymentText';
import css from './BuildUsage.module.css';

/** 이번 달에 쓴 빌드 시간과 상한, 초기화 날짜를 한 줄로 보인다. */
export function BuildUsage({ usage }: { usage: Usage }) {
  const { used_minutes: used, limit_minutes: limit, reset_at: resetAt } = usage;
  return (
    <section className={css.usage} aria-label="이번 달 빌드 시간">
      <span>
        빌드 시간{' '}
        <strong>
          {used} / {limit}분
        </strong>
      </span>
      <div className={css.bar}>
        <ProgressBar
          label="이번 달 빌드 시간 사용량"
          isLabelHidden
          value={used}
          max={limit}
          variant={isExhausted(usage) ? 'warning' : 'accent'}
        />
      </div>
      {/* 화면에서는 막대가 두 값을 가른다. */}
      <span className={css.hidden}> · </span>
      <span>{formatDay(resetAt)} 초기화</span>
    </section>
  );
}
