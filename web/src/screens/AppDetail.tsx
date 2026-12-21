import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useQuery } from '@tanstack/react-query';
import { Link, Navigate, useParams } from 'react-router';
import type { AppDetail as Detail, Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { BuildUsage } from '../components/BuildUsage';
import { DeploymentReason } from '../components/DeploymentReason';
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
  reasonText,
  STATUS,
  TRIGGER,
} from '../deploymentText';
import { meQuery } from '../queries';
import css from './AppDetail.module.css';
import { appDetailQuery, useDeploy } from './appDetailQueries';
import { AccessLost, TakenDown } from './Home';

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
  const retry = (
    <Button label="다시 시도" size="sm" isLoading={app.isFetching} onClick={() => app.refetch()} />
  );
  return (
    <AppFrame me={me} title={name}>
      <title>{`${name} | Liftoff`}</title>
      {app.isRefetchError && (
        <div role="alert" className={css.stale}>
          <Banner
            status="warning"
            title="앱 상태를 새로 읽지 못했습니다"
            description="마지막으로 읽은 내용입니다."
            endContent={retry}
          />
        </div>
      )}
      {app.data ? (
        // 같은 이름으로 다시 만든 앱에는 앞 앱에 보낸 요청의 상태를 남기지 않는다.
        <Overview key={app.data.id} app={app.data} me={me} />
      ) : app.data === null ? (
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
    </AppFrame>
  );
}

function Overview({ app, me }: { app: Detail; me: Me }) {
  const deploy = useDeploy();
  const block = deployBlock(app, me, app.usage);
  const last = app.last_deployment;
  const canDeployLatest = block === null && app.deploy_latest_enabled;
  const canRedeploy = block === null && last?.redeployable === true;
  const isSending = deploy.isPending;
  const reason =
    last && reasonText(app, last, { block, canDeployLatest, canRedeploy, usage: app.usage });

  return (
    <div className={css.screen}>
      <div className={css.summary}>
        <AppStatus app={app} />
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
        {canDeployLatest && (
          <div className={css.deploy}>
            <Button
              label="최신 커밋 배포"
              variant="primary"
              isLoading={isSending && deploy.variables?.type === 'latest'}
              isDisabled={isSending}
              onClick={() => deploy.mutate({ type: 'latest', app })}
            />
          </div>
        )}
      </div>

      {app.takedown && <TakenDown reason={app.takedown.reason} />}
      {block && <Blocked block={block} app={app} />}
      {/* 빌드 시간 소진은 다음 달에 풀리므로, 목록처럼 다시 연결은 그대로 권한다. */}
      {app.access.lost && (
        <AccessLost app={app} isBlocked={block !== null && block !== 'exhausted'} />
      )}

      <Serving app={app} />

      <section className={css.card} aria-labelledby="last-deployment">
        <div className={css.head}>
          <h2 id="last-deployment">마지막 배포</h2>
          {last && canRedeploy && (
            <MoreMenu
              label="마지막 배포 메뉴"
              size="sm"
              alignment="end"
              items={[
                {
                  label: '다시 배포',
                  isDisabled: isSending,
                  onClick: () => deploy.mutate({ type: 'redeploy', app, deploymentId: last.id }),
                },
              ]}
            />
          )}
        </div>
        {last ? (
          <>
            <dl className={css.rows}>
              <div>
                <dt>상태</dt>
                <dd>
                  <StatusText tone={STATUS[last.status].tone}>
                    {STATUS[last.status].label}
                  </StatusText>
                </dd>
              </div>
              {Object.hasOwn(TRIGGER, last.trigger) && (
                <div>
                  <dt>시작 방식</dt>
                  <dd>{TRIGGER[last.trigger]}</dd>
                </div>
              )}
              <div>
                <dt>커밋</dt>
                <dd>
                  {last.commit_sha ? (
                    <Commit app={app} sha={last.commit_sha} message={last.commit_message} />
                  ) : // 끝난 배포는 커밋이 더 정해지지 않는다.
                  ['queued', 'running', 'verifying'].includes(last.status) ? (
                    '커밋 정하는 중'
                  ) : (
                    '없음'
                  )}
                </dd>
              </div>
              {last.started_at ? (
                <Time label="시작" at={last.started_at} />
              ) : (
                <Time label="요청" at={last.created_at} />
              )}
              {last.finished_at && <Time label="종료" at={last.finished_at} />}
            </dl>
            {reason && <DeploymentReason status={last.status} reason={reason} />}
          </>
        ) : (
          <p className={css.none}>아직 배포한 적이 없습니다.</p>
        )}
      </section>

      {app.usage && <BuildUsage usage={app.usage} />}
    </div>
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
      title="이번 달 빌드 시간을 모두 썼습니다"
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
