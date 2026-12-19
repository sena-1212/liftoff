import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useQuery } from '@tanstack/react-query';
import type { Ref } from 'react';
import { Link } from 'react-router';
import type { App, DeploymentStatus, Me } from '../api';
import { AppExample } from '../components/AppExample';
import { AppFrame } from '../components/AppFrame';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { StatusText } from '../components/StatusText';
import { usePrefetchSource } from '../githubSource';
import { appsQuery } from '../queries';
import css from './Home.module.css';
import { loadNewApp } from './loaders';

interface HomeProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

/** 승인된 사용자의 첫 화면. 내 앱이 있으면 목록을, 없으면 시작 안내를 보인다. */
export function Home({ me, titleRef }: HomeProps) {
  const apps = useQuery(appsQuery);
  return (
    <AppFrame me={me} title="앱" titleRef={titleRef}>
      <title>앱 | Liftoff</title>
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
        <AppList apps={apps.data.apps} count={apps.data.count} limit={apps.data.limit} />
      ) : (
        <>
          <p className={css.about}>
            GitHub 저장소를 연결하면 push할 때마다 앱을 배포하고 접속 주소를 만듭니다.
          </p>
          {apps.data ? (
            <>
              <div className={css.start}>
                <p>아직 앱이 없습니다.</p>
                <ImportButton />
              </div>
              <Example login={me.login} />
            </>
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
  count: number;
  limit: number;
}

function AppList({ apps, count, limit }: AppListProps) {
  const isFull = count >= limit;
  return (
    <>
      <div className={css.toolbar}>
        <p>{isFull ? `앱은 ${limit}개까지 만들 수 있습니다.` : `${count} / ${limit}개 사용 중`}</p>
        {isFull ? (
          <Button label="저장소 가져오기" variant="primary" isDisabled />
        ) : (
          <ImportButton />
        )}
      </div>
      <ul className={css.apps} aria-label="내 앱">
        {apps.map((app) => (
          <li key={app.name}>
            <AppCard app={app} />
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

const DEPLOYMENT: Record<
  DeploymentStatus,
  { label: string; tone: 'ok' | 'waiting' | 'off' | 'error' }
> = {
  queued: { label: '대기 중', tone: 'waiting' },
  running: { label: '배포 중', tone: 'waiting' },
  verifying: { label: '배포 중', tone: 'waiting' },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  skipped: { label: '변경 없음', tone: 'off' },
  canceled: { label: '취소됨', tone: 'off' },
};

const ACCESS_LOST: Record<string, string> = {
  installation_deleted: 'GitHub에서 Liftoff 설치가 삭제되었거나 이 저장소가 빠졌습니다.',
  installation_suspended: 'GitHub에서 Liftoff가 일시 중지되었습니다.',
  repository_removed: '저장소가 Liftoff 연결 목록에서 빠졌습니다.',
};

const when = new Intl.DateTimeFormat('ko-KR', {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
});

function AppCard({ app }: { app: App }) {
  const last = app.last_deployment;
  const deployment = last && DEPLOYMENT[last.status];
  const host = app.url.replace(/^https?:\/\//, '');
  return (
    <article className={css.card} aria-labelledby={`app-${app.name}`}>
      <div className={css.head}>
        <span className={css.mark}>
          <Icon name="app" />
        </span>
        <h2 id={`app-${app.name}`}>{app.name}</h2>
        <StatusText tone={app.serving ? 'ok' : 'off'}>
          {app.serving ? '서비스 중' : '서비스 전'}
        </StatusText>
      </div>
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
      {app.access.lost && <AccessLost app={app} />}
      <div className={css.deploy}>
        <span className={css.label}>마지막 배포</span>
        {last && deployment ? (
          <span className={css.result}>
            <StatusText tone={deployment.tone}>{deployment.label}</StatusText>
            <code title={last.commit_sha}>{last.commit_sha.slice(0, 7)}</code>
            <time dateTime={last.created_at}>{when.format(new Date(last.created_at))}</time>
          </span>
        ) : (
          <span className={css.result}>없음</span>
        )}
      </div>
    </article>
  );
}

function AccessLost({ app }: { app: App }) {
  const { reason, reconnect_url: reconnect } = app.access;
  if (reason === 'private_repository') {
    return (
      <Banner
        status="warning"
        title="비공개 저장소는 배포할 수 없습니다"
        description="저장소를 공개로 바꾸면 다음 push부터 배포합니다."
      />
    );
  }
  const why = reason && Object.hasOwn(ACCESS_LOST, reason) ? ACCESS_LOST[reason] : undefined;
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
