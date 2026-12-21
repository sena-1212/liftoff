import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useQuery } from '@tanstack/react-query';
import { lazy, type MouseEvent, type RefObject, Suspense, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import type { App, Deployment, Me, Usage } from '../api';
import { AppExample } from '../components/AppExample';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { BuildUsage } from '../components/BuildUsage';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { StatusText } from '../components/StatusText';
import { formatTime, reasonText, STATUS } from '../deploymentText';
import { usePrefetchSource } from '../githubSource';
import { appsQuery } from '../queries';
import css from './Home.module.css';
import { loadNewApp } from './loaders';

const DeleteAppDialog = lazy(async () => ({
  default: (await import('./DeleteAppDialog')).DeleteAppDialog,
}));

interface HomeProps {
  me: Me;
  titleRef: RefObject<HTMLHeadingElement | null>;
}

/**
 * 승인된 사용자의 첫 화면. 내 앱이 있으면 목록을, 없으면 시작 안내를 보인다.
 * 승인이 취소된 사용자도 같은 화면에서 앱을 보고 삭제할 수 있지만, 앱을 만들 수는 없다.
 */
export function Home({ me, titleRef }: HomeProps) {
  const apps = useQuery(appsQuery);
  const isRevoked = me.status === 'revoked';
  return (
    <AppFrame me={me} title="앱" titleRef={titleRef}>
      <title>앱 | Liftoff</title>
      {isRevoked && (
        <div className={css.revoked}>
          <Banner
            status="warning"
            title="승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다"
            description="서비스 중인 앱은 계속 응답합니다."
          />
        </div>
      )}
      {apps.isRefetchError && (
        <div role="alert" className={css.stale}>
          <ReadFailed
            status="warning"
            title="앱 목록을 새로 읽지 못했습니다"
            description="마지막으로 읽은 내용입니다."
            isLoading={apps.isFetching}
            onRetry={() => apps.refetch()}
          />
        </div>
      )}
      {apps.data && apps.data.apps.length > 0 ? (
        <AppList
          apps={apps.data.apps}
          count={apps.data.count}
          limit={apps.data.limit}
          canCreate={!isRevoked}
          // 삭제한 앱의 카드와 메뉴는 사라지므로, 남는 화면 제목으로 초점을 옮긴다.
          onDeleted={() => titleRef.current?.focus()}
          isRevoked={isRevoked}
          usage={apps.data.usage}
        />
      ) : (
        <>
          {!isRevoked && (
            <p className={css.about}>
              GitHub 저장소를 연결하면 push할 때마다 앱을 배포하고 접속 주소를 만듭니다.
            </p>
          )}
          {/* 앱을 모두 삭제했어도 이번 달에 쓴 시간은 남는다. */}
          {apps.data?.usage && apps.data.usage.used_minutes > 0 && (
            <div className={css.usage}>
              <BuildUsage usage={apps.data.usage} />
            </div>
          )}
          {apps.data ? (
            isRevoked ? (
              <div className={css.start}>
                <p>앱이 없습니다.</p>
              </div>
            ) : (
              <>
                <div className={css.start}>
                  <p>아직 앱이 없습니다.</p>
                  <ImportButton />
                </div>
                <Example login={me.login} />
              </>
            )
          ) : apps.errorUpdatedAt > 0 ? (
            <div role="alert" className={css.failure}>
              <ReadFailed
                status="error"
                title="앱 목록을 불러오지 못했습니다"
                description="잠시 후 다시 시도해 주세요."
                isLoading={apps.isFetching}
                onRetry={() => apps.refetch()}
              />
            </div>
          ) : (
            <LoadingCards />
          )}
        </>
      )}
    </AppFrame>
  );
}

interface ReadFailedProps {
  status: 'error' | 'warning';
  title: string;
  description: string;
  isLoading: boolean;
  onRetry: () => void;
}

function ReadFailed({ status, title, description, isLoading, onRetry }: ReadFailedProps) {
  return (
    <Banner
      status={status}
      title={title}
      description={description}
      endContent={<Button label="다시 시도" size="sm" isLoading={isLoading} onClick={onRetry} />}
    />
  );
}

interface AppListProps {
  apps: App[];
  /** 상한에 드는 앱 수. 목록의 앱 수와 다를 수 있다. */
  count: number;
  limit: number;
  canCreate: boolean;
  /** 승인이 취소된 주인이면 새 배포가 막혀 있다. */
  isRevoked: boolean;
  onDeleted: () => void;
  usage: Usage | undefined;
}

function AppList({ apps, count, limit, canCreate, isRevoked, onDeleted, usage }: AppListProps) {
  const isFull = count >= limit;
  return (
    <>
      <div className={css.toolbar}>
        <p>{isFull ? `앱은 ${limit}개까지 만들 수 있습니다.` : `${count} / ${limit}개 사용 중`}</p>
        <div className={css.tools}>
          {usage && <BuildUsage usage={usage} />}
          {canCreate &&
            (isFull ? (
              <Button label="저장소 가져오기" variant="primary" isDisabled />
            ) : (
              <ImportButton />
            ))}
        </div>
      </div>
      <ul className={css.apps} aria-label="내 앱">
        {apps.map((app) => (
          // 같은 이름으로 다시 만든 앱은 다른 카드다. 열려 있던 삭제창이 새 앱을 가리키지 않게 ID로 구분한다.
          <li key={app.id}>
            <AppCard app={app} isRevoked={isRevoked} onDeleted={onDeleted} />
          </li>
        ))}
      </ul>
    </>
  );
}

/** 가져오기 화면으로 가는 버튼. 누르려는 순간 화면 파일과 GitHub 목록을 미리 읽어, 들어가면 바로 보이게 한다. */
function ImportButton() {
  const prefetch = usePrefetchSource(() => {
    loadNewApp().catch(() => {});
  });
  return (
    <Button label="저장소 가져오기" variant="primary" as={Link} href="/apps/new" {...prefetch} />
  );
}

const ACCESS_LOST: Record<string, string> = {
  installation_deleted: 'GitHub에서 Liftoff 설치가 삭제되었거나 이 저장소가 빠졌습니다.',
  installation_suspended: 'GitHub에서 Liftoff 앱 설치가 정지되었습니다.',
  repository_removed: '저장소가 Liftoff 연결 목록에서 빠졌습니다.',
};

interface AppCardProps {
  app: App;
  isRevoked: boolean;
  onDeleted: () => void;
}

function AppCard({ app, isRevoked, onDeleted }: AppCardProps) {
  const [isDeleting, setDeleting] = useState(false);
  const [wantsDelete, setWantsDelete] = useState(false);
  const last = app.last_deployment;
  // 일시 중지했거나 일시 중지하는 중인 앱은 관리자가 재개해야 삭제할 수 있다. 이미 삭제 중이면 다시 삭제할 수 없다.
  const isTakenDown = app.state === 'taking_down' || app.state === 'down';
  const canDelete = app.state === 'active' || app.state === 'restoring';
  // 승인이 취소됐거나 일시 중지·삭제 중이면 접근을 되찾아도 배포가 시작되지 않는다.
  const isBlocked = isRevoked || isTakenDown || app.state === 'deleting';
  const host = app.url.replace(/^https?:\/\//, '');
  const navigate = useNavigate();
  // 카드의 빈 곳을 눌러도 앱 화면으로 간다. 카드 안의 링크·버튼·대화상자와 글자 선택은 그대로 둔다.
  const openApp = ({ target, currentTarget, metaKey, ctrlKey, shiftKey }: MouseEvent) => {
    if (metaKey || ctrlKey || shiftKey || window.getSelection()?.toString()) return;
    // 메뉴처럼 카드 밖에 그린 것에서 올라온 클릭은 카드를 누른 것이 아니다.
    if (!(target instanceof Element) || !currentTarget.contains(target)) return;
    const control = target.closest('a, button, dialog, [role="menu"], [popover]');
    if (control && currentTarget.contains(control)) return;
    navigate(`/app/${app.name}`);
  };
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: 키보드로는 앱 이름 링크로 간다.
    <article className={css.card} aria-labelledby={`app-${app.name}`} onClick={openApp}>
      <div className={css.head}>
        <span className={css.mark}>
          <Icon name="app" />
        </span>
        <h2 id={`app-${app.name}`}>
          <Link to={`/app/${app.name}`}>{app.name}</Link>
        </h2>
        <AppStatus app={app} />
        {canDelete && (
          <MoreMenu
            label={`${app.name} 메뉴`}
            size="sm"
            items={[
              {
                label: '앱 삭제',
                variant: 'destructive',
                onClick: () => {
                  setWantsDelete(true);
                  setDeleting(true);
                },
              },
            ]}
          />
        )}
      </div>
      {app.takedown && <TakenDown reason={app.takedown.reason} />}
      <dl className={css.rows}>
        <div>
          <dt>
            <Icon name="globe" />
            <span className={css.hidden}>주소</span>
          </dt>
          <dd>
            <TextLink href={app.url} isExternalLink newTabLabel="(새 탭에서 열림)">
              {host}
            </TextLink>
          </dd>
        </div>
        <div>
          <dt>
            <GitHubMark />
            <span className={css.hidden}>저장소</span>
          </dt>
          <dd className={css.source}>
            <TextLink href={app.repository.html_url} isExternalLink newTabLabel="(새 탭에서 열림)">
              {app.repository.full_name}
            </TextLink>
            <span className={css.branch}>
              <Icon name="branch" />
              <span className={css.hidden}>브랜치</span>
              <span className={css.branchName}>{app.branch}</span>
            </span>
          </dd>
        </div>
      </dl>
      {app.access.lost && <AccessLost app={app} isBlocked={isBlocked} />}
      {isTakenDown && <p className={css.cannotDelete}>관리자가 재개해야 삭제할 수 있습니다.</p>}
      {last ? (
        <LastDeployment app={app} last={last} />
      ) : (
        <div className={css.deploy}>
          <span className={css.label}>마지막 배포</span>
          <span className={css.result}>없음</span>
        </div>
      )}
      {wantsDelete && (
        // 삭제는 드물어서 대화상자 코드는 처음 열 때 받는다. 한 번 열면 닫는 동안에도 그대로 둔다.
        <Suspense fallback={null}>
          <DeleteAppDialog
            app={app}
            isOpen={isDeleting}
            onOpenChange={setDeleting}
            onDeleted={onDeleted}
          />
        </Suspense>
      )}
    </article>
  );
}

/** 카드의 마지막 배포 요약. 누르면 그 배포의 상세로 간다. */
function LastDeployment({ app, last }: { app: App; last: Deployment }) {
  const { label, tone } = STATUS[last.status];
  const reason = reasonText(app, last);
  return (
    <Link to={`/deployments/${last.id}`} className={css.deploy}>
      <span className={css.label}>마지막 배포</span>
      <span className={css.result}>
        <StatusText tone={tone}>{label}</StatusText>
        {last.commit_sha && <code title={last.commit_sha}>{last.commit_sha.slice(0, 7)}</code>}
        <time dateTime={last.created_at}>{formatTime(last.created_at)}</time>
      </span>
      {reason && <span className={css.why}>{reason.title}</span>}
    </Link>
  );
}

export function TakenDown({ reason }: { reason: string }) {
  return (
    <Banner
      status="warning"
      title="관리자가 이 앱을 일시 중지했습니다"
      description={<span className={css.reason}>{reason}</span>}
    />
  );
}

/** 배포가 다른 이유로 막혀 있으면(`isBlocked`) 접근이 끊긴 사실만 알린다. 다시 연결해도 배포되지 않는다. */
export function AccessLost({ app, isBlocked }: { app: App; isBlocked: boolean }) {
  const { reason, reconnect_url: reconnect } = app.access;
  if (reason === 'private_repository') {
    return (
      <Banner
        status="warning"
        title="비공개 저장소는 배포할 수 없습니다"
        description={isBlocked ? undefined : '저장소를 공개로 바꾸면 다음 push부터 배포합니다.'}
      />
    );
  }
  const why = reason && Object.hasOwn(ACCESS_LOST, reason) ? ACCESS_LOST[reason] : undefined;
  if (isBlocked)
    return <Banner status="warning" title="저장소에 접근할 수 없습니다" description={why} />;
  return (
    <Banner
      status="warning"
      title="저장소에 접근할 수 없어 배포가 중지되었습니다"
      description={`${why ?? ''} 다시 연결하면 다음 push부터 배포합니다.`.trim()}
      endContent={reconnect && <Button label="다시 연결" size="sm" href={reconnect} />}
    />
  );
}

function LoadingCards() {
  return (
    <div className={`${css.apps} ${css.loading}`}>
      <p className={css.hidden} role="status">
        불러오는 중
      </p>
      {[0, 1].map((i) => (
        <div key={i} className={css.card}>
          <Skeleton width={120} height={16} index={i} />
          <Skeleton width={200} height={12} index={i} />
          <Skeleton width={160} height={12} index={i} />
        </div>
      ))}
    </div>
  );
}

// 실제 앱으로 오해하지 않게, 스크린 리더에도 그림 전체가 예시라고 먼저 알린다.
function Example({ login }: { login: string }) {
  return (
    <figure className={css.example} aria-labelledby="example">
      <figcaption id="example">
        <strong>예시</strong> 앱을 만들면 이렇게 표시됩니다.
      </figcaption>
      <AppExample owner={login} />
    </figure>
  );
}
