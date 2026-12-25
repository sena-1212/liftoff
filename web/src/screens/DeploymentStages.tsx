import { Button } from '@astryxdesign/core/Button';
import { Collapsible } from '@astryxdesign/core/Collapsible';
import { type AnimatedLayout, useAnimatedLayout } from '@astryxdesign/core/hooks';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { type ReactNode, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { DeploymentDetail, DeploymentStage, LogChunk, LogSummary } from '../api';
import { DeploymentLog, isError, type LogRow, StageLog } from '../components/DeploymentLog';
import { DeploymentReason } from '../components/DeploymentReason';
import { Elapsed } from '../components/Elapsed';
import { StatusText } from '../components/StatusText';
import { useCopy } from '../components/useCopy';
import { between, type ReasonText, stageName } from '../deploymentText';
import { stageStatus } from '../status';
import css from './DeploymentStages.module.css';
import { buildLogQuery } from './deploymentsQueries';

type Rows = Partial<Record<DeploymentStage['name'], LogRow[]>>;

/** 조각을 단계별 줄로 나눈다. 줄 번호가 건너뛰면 생략했다고 알린다. */
function stageRows(chunks: LogChunk[]): Rows {
  const rows: Rows = {};
  let expected = 1;
  for (const { stage, first_line: first, text } of chunks) {
    rows[stage] ??= [];
    const stageLines = rows[stage];
    if (first > expected) {
      const range = first - 1 === expected ? `${expected}` : `${expected}~${first - 1}`;
      stageLines.push({ number: null, text: `${range}번 줄은 생략했습니다` });
    }
    const lines = text.split('\n');
    lines.forEach((line, index) => {
      stageLines.push({ number: first + index, text: line });
    });
    expected = first + lines.length;
  }
  return rows;
}

const allText = (rows: Rows) =>
  (Object.keys(rows) as (keyof Rows)[])
    .map((name) =>
      [`=== ${stageName(name)} ===`, ...(rows[name] ?? []).map((row) => row.text)].join('\n'),
    )
    .join('\n\n');

/** 로그를 남기는 단계. */
const LOGGED = new Set<DeploymentStage['name']>(['source', 'build']);

interface Props {
  deployment: DeploymentDetail;
  stages: DeploymentStage[];
  logs: LogSummary;
  reason: ReasonText | null;
}

/** 진행 단계별 결과와 로그. */
export function DeploymentStages({ deployment: { id, status }, stages, logs, reason }: Props) {
  const title = useId();
  const area = useRef<HTMLElement>(null);
  const animatedLayout = useAnimatedLayout({ containerRef: area });
  const client = useQueryClient();
  const isStored = logs.state === 'stored';
  const log = useQuery({ ...buildLogQuery(client, id), enabled: isStored });
  // 보관 기간이 지나면 읽어 둔 로그도 버린다.
  const chunks = isStored ? log.data?.chunks : undefined;
  const rows = useMemo(() => stageRows(chunks ?? []), [chunks]);
  const isExpired = logs.state === 'expired';
  useEffect(() => {
    if (isExpired) client.removeQueries({ queryKey: buildLogQuery(client, id).queryKey });
  }, [client, id, isExpired]);
  const copy = useCopy('로그를');

  const failed = stages.find((stage) => stage.status === 'failed')?.name;
  // 실패한 단계의 로그에서 오류 줄을 찾을 수 없으면 이유를 그 단계에 둔다.
  const reasonInStage =
    reason !== null &&
    failed !== undefined &&
    logs.state !== 'legacy' &&
    (!isStored ||
      failed === 'deploy' ||
      // 로그를 읽지 못했을 때도 이유를 둔다.
      ((log.data !== undefined || log.errorUpdatedAt > 0) &&
        !rows[failed]?.some((row) => isError(row.text))));
  const banner = reason && (
    <Reason
      status={status}
      reason={reason}
      canCopy={status === 'failed' && (reasonInStage || failed === undefined)}
    />
  );
  const hasLines = Object.keys(rows).length > 0;

  return (
    <>
      {!reasonInStage && banner}
      <section ref={area} className={css.stages} aria-labelledby={title}>
        <div className={css.head}>
          <h2 id={title}>진행 단계</h2>
          {hasLines && (
            <div className={css.copy}>
              <Button label="전체 로그 복사" size="sm" onClick={() => copy(allText(rows))} />
            </div>
          )}
        </div>
        {logs.state === 'expired' && (
          <p className={css.note}>로그 보관 기간(30일)이 지나 로그를 볼 수 없습니다.</p>
        )}
        {logs.state !== 'expired' && logs.missing && (
          <p className={css.note}>로그 일부를 받지 못했습니다.</p>
        )}
        <div className={css.list}>
          {stages.map((stage) => {
            const { name } = stage;
            const lines = rows[name] ?? [];
            const here = reasonInStage && name === failed ? banner : null;
            const hasLog =
              isStored &&
              (lines.length > 0 ||
                (LOGGED.has(name) && !['waiting', 'skipped'].includes(stage.status)));
            return (
              <Stage key={name} stage={stage} animatedLayout={animatedLayout}>
                {hasLog || here ? (
                  <>
                    {here}
                    {hasLog && (
                      <>
                        {lines.length > 0 ? (
                          <StageLog
                            // 다시 빌드한 로그는 처음 연 것처럼 보인다.
                            key={log.data?.generation}
                            copyLabel={
                              name === 'source' ? '소스 로그 복사' : `${stageName(name)} 로그 복사`
                            }
                            rows={lines}
                            fromEnd={stage.status === 'running' || stage.status === 'failed'}
                            markErrors={stage.status === 'failed'}
                          />
                        ) : (
                          !log.isError && (
                            <p className={css.note}>
                              {log.data === undefined
                                ? '로그를 불러오는 중입니다.'
                                : stage.status === 'running'
                                  ? '아직 로그가 없습니다.'
                                  : '로그가 없습니다.'}
                            </p>
                          )
                        )}
                        {log.isError && (
                          <div role="alert" className={css.error}>
                            <p>로그를 불러오지 못했습니다.</p>
                            <Button
                              label="다시 시도"
                              size="sm"
                              isLoading={log.isFetching}
                              onClick={() => log.refetch()}
                            />
                          </div>
                        )}
                      </>
                    )}
                  </>
                ) : null}
              </Stage>
            );
          })}
        </div>
      </section>
      {logs.state === 'legacy' && reason?.output && <DeploymentLog output={reason.output} />}
    </>
  );
}

function Reason({
  status,
  reason,
  canCopy,
}: {
  status: DeploymentDetail['status'];
  reason: ReasonText;
  canCopy: boolean;
}) {
  const copy = useCopy('실패 이유를');
  const text = [reason.title, reason.body, ...(reason.checks ?? [])].filter(Boolean).join('\n');
  return (
    <div className={css.reason}>
      <DeploymentReason status={status} reason={reason} />
      {canCopy && (
        <div className={css.copy}>
          <Button label="실패 이유 복사" size="sm" onClick={() => copy(text)} />
        </div>
      )}
    </div>
  );
}

/** 접히는 움직임(`--duration-medium`)이 끝날 때까지 내용을 남기는 시간. */
const FOLD_MS = 400;

/** 진행 중이거나 실패한 단계는 펼쳐진 채 보인다. */
function Stage({
  stage: { name, status, started_at: started, finished_at: finished },
  animatedLayout,
  children,
}: {
  stage: DeploymentStage;
  animatedLayout: AnimatedLayout;
  children: ReactNode;
}) {
  const [isOpen, setOpen] = useState<boolean | null>(null);
  const [isFolding, setFolding] = useState(false);
  useEffect(() => {
    if (!isFolding) return;
    const timer = setTimeout(() => setFolding(false), FOLD_MS);
    return () => clearTimeout(timer);
  }, [isFolding]);
  const [seen, setSeen] = useState(status);
  // 읽던 로그가 사라지지 않게, 저절로 펼친 단계는 끝나도 접지 않는다.
  if (isOpen === null && (status === 'running' || status === 'failed')) setOpen(true);
  // 진행 중에 접었어도 실패하면 한 번 펼친다.
  if (seen !== status) {
    setSeen(status);
    if (status === 'failed') setOpen(true);
  }
  const { label, tone, isMoving } = stageStatus(status);
  const ran = status === 'succeeded' || status === 'failed' || status === 'canceled';
  const took = ran && started && finished ? between(started, finished) : null;
  const head = (
    <span className={css.summary}>
      <span className={css.name}>{stageName(name)}</span>
      <span className={css.result}>
        <StatusText tone={tone} isMoving={isMoving}>
          {label}
        </StatusText>
        <span className={css.time}>
          {took ?? (isMoving && started && <Elapsed since={started} />)}
        </span>
      </span>
    </span>
  );
  return (
    <section className={css.stage} aria-label={`${stageName(name)} 단계`}>
      {children ? (
        <Collapsible
          trigger={head}
          chevronPosition="start"
          isOpen={isOpen === true}
          onOpenChange={(next) => {
            setOpen(next);
            setFolding(!next);
          }}
          animatedLayout={animatedLayout}
        >
          {(isOpen || isFolding) && <div className={css.body}>{children}</div>}
        </Collapsible>
      ) : (
        <div className={css.plain}>{head}</div>
      )}
    </section>
  );
}
