import { useQuery } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import type { Me } from '../api';
import { Header } from '../components/Header';
import { Loading } from '../components/Loading';
import { Problem } from '../components/Problem';
import { Runway, type Stage } from '../components/Runway';
import { meQuery } from '../queries';
import { Home } from './Home';
import { Login } from './Login';
import { Waiting } from './Waiting';

const stageOf = (me: Me | null): Stage => (me ? me.status : 'signup');

/** `/`. 내 상태에 따라 로그인, 승인 대기, 승인 취소, 첫 화면을 보여 준다. */
export function Root() {
  const me = useQuery(meQuery);
  const stage = me.data === undefined ? undefined : stageOf(me.data);
  const title = useRef<HTMLHeadingElement>(null);

  // 보던 중에 상태가 바뀌면 누르던 버튼이 사라지므로, 새 제목으로 초점을 옮겨 바뀐 것을 알린다.
  const shown = useRef(stage);
  useEffect(() => {
    if (shown.current !== undefined && shown.current !== stage) title.current?.focus();
    shown.current = stage;
  }, [stage]);

  if (me.data === undefined && me.isError) {
    return (
      <Problem
        title="Liftoff에 연결하지 못했어요"
        body={'인터넷 연결을 확인하고 다시 시도해 주세요.\n계속 안 되면 잠시 뒤에 다시 와 주세요.'}
        actionLabel="다시 시도"
        isLoading={me.isFetching}
        onAction={() => me.refetch()}
      />
    );
  }
  return (
    <>
      <Header me={me.data} />
      <Runway stage={stage} me={me.data}>
        {me.data === undefined ? (
          <Loading />
        ) : me.data === null ? (
          <Login titleRef={title} />
        ) : me.data.status === 'approved' ? (
          <Home me={me.data} titleRef={title} />
        ) : (
          <Waiting me={me.data} titleRef={title} />
        )}
      </Runway>
    </>
  );
}
