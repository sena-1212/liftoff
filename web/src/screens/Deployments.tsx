import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { type UseQueryResult, useQuery, useQueryClient } from '@tanstack/react-query';
import type { MouseEvent, ReactNode } from 'react';
import { Link, Navigate, useNavigate, useSearchParams } from 'react-router';
import type {
  Apps,
  DeploymentFilter,
  DeploymentFilterStatus,
  DeploymentStatus,
  HistoryDeployment,
  Me,
} from '../api';
import { AppFrame } from '../components/AppFrame';
import { BuildUsage } from '../components/BuildUsage';
import { EmptyState } from '../components/EmptyState';
import { Icon } from '../components/Icon';
import { Loading } from '../components/Loading';
import { Select } from '../components/Select';
import { StatusText } from '../components/StatusText';
import {
  commitSummary,
  elapsed,
  formatTime,
  noCommit,
  relativeTime,
  STATUS,
  TRIGGER,
} from '../deploymentText';
import { meQuery } from '../queries';
import css from './Deployments.module.css';
import { historyAppsQuery, historyQuery, useMoreDeployments } from './deploymentsQueries';

/** 로그인하지 않았으면 `/login`으로, 승인 전이면 `/`로 보낸다. */
export function SignedIn({ children }: { children: (me: Me) => ReactNode }) {
  const me = useQuery(meQuery);
  if (me.data === null) return <Navigate to="/login" replace />;
  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : me.data.status === 'pending' && !me.data.admin) {
    return <Navigate to="/" replace />;
  }
  return me.data ? children(me.data) : <Loading />;
}

const STATUS_FILTER: Record<
  DeploymentFilterStatus,
  { label: string; tone: (typeof STATUS)[DeploymentStatus]['tone'] }
> = {
  in_progress: { label: '진행 중', tone: 'waiting' },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  skipped: { label: '건너뜀', tone: 'off' },
  canceled: { label: '취소', tone: 'off' },
};

/** 상태 선택지 앞의 색 점. 목록의 상태 표시와 같은 색이다. 톤이 없으면 빈 동그라미다. */
function Dot({ tone }: { tone?: string }) {
  return <span className={css.dot} data-tone={tone} aria-hidden="true" />;
}
const ALL = 'all';

/** `/deployments`. 거른 조건은 주소의 `app`과 `status`다. */
export function Deployments() {
  return <SignedIn>{(me) => <History key={me.login} me={me} />}</SignedIn>;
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
    setParams((now) => {
      if (value === ALL) now.delete(name);
      else now.set(name, value);
      return now;
    });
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
          // 주소의 앱이 목록에 없으면(목록을 읽지 못했거나 삭제된 앱) 기본 문구 대신 이것을 보인다.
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
        key={`${filter.app}/${filter.status}`}
        filter={filter}
        apps={apps}
        canCreate={me.status !== 'revoked'}
        onReset={() => setParams({})}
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

/** 목록 위에 보일 읽기 실패 안내. 한 번에 하나만 보이고, 이력의 것이 먼저다. */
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
  const more = useMoreDeployments(filter);
  const rows = list.data?.deployments;
  const before = list.data?.next_before;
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
      <table className={css.table}>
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
            rows.map((each) => <Row key={each.id} deployment={each} now={list.dataUpdatedAt} />)
          ) : (
            <LoadingRows />
          )}
        </tbody>
      </table>
      {!rows && (
        <p className={css.hidden} role="status">
          불러오는 중
        </p>
      )}
      {typeof before === 'number' && (
        <div className={css.more}>
          <Button label="더 보기" isLoading={more.isPending} onClick={() => more.mutate(before)} />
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
  const to = `/deployments/${id}`;
  // 줄의 빈 곳을 눌러도 상세로 간다. 링크와 글자 선택은 그대로 둔다.
  const openRow = ({ target, metaKey, ctrlKey, shiftKey }: MouseEvent) => {
    if (metaKey || ctrlKey || shiftKey || window.getSelection()?.toString()) return;
    if (target instanceof Element && target.closest('a')) return;
    navigate(to);
  };
  return (
    // 키보드로는 커밋 링크로 간다.
    <tr onClick={openRow}>
      <td>
        <StatusText tone={STATUS[status].tone}>{STATUS[status].label}</StatusText>
        {took && <span className={css.took}>{took}</span>}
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
