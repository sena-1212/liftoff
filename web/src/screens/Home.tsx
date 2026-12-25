import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { useMediaQuery } from '@astryxdesign/core/hooks';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { MoreMenu } from '@astryxdesign/core/MoreMenu';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { type UseQueryResult, useQuery } from '@tanstack/react-query';
import { lazy, type MouseEvent, type ReactNode, type RefObject, Suspense, useState } from 'react';
import { Link, useNavigate } from 'react-router';
import type { App, Apps, Deployment, Me, Usage } from '../api';
import { Ago } from '../components/Ago';
import { AppExample } from '../components/AppExample';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { BuildUsage } from '../components/BuildUsage';
import { EmptyState } from '../components/EmptyState';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { DeploymentStatus } from '../components/StatusText';
import { formatDay, reasonText } from '../deploymentText';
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

/** 승인된 사용자와 승인이 취소된 사용자의 첫 화면. 취소된 사용자는 앱을 만들 수 없다. */
export function Home({ me, titleRef }: HomeProps) {
  const apps = useQuery(appsQuery);
  const isRevoked = me.status === 'revoked';
  const isPhone = useMediaQuery('(max-width: 767px)');
  const usage = apps.data && apps.data.apps.length > 0 ? apps.data.usage : undefined;
  return (
    <AppFrame
      me={me}
      title="앱"
      titleRef={titleRef}
      // 읽은 뒤에 자리를 더하면 제목이 새로 그려져 초점을 잃으므로 처음부터 둔다.
      beside={
        isPhone && (
          <div className={css.beside}>{usage && <BuildUsage usage={usage} hasReset={false} />}</div>
        )
      }
    >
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
          <Banner
            status="warning"
            title="앱 목록을 새로 불러오지 못했습니다"
            description="이전에 불러온 내용입니다."
            endContent={<Retry apps={apps} />}
          />
        </div>
      )}
      {apps.data && apps.data.apps.length > 0 ? (
        <AppList
          apps={apps.data.apps}
          count={apps.data.count}
          limit={apps.data.limit}
          canCreate={!isRevoked}
          // 삭제한 앱의 카드가 사라지므로 화면 제목으로 초점을 옮긴다.
          onDeleted={() => titleRef.current?.focus()}
          isRevoked={isRevoked}
          usage={usage}
          isPhone={isPhone}
        />
      ) : (
        <>
          {apps.data && !isRevoked && (
            <p className={css.about}>
              GitHub 저장소를 연결하면 push할 때마다 앱을 배포하고 접속 주소를 만듭니다.
            </p>
          )}
          {/* 앱을 모두 삭제했어도 쓴 시간은 남는다. */}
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
              <EmptyState title="앱 목록을 불러오지 못했습니다" action={<Retry apps={apps} />} />
            </div>
          ) : (
            <LoadingCards />
          )}
        </>
      )}
    </AppFrame>
  );
}

// 늘 읽으면 화면이 더 그려져 목록을 한 번 더 요청하므로, 버튼이 보일 때만 읽는다.
function Retry({ apps }: { apps: UseQueryResult<Apps> }) {
  return (
    <Button
      label="다시 시도"
      size="sm"
      isLoading={apps.isFetching}
      onClick={() => apps.refetch()}
    />
  );
}

interface AppListProps {
  apps: App[];
  /** 상한에 드는 앱 수. 목록의 앱 수와 다를 수 있다. */
  count: number;
  limit: number;
  canCreate: boolean;
  isRevoked: boolean;
  onDeleted: () => void;
  usage: Usage | undefined;
  /** 휴대폰에서는 쓴 빌드 시간을 제목 옆에 따로 둔다. */
  isPhone: boolean;
}

function AppList(props: AppListProps) {
  const { apps, count, limit, canCreate, isRevoked, onDeleted, usage, isPhone } = props;
  const isFull = count >= limit;
  return (
    <>
      <div className={css.toolbar}>
        <p>{isFull ? `앱은 ${limit}개까지 만들 수 있습니다.` : `${count} / ${limit}개 사용 중`}</p>
        {isPhone && usage && (
          <p className={css.reset}>
            <VisuallyHidden>빌드 시간 </VisuallyHidden>
            {formatDay(usage.reset_at)} 초기화
          </p>
        )}
        <div className={css.tools}>
          {!isPhone && usage && <BuildUsage usage={usage} />}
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
          // 열려 있던 삭제창이 같은 이름의 새 앱을 가리키지 않게 한다.
          <li key={app.id}>
            <AppCard app={app} isRevoked={isRevoked} onDeleted={onDeleted} />
          </li>
        ))}
      </ul>
    </>
  );
}

/** 누르려는 순간 화면 파일과 GitHub 목록을 미리 읽는다. */
function ImportButton() {
  const prefetch = usePrefetchSource(() => {
    loadNewApp().catch(() => {});
  });
  return (
    <Button label="저장소 가져오기" variant="primary" as={Link} href="/apps/new" {...prefetch} />
  );
}

interface AppCardProps {
  app: App;
  isRevoked: boolean;
  onDeleted: () => void;
}

function AppCard({ app, isRevoked, onDeleted }: AppCardProps) {
  const [isDeleting, setDeleting] = useState(false);
  const [wantsDelete, setWantsDelete] = useState(false);
  const last = app.last_deployment;
  // 일시 중지한 앱은 관리자가 재개해야 삭제할 수 있다.
  const isTakenDown = app.state === 'taking_down' || app.state === 'down';
  const canDelete = app.state === 'active' || app.state === 'restoring';
  // 승인이 취소됐거나 삭제 중이면 접근을 되찾아도 배포가 시작되지 않는다.
  const isBlocked = isRevoked || app.state === 'deleting';
  const host = app.url.replace(/^https?:\/\//, '');
  const navigate = useNavigate();
  // 카드 안의 링크·버튼과 글자 선택은 그대로 둔다.
  const openApp = ({ target, currentTarget, metaKey, ctrlKey, shiftKey }: MouseEvent) => {
    if (metaKey || ctrlKey || shiftKey || window.getSelection()?.toString()) return;
    // 메뉴처럼 카드 밖에 그린 것의 클릭도 올라온다.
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
      <dl className={css.rows}>
        <div>
          <dt>
            <Icon name="globe" />
            <VisuallyHidden>주소</VisuallyHidden>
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
            <VisuallyHidden>저장소</VisuallyHidden>
          </dt>
          <dd className={css.source}>
            <TextLink href={app.repository.html_url} isExternalLink newTabLabel="(새 탭에서 열림)">
              {app.repository.full_name}
            </TextLink>
            <span className={css.branch}>
              <Icon name="branch" />
              <VisuallyHidden>브랜치</VisuallyHidden>
              <span className={css.branchName}>{app.branch}</span>
            </span>
          </dd>
        </div>
      </dl>
      {isTakenDown || app.takedown ? (
        <Notice title="관리자가 일시 중지했습니다">
          {app.takedown && <p className={css.reason}>{app.takedown.reason}</p>}
          {isTakenDown && <p>관리자가 재개해야 삭제할 수 있습니다.</p>}
        </Notice>
      ) : (
        app.access.lost && (
          <Notice
            title={
              isBlocked ? '저장소 연결이 끊겼습니다' : '저장소 연결이 끊겨 배포가 중지되었습니다'
            }
            action={
              !isBlocked &&
              app.access.reconnect_url && (
                <TextLink href={app.access.reconnect_url}>다시 연결</TextLink>
              )
            }
          />
        )
      )}
      {last ? (
        <LastDeployment app={app} last={last} />
      ) : (
        <div className={css.deploy}>
          <span className={css.label}>마지막 배포</span>
          <span className={css.result}>없음</span>
        </div>
      )}
      {wantsDelete && (
        // 대화상자 코드는 처음 열 때 받는다.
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

interface NoticeProps {
  title: string;
  action?: ReactNode;
  children?: ReactNode;
}

function Notice({ title, action, children }: NoticeProps) {
  return (
    <div className={css.notice}>
      <Icon name="warning" />
      <div className={css.noticeHead}>
        <p>{title}</p>
        {action}
      </div>
      {children && <div className={css.noticeBody}>{children}</div>}
    </div>
  );
}

function LastDeployment({ app, last }: { app: App; last: Deployment }) {
  const reason = reasonText(app, last)?.title;
  return (
    <Link to={`/deployments/${last.id}`} className={css.deploy}>
      <span className={css.label}>마지막 배포</span>
      <span className={css.result}>
        <DeploymentStatus status={last.status} />
        {last.commit_sha && <code title={last.commit_sha}>{last.commit_sha.slice(0, 7)}</code>}
        {reason && (
          <span className={css.why} title={reason}>
            {reason}
          </span>
        )}
        <Ago at={last.created_at} />
      </span>
    </Link>
  );
}

function LoadingCards() {
  return (
    <div className={`${css.apps} ${css.loading}`}>
      <VisuallyHidden as="p" role="status">
        불러오는 중
      </VisuallyHidden>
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

// 스크린 리더에도 예시라고 먼저 알린다.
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
