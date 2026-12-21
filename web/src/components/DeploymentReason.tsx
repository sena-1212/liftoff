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

// 실패한 까닭은 출력의 끝에 있으므로 끝부터 보인다. 출력이 그대로면 사용자가 옮긴 위치를 둔다.
const scrollToEnd = (element: HTMLPreElement | null) => {
  if (element) element.scrollTop = element.scrollHeight;
};

/** 마지막 배포가 왜 그렇게 됐는지와 다음에 할 일. */
export function DeploymentReason({
  status,
  reason: { title, body, checks, output },
}: {
  status: DeploymentStatus;
  reason: ReasonText;
}) {
  // 덧붙일 것이 없으면 아무것도 넘기지 않는다. 빈 값을 넘기면 Banner가 빈 상자를 그린다.
  const more = (checks || output) && (
    <>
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
          <pre key={output} ref={scrollToEnd} tabIndex={0}>
            {output}
          </pre>
        </figure>
      )}
    </>
  );
  return (
    <Banner status={BANNER[status]} title={title} description={body} collapsible={false}>
      {more || null}
    </Banner>
  );
}
