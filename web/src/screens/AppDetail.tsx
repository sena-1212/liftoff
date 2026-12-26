import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { Tab } from '@astryxdesign/core/TabList';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { Link, useMatch, useNavigate, useParams } from 'react-router';
import type { Deployment, AppDetail as Detail, Me } from '../api';
import { Ago } from '../components/Ago';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { BuildUsage } from '../components/BuildUsage';
import { Elapsed } from '../components/Elapsed';
import { EmptyState } from '../components/EmptyState';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { PageTabs } from '../components/PageTabs';
import { SignedIn } from '../components/SignedIn';
import { DeploymentStatus, StatusText } from '../components/StatusText';
import {
  commitSummary,
  type DeployBlock,
  deployBlock,
  formatResetTime,
  noCommit,
  reasonText,
  runningSince,
  TRIGGER,
} from '../deploymentText';
import { EnvPanel } from '../env/EnvPanel';
import { EnvUnapplied } from '../env/EnvUnapplied';
import { KINDS } from '../env/envText';
import css from './AppDetail.module.css';
import { appDetailQuery, explainEnvRefusal, useDeploy } from './appDetailQueries';
import { RECENT, recentQuery } from './deploymentsQueries';

const TABS = {
  overview: { label: 'Overview', path: '' },
  secrets: { label: KINDS.secret.tab, path: '/secrets' },
  variables: { label: KINDS.plain.tab, path: '/variables' },
};

/** `/app/:name`과 그 아래의 탭. 승인된 사용자와 승인이 취소된 주인이 본다. */
export function AppDetail() {
  const { name = '' } = useParams();
  return (
    <SignedIn allow="owner">
      {(me) => <Screen key={`${me.login}/${name}`} me={me} name={name} />}
    </SignedIn>
  );
}

function Screen({ me, name }: { me: Me; name: string }) {
  const client = useQueryClient();
  const app = useQuery(appDetailQuery(client, name));
  const deploy = useDeploy();
  const navigate = useNavigate();
  // 주소는 대소문자를 가리지 않는다.
  const path = useMatch('/app/:name/:tab')?.params.tab?.toLowerCase();
  const tab = (path ?? 'overview') as keyof typeof TABS;
  const [envChangedAt, setEnvChangedAt] = useState(0);
  const isEnv = tab !== 'overview';
  const detail = app.data;
  // 같은 이름으로 다시 만든 앱에 앞 앱의 요청 상태를 남기지 않는다.
  const sending =
    detail && deploy.isPending && deploy.variables?.app.id === detail.id
      ? deploy.variables.type
      : null;
  const block = detail ? deployBlock(detail, me, detail.usage) : null;
  const canDeployLatest = detail && block === null && detail.deploy_latest_enabled;
  // 빌드 시간을 다 써도 Secret만 바꿨으면 배포할 수 있어, 그때는 서버가 정한다.
  const canDeployEnv = block === null || block === 'exhausted';
  // 거절된 뒤에 다른 배포가 생겼거나 환경 변수를 또 바꿨으면 그 이유는 지난 것이다.
  const refused =
    deploy.isError &&
    deploy.variables.type === 'env' &&
    deploy.variables.app.id === detail?.id &&
    deploy.variables.after === detail.last_deployment?.id &&
    deploy.submittedAt >= envChangedAt
      ? explainEnvRefusal(deploy.error, detail.env_needs_build !== undefined)
      : undefined;
  const retry = (
    <Button label="다시 시도" size="sm" isLoading={app.isFetching} onClick={() => app.refetch()} />
  );
  const stale = app.isRefetchError && (
    <div role="alert">
      <Banner
        status="warning"
        title="앱 상태를 새로 불러오지 못했습니다"
        description="이전에 불러온 내용입니다."
        endContent={retry}
      />
    </div>
  );

  // 틀을 새로 그리면 열어 둔 메뉴가 닫히고 초점을 잃는다.
  return (
    <AppFrame
      me={me}
      title={name}
      beside={detail && <AppStatus app={detail} />}
      below={detail && <Links app={detail} />}
      aside={
        detail &&
        (detail.usage || canDeployLatest) && (
          <div className={css.actions}>
            {detail.usage && <BuildUsage usage={detail.usage} />}
            {/* Secrets와 Variables 탭의 배포는 서비스 중인 커밋을 쓴다. 최신 커밋 배포와 헷갈리지 않게 여기서는 자리만 두어, 탭을 옮겨도 탭 줄이 움직이지 않는다. */}
            {canDeployLatest && isEnv && (
              <div className={css.room} aria-hidden="true">
                <Button label="최신 커밋 배포" isDisabled />
              </div>
            )}
            {canDeployLatest && !isEnv && (
              <Button
                label="최신 커밋 배포"
                variant="primary"
                isLoading={sending === 'latest'}
                isDisabled={sending !== null}
                onClick={() => deploy.mutate({ type: 'latest', app: detail })}
              />
            )}
          </div>
        )
      }
    >
      <title>{`${isEnv ? `${TABS[tab].label} | ` : ''}${name} | Liftoff`}</title>
      {detail ? (
        <div key={detail.id} className={css.tabbed}>
          <div className={css.bar} data-sticky={detail.env_unapplied || undefined}>
            <PageTabs
              aria-label="앱 메뉴"
              value={tab}
              onChange={(next) => navigate(`/app/${name}${TABS[next as keyof typeof TABS].path}`)}
            >
              {Object.entries(TABS).map(([value, { label }]) => (
                <Tab key={value} value={value} label={label} panelId="app-panel" />
              ))}
            </PageTabs>
            <EnvUnapplied
              app={detail}
              canDeploy={canDeployEnv}
              isSending={sending === 'env'}
              refused={refused}
              isEnv={isEnv}
              onDeploy={(rebuild) =>
                deploy.mutate({
                  type: 'env',
                  app: detail,
                  after: detail.last_deployment?.id,
                  rebuild,
                })
              }
            />
          </div>
          <div id="app-panel" role="tabpanel" aria-label={TABS[tab].label} className={css.screen}>
            {stale}
            {detail.takedown && <TakenDown reason={detail.takedown.reason} />}
            {block && !(isEnv && block === 'exhausted') && (
              <Blocked block={block} app={detail} isEnv={isEnv} />
            )}
            {isEnv ? (
              <EnvPanel
                key={tab}
                app={detail}
                secret={tab === 'secrets'}
                canEdit={block !== 'revoked' && block !== 'deleting'}
                onChanged={() => setEnvChangedAt(Date.now())}
              />
            ) : (
              <Overview
                app={detail}
                updatedAt={app.dataUpdatedAt}
                block={block}
                isPlaceholder={app.isPlaceholderData}
                isSending={sending !== null}
                onRedeploy={(deploymentId) =>
                  deploy.mutate({ type: 'redeploy', app: detail, deploymentId })
                }
              />
            )}
          </div>
        </div>
      ) : (
        <>
          {stale && <div className={css.stale}>{stale}</div>}
          {app.data === null ? (
            <div className={css.failure}>
              <EmptyState
                title="앱을 찾을 수 없습니다"
                action={<Button label="앱 목록으로" size="sm" as={Link} href="/" />}
              />
            </div>
          ) : app.errorUpdatedAt > 0 ? (
            <div role="alert" className={css.failure}>
              <EmptyState title="앱을 불러오지 못했습니다" action={retry} />
            </div>
          ) : (
            <LoadingCard />
          )}
        </>
      )}
    </AppFrame>
  );
}

function Links({ app }: { app: Detail }) {
  return (
    <ul className={css.links}>
      <li>
        <Icon name="globe" />
        <TextLink href={app.url} isExternalLink newTabLabel="(새 탭에서 열림)">
          {app.url.replace(/^https?:\/\//, '')}
        </TextLink>
      </li>
      <li>
        <GitHubMark />
        <TextLink href={app.repository.html_url} isExternalLink newTabLabel="(새 탭에서 열림)">
          {app.repository.full_name}
        </TextLink>
      </li>
      <li>
        <Icon name="branch" />
        <VisuallyHidden>브랜치</VisuallyHidden>
        {app.branch}
      </li>
    </ul>
  );
}

interface OverviewProps {
  app: Detail;
  /** 앱을 읽은 때. 앱 목록에서 온 값이면 0이다. */
  updatedAt: number;
  block: DeployBlock | null;
  /** 앱 목록에서 읽은 값을 먼저 보이고 있다. */
  isPlaceholder: boolean;
  isSending: boolean;
  onRedeploy: (deploymentId: number) => void;
}

function Overview(props: OverviewProps) {
  const { app, updatedAt, block, isPlaceholder, isSending, onRedeploy } = props;
  const last = app.last_deployment;
  // 그사이 새 배포가 생겼을 수 있어, 지금의 마지막 배포를 읽은 뒤에만 다시 배포한다.
  const canRedeploy = !isPlaceholder && block === null && last?.redeployable === true;

  return (
    <>
      {/* 빌드 시간 소진은 초기화되면 풀리므로 다시 연결을 그대로 권한다. */}
      {app.access.lost && (
        <AccessLost app={app} isBlocked={block !== null && block !== 'exhausted'} />
      )}

      <Recent
        app={app}
        updatedAt={updatedAt}
        canRedeploy={canRedeploy}
        isSending={isSending}
        onRedeploy={onRedeploy}
      />
    </>
  );
}

interface RecentProps {
  app: Detail;
  updatedAt: number;
  canRedeploy: boolean;
  isSending: boolean;
  onRedeploy: (deploymentId: number) => void;
}

/** 최근 배포와, 지금 주소에서 응답하는 버전. */
function Recent({ app, updatedAt, canRedeploy, isSending, onRedeploy }: RecentProps) {
  const list = useQuery(recentQuery(app.id));
  const last = app.last_deployment;
  const read = list.data?.deployments;
  // 다시 읽는 동안 isError가 꺼지므로 실패한 적이 있는지로 본다.
  const failed = !read && list.errorUpdatedAt > 0;
  const isLoading = list.isPending && !failed;
  const newest = read?.[0]?.id ?? 0;
  // 두 조회의 시점이 엇갈리거나 이력을 읽지 못해도 마지막 배포는 보인다.
  const all = last && last.id > newest ? [{ ...last, serving: false }, ...(read ?? [])] : read;
  // 두 조회에 다 있는 배포는 나중에 읽은 값을 보인다.
  const isAppFresher = updatedAt > list.dataUpdatedAt;
  const rows = (all ?? [])
    .slice(0, RECENT)
    .map((each) => (isAppFresher && each.id === last?.id ? { ...each, ...last } : each));

  const version = app.state === 'active' && app.service_state !== 'none' && app.serving_version;
  // 앱 정보와 이력이 모두 그렇다고 할 때만 서비스 중으로 표시한다.
  const serving =
    version && app.serving
      ? rows.find((each) => each.serving && each.commit_sha === version.commit_sha)
      : undefined;

  return (
    <section className={css.card} aria-labelledby="recent">
      <div className={css.head}>
        <h2 id="recent">최근 배포</h2>
        {/* 이력에 더 새 배포가 있으면 맨 윗줄이 아닌 배포를 다시 배포하게 된다. */}
        {last && canRedeploy && last.id >= newest && (
          <div className={css.menu}>
            <MoreMenu
              label="최근 배포 메뉴"
              size="sm"
              alignment="end"
              items={[
                {
                  label: '다시 배포',
                  isDisabled: isSending,
                  onClick: () => onRedeploy(last.id),
                },
              ]}
            />
          </div>
        )}
      </div>
      {version && !serving && !isLoading && (
        <div className={css.serving}>
          {app.service_state === 'checking' ? (
            <StatusText tone="waiting">서비스 상태를 확인하는 중</StatusText>
          ) : (
            <span className={css.none}>서비스 중인 버전</span>
          )}
          <Commit app={app} sha={version.commit_sha} message={version.commit_message} />
        </div>
      )}
      {last ? (
        <>
          <ul className={css.recent}>
            {rows.map((each) => (
              <li key={each.id}>
                <Row
                  deployment={each}
                  isServing={each === serving}
                  why={each.id === last.id ? reasonText(app, each)?.title : undefined}
                />
              </li>
            ))}
            {isLoading && <LoadingRows />}
          </ul>
          {failed && (
            <p className={css.none}>이전 배포를 불러오지 못했습니다. 잠시 후 다시 확인합니다.</p>
          )}
          <Link to={`/deployments?app=${app.id}`} className={css.history}>
            배포 이력 전체 보기
          </Link>
        </>
      ) : (
        <p className={css.none}>아직 배포한 적이 없습니다.</p>
      )}
    </section>
  );
}

interface RowProps {
  deployment: Deployment;
  isServing: boolean;
  why: string | undefined;
}

function Row({ deployment, isServing, why }: RowProps) {
  const { id, status, trigger, commit_sha: sha, created_at: createdAt } = deployment;
  const message = commitSummary(deployment.commit_message);
  const short = sha.slice(0, 7);
  const since = runningSince(deployment);
  return (
    <Link to={`/deployments/${id}`} className={css.row}>
      <DeploymentStatus status={status} />
      <span className={css.what}>
        <span className={css.subject}>
          <span>{message || short || noCommit(status)}</span>
          {isServing && <Badge variant="green" label="서비스 중" />}
        </span>
        <span className={css.meta}>
          {message && short && <code>{short}</code>}
          {trigger !== 'push' && Object.hasOwn(TRIGGER, trigger) && <span>{TRIGGER[trigger]}</span>}
          {since && (
            <span aria-hidden="true">
              <Elapsed since={since} /> 경과
            </span>
          )}
          {why && <span>{why}</span>}
        </span>
      </span>
      <Ago at={createdAt} />
    </Link>
  );
}

const ACCESS_LOST: Record<string, string> = {
  installation_deleted: 'GitHub에서 Liftoff 설치가 삭제되었거나 이 저장소가 빠졌습니다.',
  installation_suspended: 'GitHub에서 Liftoff 앱 설치가 정지되었습니다.',
  repository_removed: '저장소가 Liftoff 연결 목록에서 빠졌습니다.',
};

function TakenDown({ reason }: { reason: string }) {
  return (
    <Banner
      status="warning"
      title="관리자가 이 앱을 일시 중지했습니다"
      description={<span className={css.reason}>{reason}</span>}
    />
  );
}

/** 배포가 다른 이유로 막혀 있으면 다시 연결해도 배포되지 않아, 끊긴 사실만 알린다. */
function AccessLost({ app, isBlocked }: { app: Detail; isBlocked: boolean }) {
  const { reason, reconnect_url: reconnect } = app.access;
  const why = reason && Object.hasOwn(ACCESS_LOST, reason) ? ACCESS_LOST[reason] : undefined;
  if (isBlocked)
    return <Banner status="warning" title="저장소 연결이 끊겼습니다" description={why} />;
  return (
    <Banner
      status="warning"
      title="저장소 연결이 끊겨 배포가 중지되었습니다"
      description={`${why ?? ''} 다시 연결하면 다음 푸시부터 배포합니다.`.trim()}
      endContent={reconnect && <Button label="다시 연결" size="sm" href={reconnect} />}
    />
  );
}

/** 배포 버튼 대신 보이는 안내. */
function Blocked({ block, app, isEnv }: { block: DeployBlock; app: Detail; isEnv: boolean }) {
  if (block === 'taken_down') return null;
  if (block === 'deleting') return <Banner status="info" title="앱을 삭제하고 있습니다" />;
  if (block === 'revoked' && isEnv) {
    return (
      <Banner
        status="warning"
        title="승인이 취소되어 환경 변수를 바꿀 수 없습니다"
        description="관리자에게 문의해 주세요."
      />
    );
  }
  if (block === 'revoked') {
    return (
      <Banner
        status="warning"
        title="승인이 취소되어 배포할 수 없습니다"
        description="관리자에게 문의해 주세요."
      />
    );
  }
  return (
    <Banner
      status="warning"
      title="빌드 시간을 모두 썼습니다"
      description={`${app.usage ? `${formatResetTime(app.usage.reset_at)}에 초기화됩니다. ` : ''}그때까지 배포할 수 없습니다.`}
    />
  );
}

function Commit({ app, sha, message }: { app: Detail; sha: string; message?: string }) {
  const summary = commitSummary(message);
  return (
    <span className={css.commit}>
      <TextLink
        href={`${app.repository.html_url}/commit/${sha}`}
        isExternalLink
        newTabLabel="(새 탭에서 열림)"
      >
        <code>{sha.slice(0, 7)}</code>
      </TextLink>
      {summary && <span className={css.message}>{summary}</span>}
    </span>
  );
}

function LoadingRows() {
  return [0, 1].map((i) => (
    <li key={i} className={`${css.row} ${css.loading}`} aria-hidden="true">
      <Skeleton width={56} height={14} index={i} />
      <span className={css.what}>
        <Skeleton width="45%" height={14} index={i} />
        <Skeleton width={72} height={12} index={i} />
      </span>
      <Skeleton width={48} height={14} index={i} />
    </li>
  ));
}

function LoadingCard() {
  return (
    <div className={`${css.screen} ${css.loading}`}>
      <VisuallyHidden as="p" role="status">
        불러오는 중
      </VisuallyHidden>
      <div className={css.card}>
        <div className={css.head}>
          <Skeleton width={72} height={16} />
        </div>
        <ul className={css.recent}>
          <LoadingRows />
        </ul>
      </div>
    </div>
  );
}
