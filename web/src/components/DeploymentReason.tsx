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

/** 마지막 배포가 왜 그렇게 됐는지와 다음에 할 일. */
export function DeploymentReason({
  status,
  reason: { title, body, checks, output },
}: {
  status: DeploymentStatus;
  reason: ReasonText;
}) {
  return (
    <Banner status={BANNER[status]} title={title} description={body} collapsible={false}>
      {checks && (
        <div className={css.more}>
          <p>아래 내용을 확인해 주세요.</p>
          <ul>
            {checks.map((each) => (
              <li key={each}>{each}</li>
            ))}
          </ul>
        </div>
      )}
      {output && (
        <figure className={css.more}>
          <figcaption>빌드 출력 (마지막 부분)</figcaption>
          {/* 긴 출력은 안에서 스크롤하므로 키보드로도 움직일 수 있게 한다. */}
          {/* biome-ignore lint/a11y/noNoninteractiveTabindex: 스크롤 영역이다. */}
          <pre tabIndex={0}>{output}</pre>
        </figure>
      )}
    </Banner>
  );
}
