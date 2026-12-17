import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Spinner } from '@astryxdesign/core/Spinner';
import { useQuery } from '@tanstack/react-query';
import { type MouseEvent, useEffect, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { LOGIN_URL } from '../api';
import { EntryPage, Tile } from '../components/EntryPage';
import { GitHubMark } from '../components/GitHubMark';
import { Loading } from '../components/Loading';
import { Logo } from '../components/Logo';
import { Problem } from '../components/Problem';
import { SiteHeader } from '../components/SiteHeader';
import { meQuery } from '../queries';
import css from './Login.module.css';

const ERRORS: Record<string, { title: string; body: string }> = {
  cancelled: {
    title: 'GitHub 로그인을 취소했습니다',
    body: '다시 로그인해 주세요.',
  },
  expired: {
    title: '로그인을 완료하지 못했습니다',
    body: '시간이 초과되었거나 다른 탭에서 로그인을 시작했습니다. 다시 로그인해 주세요.',
  },
  github: {
    title: 'GitHub에 연결할 수 없습니다',
    body: '잠시 후 다시 시도해 주세요.',
  },
};
// 서버 쪽 문제(server)와 모르는 값.
const OTHER_ERROR = {
  title: '로그인하지 못했습니다',
  body: '잠시 후 다시 시도해 주세요.',
};

/** `/login`. 로그인했으면 `/`로 보낸다. */
export function Login() {
  const me = useQuery(meQuery);

  if (me.data) return <Navigate to="/" replace />;
  if (me.data === null) return <LoginForm />;
  // 다시 확인하는 동안에는 isError가 풀리므로, 실패한 적이 있는지로 본다.
  if (me.errorUpdatedAt === 0) return <Loading />;
  return (
    <Problem
      title="Liftoff에 연결할 수 없습니다"
      body="인터넷 연결을 확인한 뒤 다시 시도해 주세요."
      actionLabel="다시 시도"
      isLoading={me.isFetching}
      onAction={() => me.refetch()}
    />
  );
}

function LoginForm() {
  const [params] = useSearchParams();
  const code = params.get('login_error');
  const known = code !== null && Object.hasOwn(ERRORS, code) ? ERRORS[code] : undefined;
  const error = code === null ? null : (known ?? OTHER_ERROR);

  const [leaving, setLeaving] = useState(false);
  // GitHub에서 뒤로 가기로 돌아오면 브라우저가 떠날 때의 화면을 그대로 되살린다.
  useEffect(() => {
    const reset = () => setLeaving(false);
    window.addEventListener('pageshow', reset);
    return () => window.removeEventListener('pageshow', reset);
  }, []);
  const onClick = (event: MouseEvent) => {
    const opensElsewhere = event.metaKey || event.ctrlKey || event.shiftKey;
    if (!opensElsewhere) setLeaving(true);
  };

  return (
    <div className={css.screen}>
      <SiteHeader />
      <EntryPage
        mark={
          <>
            <Tile>
              <GitHubMark size={24} />
            </Tile>
            <Tile>
              <Logo size={26} />
            </Tile>
          </>
        }
        title="Liftoff에 로그인"
        body="GitHub 저장소를 연결해 앱을 배포합니다."
        footer={
          <>
            <p>처음 로그인하면 가입되고, 관리자가 승인하면 쓸 수 있습니다.</p>
            <p>로그인할 때는 저장소에 접근하지 않습니다.</p>
          </>
        }
      >
        <title>로그인 | Liftoff</title>
        {error && (
          <div className={css.error} role="alert">
            <Banner status="error" title={error.title} description={error.body} />
          </div>
        )}
        <Button
          label={leaving ? 'GitHub로 이동 중' : 'GitHub로 로그인'}
          href={LOGIN_URL}
          size="lg"
          icon={leaving ? <Spinner size="sm" aria-hidden="true" /> : <GitHubMark />}
          aria-busy={leaving || undefined}
          onClick={onClick}
        />
      </EntryPage>
    </div>
  );
}
