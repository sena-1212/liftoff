import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { BreadcrumbItem, Breadcrumbs } from '@astryxdesign/core/Breadcrumbs';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useQuery } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import type { AppDetail, DeploymentDetail as Detail, Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { DeploymentLog } from '../components/DeploymentLog';
import { DeploymentReason } from '../components/DeploymentReason';
import { DeploymentStages } from '../components/DeploymentStages';
import { EmptyState } from '../components/EmptyState';
import { Icon } from '../components/Icon';
import { StatusText } from '../components/StatusText';
import {
  commitSummary,
  deployBlock,
  elapsed,
  formatTime,
  noCommit,
  reasonText,
  STATUS,
  TRIGGER,
} from '../deploymentText';
import { appDetailQuery, useDeploy } from './appDetailQueries';
import css from './DeploymentDetail.module.css';
import { SignedIn } from './Deployments';
import { deploymentQuery } from './deploymentsQueries';

/** `/deployments/:id`. */
export function DeploymentDetail() {
  const { id = '' } = useParams();
  return <SignedIn>{(me) => <Screen key={`${me.login}/${id}`} me={me} id={id} />}</SignedIn>;
}

function Screen({ me, id }: { me: Me; id: string }) {
  const deployment = useQuery(deploymentQuery(/^[1-9]\d*$/.test(id) ? Number(id) : null));
  // 다시 배포할 수 있는지와 이유의 안내는 앱 화면과 같은 값으로 정한다.
  const name = deployment.data?.app.name;
  const app = useQuery({ ...appDetailQuery(name ?? ''), enabled: name !== undefined });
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

  // 이름이 같은 앱을 다시 만들었으면 그 앱의 배포가 아니다.
  const isMissing =
    deployment.data === null ||
    app.data === null ||
    (app.data && deployment.data && app.data.id !== deployment.data.app.id);
  if (!isMissing && deployment.data && app.data) {
    return (
      <Overview
        me={me}
        deployment={deployment.data}
        app={app.data}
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
        <div className={`${css.facts} ${css.loading}`}>
          <p className={css.hidden} role="status">
            불러오는 중
          </p>
          <Skeleton width={160} height={14} />
          <Skeleton width={220} height={14} index={1} />
        </div>
      )}
    </AppFrame>
  );
}

interface OverviewProps {
  me: Me;
  deployment: Detail;
  app: AppDetail;
  /** 다시 읽지 못했을 때의 다시 시도 버튼. */
  stale: false | ReactNode;
}

function Overview({ me, deployment, app, stale }: OverviewProps) {
  const deploy = useDeploy();
  const navigate = useNavigate();
  const { status, trigger, commit_sha: sha, started_at: startedAt } = deployment;
  // 두 조회의 시점이 엇갈릴 수 있어, 앱 조회에서도 마지막 배포일 때만 마지막으로 본다. 서버의 다시 배포
  // API는 끝난 배포면 마지막이 아니어도 받으므로 여기서 막는다.
  const latest = deployment.latest && app.last_deployment?.id === deployment.id;
  // 배포를 새로 시작하는 동작은 마지막 배포에만 있다.
  const block = latest ? deployBlock(app, me, app.usage) : null;
  const canRedeploy = latest && block === null && deployment.redeployable;
  const serving = app.state === 'active' && app.serving ? deployment.serving_version : null;
  const version = serving?.commit_sha.slice(0, 7);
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
          <StatusText tone={STATUS[status].tone}>{STATUS[status].label}</StatusText>
          {deployment.serving && <Badge variant="green" label="서비스 중" />}
        </span>
      }
      aside={
        canRedeploy && (
          <Button
            label="다시 배포"
            isLoading={deploy.isPending}
            onClick={() =>
              deploy.mutate(
                { type: 'redeploy', app, deploymentId: deployment.id },
                // 방금 요청한 배포를 이어서 지켜보게 한다.
                { onSuccess: (next) => next && navigate(`/deployments/${next}`) },
              )
            }
          />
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
              <span className={css.mark}>
                <Icon name="app" />
              </span>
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
                <span className={css.hidden}>브랜치</span>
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
          {took && (
            <div>
              <dt>소요 시간</dt>
              <dd>{took}</dd>
            </div>
          )}
        </dl>
        {deployment.stages && deployment.logs ? (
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
