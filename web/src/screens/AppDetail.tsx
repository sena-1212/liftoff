import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useQuery } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { Link, Navigate, useParams } from 'react-router';
import type { Deployment, AppDetail as Detail, Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { BuildUsage } from '../components/BuildUsage';
import { EmptyState } from '../components/EmptyState';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { Loading } from '../components/Loading';
import { StatusText } from '../components/StatusText';
import {
  commitSummary,
  type DeployBlock,
  deployBlock,
  formatResetTime,
  formatTime,
  noCommit,
  reasonText,
  STATUS,
  TRIGGER,
} from '../deploymentText';
import { meQuery } from '../queries';
import css from './AppDetail.module.css';
import { appDetailQuery, useDeploy } from './appDetailQueries';

/** `/app/:name`. 로그인하지 않았으면 `/login`으로, 승인 전이면 `/`로 보낸다. */
export function AppDetail() {
  const me = useQuery(meQuery);
  const { name = '' } = useParams();

  if (me.data === null) return <Navigate to="/login" replace />;
  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : me.data.status === 'pending' && !me.data.admin) {
    return <Navigate to="/" replace />;
  }
  if (!me.data) return <Loading />;
  return <Screen key={`${me.data.login}/${name}`} me={me.data} name={name} />;
}

function Screen({ me, name }: { me: Me; name: string }) {
  const app = useQuery(appDetailQuery(name));
  const deploy = useDeploy();
  const detail = app.data;
  // 같은 이름으로 다시 만든 앱에는 앞 앱에 보낸 요청의 상태를 남기지 않는다.
  const sending =
    detail && deploy.isPending && deploy.variables?.app.id === detail.id
      ? deploy.variables.type
      : null;
  const block = detail ? deployBlock(detail, me, detail.usage) : null;
  const canDeployLatest = detail && block === null && detail.deploy_latest_enabled;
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

  // 앱을 받기 전후로 같은 틀을 그대로 둔다. 틀을 새로 그리면 열어 둔 계정·테마 메뉴가 닫히고 초점을 잃는다.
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
            {canDeployLatest && (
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
      <title>{`${name} | Liftoff`}</title>
      {detail ? (
        <Overview
          key={detail.id}
          app={detail}
          block={block}
          stale={stale}
          isSending={sending !== null}
          onRedeploy={(deploymentId) =>
            deploy.mutate({ type: 'redeploy', app: detail, deploymentId })
          }
        />
      ) : (
        <>
          {stale && <div className={css.stale}>{stale}</div>}
          {app.data === null ? (
            <div className={css.failure}>
              <EmptyState
                title="앱을 찾을 수 없습니다"
                action={<Button label="앱 목록으로" as={Link} href="/" />}
              />
            </div>
          ) : app.errorUpdatedAt > 0 ? (
            <div role="alert" className={css.failure}>
              <EmptyState title="앱을 불러오지 못했습니다" action={retry} />
            </div>
          ) : (
            <LoadingCards />
          )}
        </>
      )}
    </AppFrame>
  );
}

/** 제목 아래의 주소·저장소·브랜치. */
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
        <span className={css.hidden}>브랜치</span>
        {app.branch}
      </li>
    </ul>
  );
}

interface OverviewProps {
  app: Detail;
  block: DeployBlock | null;
  /** 다시 읽지 못했을 때의 안내. */
  stale: ReactNode;
  /** 이 앱에 보낸 배포 요청을 기다리는 중인지. */
  isSending: boolean;
  onRedeploy: (deploymentId: number) => void;
}

function Overview({ app, block, stale, isSending, onRedeploy }: OverviewProps) {
  const last = app.last_deployment;
  const canRedeploy = block === null && last?.redeployable === true;

  return (
    <div className={css.screen}>
      {stale}
      {app.takedown && <TakenDown reason={app.takedown.reason} />}
      {block && <Blocked block={block} app={app} />}
      {/* 빌드 시간 소진은 초기화되면 풀리므로, 목록처럼 다시 연결은 그대로 권한다. */}
      {app.access.lost && (
        <AccessLost app={app} isBlocked={block !== null && block !== 'exhausted'} />
      )}

      <div className={css.cards}>
        <Serving app={app} />

        <section className={css.card} aria-labelledby="last-deployment">
          <div className={css.head}>
            <h2 id="last-deployment">마지막 배포</h2>
            {last && canRedeploy && (
              <div className={css.menu}>
                <MoreMenu
                  label="마지막 배포 메뉴"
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
          {last ? (
            <>
              <LastDeployment app={app} last={last} />
              <Link to={`/deployments?app=${app.id}`} className={css.history}>
                배포 이력 전체 보기
              </Link>
            </>
          ) : (
            <p className={css.none}>아직 배포한 적이 없습니다.</p>
          )}
        </section>
      </div>
    </div>
  );
}

/** 마지막 배포의 결과와 이유 요약. 빌드 로그와 자세한 안내는 누르면 가는 상세에 있다. */
function LastDeployment({ app, last }: { app: Detail; last: Deployment }) {
  const { id, status, trigger, commit_sha: sha, created_at: createdAt } = last;
  const reason = reasonText(app, last);
  const message = commitSummary(last.commit_message);
  const short = sha.slice(0, 7);
  return (
    <Link to={`/deployments/${id}`} className={css.last}>
      <span className={css.result}>
        <StatusText tone={STATUS[status].tone}>{STATUS[status].label}</StatusText>
        <span className={css.subject}>{message || short || noCommit(status)}</span>
      </span>
      <span className={css.meta}>
        {message && short && <code>{short}</code>}
        {trigger !== 'push' && Object.hasOwn(TRIGGER, trigger) && <span>{TRIGGER[trigger]}</span>}
        <time dateTime={createdAt}>{formatTime(createdAt)}</time>
      </span>
      {reason && <span className={css.why}>{reason.title}</span>}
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

/** 배포가 다른 이유로 막혀 있으면(`isBlocked`) 접근이 끊긴 사실만 알린다. 다시 연결해도 배포되지 않는다. */
function AccessLost({ app, isBlocked }: { app: Detail; isBlocked: boolean }) {
  const { reason, reconnect_url: reconnect } = app.access;
  const why = reason && Object.hasOwn(ACCESS_LOST, reason) ? ACCESS_LOST[reason] : undefined;
  if (isBlocked)
    return <Banner status="warning" title="저장소 연결이 끊겼습니다" description={why} />;
  return (
    <Banner
      status="warning"
      title="저장소 연결이 끊겨 배포가 중지되었습니다"
      description={`${why ?? ''} 다시 연결하면 다음 push부터 배포합니다.`.trim()}
      endContent={reconnect && <Button label="다시 연결" size="sm" href={reconnect} />}
    />
  );
}

/** 배포 버튼 대신 보이는 안내. 일시 중지한 앱은 관리자가 적은 이유를 따로 보인다. */
function Blocked({ block, app }: { block: DeployBlock; app: Detail }) {
  if (block === 'taken_down') return null;
  if (block === 'deleting') return <Banner status="info" title="앱을 삭제하고 있습니다" />;
  if (block === 'revoked') {
    return (
      <Banner
        status="warning"
        title="승인이 취소되어 배포할 수 없습니다"
        description={
          app.serving
            ? '서비스 중인 앱은 계속 응답합니다. 관리자에게 문의해 주세요.'
            : '관리자에게 문의해 주세요.'
        }
      />
    );
  }
  return (
    <Banner
      status="warning"
      title="빌드 시간을 모두 썼습니다"
      description={`${app.usage ? `${formatResetTime(app.usage.reset_at)}에 초기화됩니다. ` : ''}그때까지는 배포할 수 없고, 서비스 중인 앱은 계속 응답합니다.`}
    />
  );
}

/** 주소에서 응답하는 버전. 일시 중지·재개·삭제 중이거나 서비스한 적이 없으면 그 상태를 보인다. */
function Serving({ app }: { app: Detail }) {
  const version = app.state === 'active' && app.service_state !== 'none' && app.serving_version;
  return (
    <section className={css.card} aria-labelledby="serving-version">
      <div className={css.head}>
        <h2 id="serving-version">서비스 중인 버전</h2>
      </div>
      {version ? (
        <>
          {app.service_state === 'checking' && (
            <p>
              <StatusText tone="waiting">서비스 상태를 확인하는 중</StatusText>
            </p>
          )}
          <dl className={css.rows}>
            <div>
              <dt>커밋</dt>
              <dd>
                <Commit app={app} sha={version.commit_sha} message={version.commit_message} />
              </dd>
            </div>
            {version.started_at && <Time label="서비스 시작" at={version.started_at} />}
          </dl>
        </>
      ) : app.state !== 'active' ? (
        <p>
          <AppStatus app={app} />
        </p>
      ) : (
        <p className={css.none}>아직 서비스 중인 버전이 없습니다.</p>
      )}
    </section>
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

function Time({ label, at }: { label: string; at: string }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd>
        <time dateTime={at}>{formatTime(at)}</time>
      </dd>
    </div>
  );
}

function LoadingCards() {
  return (
    <div className={`${css.screen} ${css.loading}`}>
      <p className={css.hidden} role="status">
        불러오는 중
      </p>
      {[0, 1].map((i) => (
        <div key={i} className={css.card}>
          <Skeleton width={120} height={16} index={i} />
          <Skeleton width={240} height={12} index={i} />
          <Skeleton width={180} height={12} index={i} />
        </div>
      ))}
    </div>
  );
}
