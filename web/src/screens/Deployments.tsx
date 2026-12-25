import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { type UseQueryResult, useQuery, useQueryClient } from '@tanstack/react-query';
import type { MouseEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router';
import type { Apps, DeploymentFilter, DeploymentFilterStatus, HistoryDeployment, Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { BuildUsage } from '../components/BuildUsage';
import { Elapsed } from '../components/Elapsed';
import { EmptyState } from '../components/EmptyState';
import { Icon } from '../components/Icon';
import { Select } from '../components/Select';
import { SignedIn } from '../components/SignedIn';
import { DeploymentStatus } from '../components/StatusText';
import {
  commitSummary,
  elapsed,
  formatTime,
  noCommit,
  relativeTime,
  runningSince,
  TRIGGER,
} from '../deploymentText';
import type { Tone } from '../status';
import css from './Deployments.module.css';
import { historyAppsQuery, historyQuery, useMoreDeployments } from './deploymentsQueries';

const STATUS_FILTER: Record<DeploymentFilterStatus, { label: string; tone: Tone }> = {
  in_progress: { label: '진행 중', tone: 'waiting' },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  skipped: { label: '건너뜀', tone: 'off' },
  canceled: { label: '취소', tone: 'off' },
};

function Dot({ tone }: { tone?: string }) {
  return <span className={css.dot} data-tone={tone} aria-hidden="true" />;
}
const ALL = 'all';

/** `/deployments`. 거른 조건은 주소의 `app`과 `status`다. */
export function Deployments() {
  return <SignedIn allow="owner">{(me) => <History key={me.login} me={me} />}</SignedIn>;
}

function History({ me }: { me: Me }) {
  const [params, setParams] = useSearchParams();
  const apps = useQuery(historyAppsQuery);
  const appParam = params.get('app') ?? '';
  const statusParam = params.get('status') ?? '';
  // 주소를 고쳐 쓴 잘못된 값은 거르지 않은 것으로 본다.
  const filter: DeploymentFilter = {
    app: /^[1-9]\d*$/.test(appParam) ? Number(appParam) : null,
    status: Object.hasOwn(STATUS_FILTER, statusParam)
      ? (statusParam as DeploymentFilterStatus)
      : null,
  };
  const choose = (name: 'app' | 'status', value: string) =>
    setParams(
      (now) => {
        if (value === ALL) now.delete(name);
        else now.set(name, value);
        return now;
      },
      { preventScrollReset: true },
    );
  const count = apps.data?.apps.length;

  return (
    <AppFrame
      me={me}
      title="배포 이력"
      below={count ? `앱 ${count}개의 배포` : undefined}
      aside={apps.data?.usage && <BuildUsage usage={apps.data.usage} />}
    >
      <title>배포 이력 | Liftoff</title>
      <div className={css.filters}>
        <Select
          label="앱"
          isLabelHidden
          width="100%"
          // 주소의 앱이 목록에 없을 때 보인다.
          placeholder="앱"
          startIcon={
            <span className={css.filterIcon}>
              <Icon name="app" />
            </span>
          }
          value={String(filter.app ?? ALL)}
          onChange={(value) => choose('app', value)}
          options={[
            { value: ALL, label: '앱 전체' },
            ...(apps.data?.apps.map((app) => ({ value: String(app.id), label: app.name })) ?? []),
          ]}
        />
        <Select
          label="상태"
          isLabelHidden
          width="100%"
          value={filter.status ?? ALL}
          onChange={(value) => choose('status', value)}
          options={[
            { value: ALL, label: '상태 전체', icon: <Dot /> },
            ...Object.entries(STATUS_FILTER).map(([value, { label, tone }]) => ({
              value,
              label,
              icon: <Dot tone={tone} />,
            })),
          ]}
        />
      </div>
      <List
        filter={filter}
        apps={apps}
        canCreate={me.status !== 'revoked'}
        onReset={() => setParams({}, { preventScrollReset: true })}
      />
    </AppFrame>
  );
}

interface ListProps {
  filter: DeploymentFilter;
  apps: UseQueryResult<Apps>;
  canCreate: boolean;
  onReset: () => void;
}

function readFailure(list: UseQueryResult, apps: UseQueryResult<Apps>) {
  const stale = { status: 'warning', description: '이전에 불러온 내용입니다.' } as const;
  if (list.isRefetchError) return { ...stale, title: '배포 이력을 새로 불러오지 못했습니다' };
  if (apps.isRefetchError) return { ...stale, title: '앱 목록을 새로 불러오지 못했습니다' };
  if (apps.data || apps.errorUpdatedAt === 0) return null;
  return {
    status: 'error',
    title: '앱 목록을 불러오지 못했습니다',
    description: '잠시 후 다시 시도해 주세요.',
  } as const;
}

function List({ filter, apps, canCreate, onReset }: ListProps) {
  const client = useQueryClient();
  const list = useQuery(historyQuery(client, filter));
  const more = useMoreDeployments();
  const rows = list.data?.deployments;
  const before = list.data?.next_before;
  const asked = more.isPending ? more.variables : null;
  const isReadingMore =
    asked?.before === before &&
    asked?.filter.app === filter.app &&
    asked?.filter.status === filter.status;
  const retry = (
    <Button
      label="다시 시도"
      size="sm"
      isLoading={list.isFetching || apps.isFetching}
      onClick={() => {
        list.refetch();
        apps.refetch();
      }}
    />
  );
  const failure = readFailure(list, apps);
  const notice = failure && (
    <div role="alert" className={css.stale}>
      <Banner {...failure} endContent={retry} />
    </div>
  );

  if (!rows && list.errorUpdatedAt > 0) {
    return (
      <div role="alert" className={css.notice}>
        <EmptyState title="배포 이력을 불러오지 못했습니다" action={retry} />
      </div>
    );
  }
  if (rows?.length === 0) {
    const isFiltered = filter.app !== null || filter.status !== null;
    return (
      <>
        {notice}
        <div className={css.notice}>
          {isFiltered ? (
            <EmptyState
              title="조건에 맞는 배포가 없습니다"
              action={<Button label="필터 초기화" onClick={onReset} />}
            />
          ) : (
            <EmptyState
              title="아직 배포한 적이 없습니다"
              action={
                canCreate && (
                  <Button label="저장소 가져오기" variant="primary" as={Link} href="/apps/new" />
                )
              }
            />
          )}
        </div>
      </>
    );
  }
  return (
    <>
      {notice}
      <table className={css.table} aria-busy={list.isPlaceholderData}>
        <thead>
          <tr>
            <th scope="col">상태</th>
            <th scope="col">앱</th>
            <th scope="col">커밋</th>
            <th scope="col">시각</th>
          </tr>
        </thead>
        <tbody>
          {rows ? (
            rows.map((each) => (
              <Row key={each.id} deployment={each} now={list.dataUpdatedAt || Date.now()} />
            ))
          ) : (
            <LoadingRows />
          )}
        </tbody>
      </table>
      {(!rows || list.isPlaceholderData) && (
        <VisuallyHidden as="p" role="status">
          불러오는 중
        </VisuallyHidden>
      )}
      {typeof before === 'number' && (
        <div className={css.more}>
          <Button
            label="더 보기"
            isLoading={isReadingMore}
            isDisabled={list.isPlaceholderData}
            onClick={() => more.mutate({ filter, before })}
          />
        </div>
      )}
    </>
  );
}

function Row({ deployment, now }: { deployment: HistoryDeployment; now: number }) {
  const { id, app, status, trigger, commit_sha: sha, created_at: createdAt } = deployment;
  const navigate = useNavigate();
  const message = commitSummary(deployment.commit_message);
  const short = sha.slice(0, 7);
  const took = elapsed(deployment);
  const since = runningSince(deployment);
  const to = `/deployments/${id}`;
  // 링크와 글자 선택은 그대로 둔다.
  const openRow = ({ target, metaKey, ctrlKey, shiftKey }: MouseEvent) => {
    if (metaKey || ctrlKey || shiftKey || window.getSelection()?.toString()) return;
    if (target instanceof Element && target.closest('a')) return;
    navigate(to);
  };
  return (
    <tr onClick={openRow}>
      <td>
        <DeploymentStatus status={status} />
        {(took || since) && (
          <span className={css.took}>{since ? <Elapsed since={since} /> : took}</span>
        )}
      </td>
      <td>
        <span className={css.app}>
          <span className={css.mark}>
            <Icon name="app" />
          </span>
          <span className={css.name}>{app.name}</span>
        </span>
      </td>
      <td>
        <div className={css.subject}>
          <Link to={to}>{message || short || noCommit(status)}</Link>
          {deployment.serving && <Badge variant="green" label="서비스 중" />}
        </div>
        <div className={css.meta}>
          {message && short && <code>{short}</code>}
          <span className={css.branch}>{app.branch}</span>
          {trigger !== 'push' && Object.hasOwn(TRIGGER, trigger) && <span>{TRIGGER[trigger]}</span>}
        </div>
      </td>
      <td>
        <time dateTime={createdAt} title={formatTime(createdAt)}>
          {relativeTime(createdAt, now)}
        </time>
      </td>
    </tr>
  );
}

function LoadingRows() {
  return [0, 1, 2].map((i) => (
    <tr key={i} className={css.loading}>
      <td>
        <Skeleton width={56} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={100} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={220} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={48} height={14} index={i} />
      </td>
    </tr>
  ));
}
