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
  const isLoading = me.data === undefined && !failed;
  const stage = isLoading ? undefined : (me.data?.status ?? 'out');

  // 보던 중에 상태가 바뀌면 누르던 버튼이 사라지므로, 새 제목으로 초점을 옮겨 바뀐 것을 알린다.
  const shown = useRef(stage);
  useEffect(() => {
    if (shown.current !== undefined && shown.current !== stage) title.current?.focus();
    shown.current = stage;
  }, [stage]);

  // 서버는 GitHub 로그인이 실패하면 이유를 붙여 `/`로 보낸다.
  if (params.has('login_error')) return <Navigate to={`/login?${params}`} replace />;

  if (me.data) {
    // 다른 사람으로 바뀌면 앞사람이 보던 상태가 남지 않게 새로 시작한다.
    // 승인이 취소된 사람도 자기 앱을 보고 삭제할 수 있어 같은 화면을 본다.
    if (me.data.status === 'approved' || me.data.status === 'revoked') {
      return <Home key={me.data.login} me={me.data} titleRef={title} />;
    }
    return <Waiting key={me.data.login} me={me.data} titleRef={title} />;
  }
  if (isLoading) return <Loading />;
  return <Landing titleRef={title} isDisconnected={failed} />;
}
