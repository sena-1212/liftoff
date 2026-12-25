import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { BreadcrumbItem, Breadcrumbs } from '@astryxdesign/core/Breadcrumbs';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import type { AppDetail, DeploymentDetail as Detail, Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { DeploymentLog } from '../components/DeploymentLog';
import { DeploymentReason } from '../components/DeploymentReason';
import { Elapsed } from '../components/Elapsed';
import { EmptyState } from '../components/EmptyState';
import { Icon } from '../components/Icon';
import { SignedIn } from '../components/SignedIn';
import { DeploymentStatus } from '../components/StatusText';
import {
  commitSummary,
  deployBlock,
  elapsed,
  formatTime,
  noCommit,
  reasonText,
  runningSince,
  TRIGGER,
} from '../deploymentText';
import { appDetailQuery, useDeploy } from './appDetailQueries';
import css from './DeploymentDetail.module.css';
import { DeploymentStages } from './DeploymentStages';
import { deploymentQuery } from './deploymentsQueries';

/** `/deployments/:id`. */
export function DeploymentDetail() {
  const { id = '' } = useParams();
  return (
    <SignedIn allow="owner">
      {(me) => <Screen key={`${me.login}/${id}`} me={me} id={id} />}
    </SignedIn>
  );
}

function Screen({ me, id }: { me: Me; id: string }) {
  const client = useQueryClient();
  const deployment = useQuery(deploymentQuery(client, /^[1-9]\d*$/.test(id) ? Number(id) : null));
  const name = deployment.data?.app.name;
  const app = useQuery({ ...appDetailQuery(client, name ?? ''), enabled: name !== undefined });
  const isFetching = deployment.isFetching || app.isFetching;
  const retry = (
    <Button
      label="다시 시도"
      size="sm"
      isLoading={isFetching}
      onClick={() => {
        deployment.refetch();
        if (name !== undefined) app.refetch();
      }}
    />
  );

  // 목록에서 읽은 값을 먼저 보이고 있고, 단계와 로그는 아직 읽는 중이다.
  const isPartial = deployment.isPlaceholderData || app.isPlaceholderData;
  // 이름이 같은 앱을 다시 만들었으면 그 앱의 배포가 아니다.
  const isMatched = app.data?.id === deployment.data?.app.id;
  const isMissing =
    deployment.data === null ||
    app.data === null ||
    (app.data && deployment.data && !isMatched && !isPartial);
  if (deployment.data && app.data && isMatched) {
    return (
      <Overview
        me={me}
        deployment={deployment.data}
        app={app.data}
        isPartial={isPartial}
        stale={(deployment.isRefetchError || app.isRefetchError) && retry}
      />
    );
  }
  const failed = deployment.errorUpdatedAt > 0 || app.errorUpdatedAt > 0;
  return (
    <AppFrame me={me} title="배포">
      <title>배포 | Liftoff</title>
      {isMissing ? (
        <div className={css.notice}>
          <EmptyState
            title="배포를 찾을 수 없습니다"
            action={<Button label="배포 이력으로" as={Link} href="/deployments" />}
          />
        </div>
      ) : failed ? (
        <div role="alert" className={css.notice}>
          <EmptyState title="배포를 불러오지 못했습니다" action={retry} />
        </div>
      ) : (
        <div className={`${css.screen} ${css.loading}`}>
          <div className={css.facts}>
            {[0, 1, 2, 3].map((i) => (
              <div key={i} className={css.fact}>
                <Skeleton width={48} height={12} index={i} />
                <Skeleton width="70%" height={14} index={i} />
              </div>
            ))}
          </div>
          <LoadingStages />
        </div>
      )}
    </AppFrame>
  );
}

/** 단계가 놓일 자리. */
function LoadingStages() {
  return (
    <div className={css.stages}>
      <VisuallyHidden as="p" role="status">
        불러오는 중
      </VisuallyHidden>
      <Skeleton width={64} height={16} />
      <div className={css.rows}>
        {[0, 1, 2].map((i) => (
          <div key={i}>
            <Skeleton width={88} height={14} index={i} />
            <Skeleton width={64} height={14} index={i} />
          </div>
        ))}
      </div>
    </div>
  );
}

interface OverviewProps {
  me: Me;
  deployment: Detail;
  app: AppDetail;
  isPartial: boolean;
  stale: false | ReactNode;
}

function Overview({ me, deployment, app, isPartial, stale }: OverviewProps) {
  const deploy = useDeploy();
  const navigate = useNavigate();
  const { status, trigger, commit_sha: sha, started_at: startedAt } = deployment;
  // 두 조회의 시점이 엇갈릴 수 있어 둘 다 마지막 배포일 때만 마지막으로 본다.
  // 서버는 마지막이 아니어도 다시 배포를 받으므로 여기서 막는다.
  // 읽는 동안에는 버튼 자리를 정하는 데만 쓰고, 누를 수는 없게 한다.
  const latest = (deployment.latest || isPartial) && app.last_deployment?.id === deployment.id;
  const block = latest ? deployBlock(app, me, app.usage) : null;
  const canRedeploy = latest && block === null && deployment.redeployable;
  const serving = app.state === 'active' && app.serving ? deployment.serving_version : null;
  const version = serving?.commit_sha.slice(0, 7);
  // 앱 정보와 배포 정보를 모두 읽었고 둘 다 그렇다고 할 때만 앱을 열게 한다.
  const isServing = !isPartial && serving !== null && deployment.serving;
  const reason = reasonText(app, deployment, {
    block,
    canDeployLatest: latest && block === null && app.deploy_latest_enabled,
    canRedeploy,
    usage: app.usage,
    serving:
      version &&
      (latest
        ? `이전 버전(${version})은 계속 서비스 중입니다.`
        : `지금은 ${version} 버전이 서비스 중입니다.`),
  });
  const subject = commitSummary(deployment.commit_message) || sha.slice(0, 7) || noCommit(status);
  const took = elapsed(deployment);
  const since = runningSince(deployment);
  const at = startedAt || deployment.created_at;

  return (
    <AppFrame
      me={me}
      title={subject}
      above={
        <div className={css.path}>
          <Breadcrumbs variant="supporting" label="경로">
            <BreadcrumbItem as={Link} href="/deployments">
              배포 이력
            </BreadcrumbItem>
            <BreadcrumbItem isCurrent>{app.name}</BreadcrumbItem>
          </Breadcrumbs>
        </div>
      }
      beside={
        <span className={css.state}>
          <DeploymentStatus status={status} />
          {deployment.serving && <Badge variant="green" label="서비스 중" />}
        </span>
      }
      aside={
        (canRedeploy || isServing) && (
          <div className={css.actions}>
            {canRedeploy && (
              <Button
                label="다시 배포"
                isLoading={deploy.isPending}
                isDisabled={isPartial}
                onClick={() =>
                  deploy.mutate(
                    { type: 'redeploy', app, deploymentId: deployment.id },
                    { onSuccess: (next) => next && navigate(`/deployments/${next}`) },
                  )
                }
              />
            )}
            {isServing && (
              <Button
                label="앱 열기"
                aria-label="앱 열기 (새 탭에서 열림)"
                variant="primary"
                href={app.url}
                target="_blank"
                rel="noreferrer"
              />
            )}
          </div>
        )
      }
    >
      <title>{`${subject} | Liftoff`}</title>
      <div className={css.screen}>
        {stale && (
          <div role="alert">
            <Banner
              status="warning"
              title="배포 상태를 새로 불러오지 못했습니다"
              description="이전에 불러온 내용입니다."
              endContent={stale}
            />
          </div>
        )}
        <dl className={css.facts}>
          <div>
            <dt>앱</dt>
            <dd className={css.app}>
              <Link to={`/app/${app.name}`}>{app.name}</Link>
            </dd>
          </div>
          <div>
            <dt>커밋</dt>
            <dd className={css.commit}>
              {sha ? (
                <TextLink
                  href={`${deployment.app.repository_url}/commit/${sha}`}
                  isExternalLink
                  newTabLabel="(새 탭에서 열림)"
                >
                  <code>{sha.slice(0, 7)}</code>
                </TextLink>
              ) : (
                <span>{noCommit(status)}</span>
              )}
              <span className={css.branch}>
                <Icon name="branch" />
                <VisuallyHidden>브랜치</VisuallyHidden>
                {deployment.app.branch}
              </span>
            </dd>
          </div>
          {Object.hasOwn(TRIGGER, trigger) && (
            <div>
              <dt>시작 방식</dt>
              <dd>{TRIGGER[trigger]}</dd>
            </div>
          )}
          <div>
            <dt>{startedAt ? '시작 시각' : '요청 시각'}</dt>
            <dd>
              <time dateTime={at}>{formatTime(at)}</time>
            </dd>
          </div>
          {(took || since) && (
            <div aria-hidden={since ? true : undefined}>
              <dt>소요 시간</dt>
              <dd className={css.took}>{since ? <Elapsed since={since} /> : took}</dd>
            </div>
          )}
        </dl>
        {isPartial && !deployment.stages ? (
          <LoadingStages />
        ) : deployment.stages && deployment.logs ? (
          <DeploymentStages
            deployment={deployment}
            stages={deployment.stages}
            logs={deployment.logs}
            reason={reason}
          />
        ) : (
          <>
            {reason && <DeploymentReason status={status} reason={reason} />}
            {reason?.output && <DeploymentLog output={reason.output} />}
          </>
        )}
      </div>
    </AppFrame>
  );
}
