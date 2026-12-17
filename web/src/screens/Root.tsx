import { useQuery } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import { Loading } from '../components/Loading';
import { Problem } from '../components/Problem';
import { meQuery } from '../queries';
import { Home } from './Home';
import { Login } from './Login';
import { Waiting } from './Waiting';

/** `/`. 내 상태에 따라 로그인, 승인 대기, 승인 취소, 첫 화면을 보여 준다. */
export function Root() {
  const me = useQuery(meQuery);
  const stage = me.data === undefined ? undefined : (me.data?.status ?? 'login');
  const title = useRef<HTMLHeadingElement>(null);

  // 보던 중에 상태가 바뀌면 누르던 버튼이 사라지므로, 새 제목으로 초점을 옮겨 바뀐 것을 알린다.
  const shown = useRef(stage);
  useEffect(() => {
    if (shown.current !== undefined && shown.current !== stage) title.current?.focus();
    shown.current = stage;
  }, [stage]);

  if (me.data === undefined) {
    if (!me.isError) return <Loading />;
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
  if (me.data === null) return <Login titleRef={title} />;
  if (me.data.status === 'approved') return <Home me={me.data} titleRef={title} />;
  return <Waiting key={me.data.status} me={me.data} titleRef={title} />;
}
