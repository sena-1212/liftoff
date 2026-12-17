import { useQuery } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { Loading } from '../components/Loading';
import { meQuery } from '../queries';
import { Home } from './Home';
import { Landing } from './Landing';
import { Waiting } from './Waiting';

/** `/`. 로그인 전에는 소개 화면을, 로그인한 뒤에는 내 상태에 맞는 화면을 보여 준다. */
export function Root() {
  const me = useQuery(meQuery);
  const [params] = useSearchParams();
  const title = useRef<HTMLHeadingElement>(null);

  // 다시 확인하는 동안에는 isError가 풀리므로, 실패한 적이 있는지로 본다.
  const failed = me.data === undefined && me.errorUpdatedAt > 0;
  const stage = failed ? 'failed' : me.data === undefined ? undefined : (me.data?.status ?? 'out');

  // 보던 중에 상태가 바뀌면 누르던 버튼이 사라지므로, 새 제목으로 초점을 옮겨 바뀐 것을 알린다.
  const shown = useRef(stage);
  useEffect(() => {
    if (shown.current !== undefined && shown.current !== stage) {
      // 소개 화면에서 연결 안내만 사라질 때는 읽던 곳에서 움직이지 않는다.
      const samePage = shown.current === 'failed' && stage === 'out';
      title.current?.focus({ preventScroll: samePage });
    }
    shown.current = stage;
  }, [stage]);

  // 서버는 GitHub 로그인이 실패하면 이유를 붙여 `/`로 보낸다.
  if (params.has('login_error')) return <Navigate to={`/login?${params}`} replace />;

  if (me.data) {
    if (me.data.status === 'approved') return <Home me={me.data} titleRef={title} />;
    return <Waiting key={me.data.status} me={me.data} titleRef={title} />;
  }
  if (me.data === undefined && !failed) return <Loading />;
  return (
    <Landing
      titleRef={title}
      connection={failed ? { isRetrying: me.isFetching, onRetry: () => me.refetch() } : undefined}
    />
  );
}
