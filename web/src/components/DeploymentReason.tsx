import { Banner } from '@astryxdesign/core/Banner';
import type { DeploymentStatus } from '../api';
import type { ReasonText } from '../deploymentText';
import css from './DeploymentReason.module.css';

const BANNER = {
  failed: 'error',
  queued: 'info',
  verifying: 'info',
  running: 'info',
  succeeded: 'info',
  skipped: 'info',
  canceled: 'info',
} as const;

/** 배포가 왜 그렇게 됐는지와 다음에 할 일. 빌드 출력은 `DeploymentLog`가 따로 보인다. */
export function DeploymentReason({
  status,
  reason: { title, body, checks },
}: {
  status: DeploymentStatus;
  reason: ReasonText;
}) {
  return (
    <Banner status={BANNER[status]} title={title} description={body} collapsible={false}>
      {/* 덧붙일 것이 없으면 아무것도 넘기지 않는다. 빈 값을 넘기면 Banner가 빈 상자를 그린다. */}
      {checks ? (
        <div className={css.more}>
          <p>아래 내용을 확인해 주세요.</p>
          <ul>
            {checks.map((each) => (
              <li key={each}>{each}</li>
            ))}
          </ul>
        </div>
      ) : null}
    </Banner>
  );
}
