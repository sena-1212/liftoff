import { useQuery } from '@tanstack/react-query';
import { type ReactNode, useEffect, useRef } from 'react';
import { Navigate, useLocation } from 'react-router';
import type { Me } from '../api';
import { loginPath } from '../loginReturn';
import { meQuery } from '../queries';
import { Disconnected } from './Disconnected';
import { Loading } from './Loading';
import { focusTitle } from './titleFocus';

/** 화면을 볼 수 있는 사람. `owner`는 승인이 취소돼도 자기 앱과 배포를 본다. */
const ALLOWED = {
  owner: (me: Me) => me.status !== 'pending' || me.admin,
  approved: (me: Me) => me.status === 'approved',
  admin: (me: Me) => me.admin,
};

interface SignedInProps {
  allow: keyof typeof ALLOWED;
  children: (me: Me) => ReactNode;
}

/** 로그인하지 않았으면 보던 주소를 넘기며 로그인 화면으로, 볼 수 없는 사람이면 `/`로 보낸다. 실제 권한은 서버가 확인한다. */
export function SignedIn({ allow, children }: SignedInProps) {
  const me = useQuery(meQuery);
  const location = useLocation();
  // 다시 확인하는 동안에는 isError가 풀린다.
  const failed = me.data === undefined && me.errorUpdatedAt > 0;

  // 누르던 버튼이 사라지므로 새 제목으로 초점을 옮긴다.
  const wasFailed = useRef(failed);
  useEffect(() => {
    const isRecovered = wasFailed.current && !failed;
    wasFailed.current = failed;
    if (isRecovered) return focusTitle();
  }, [failed]);

  if (failed) return <Disconnected me={me} />;
  if (me.data === undefined) return <Loading />;
  if (me.data === null) return <Navigate to={loginPath(location)} replace />;
  return ALLOWED[allow](me.data) ? children(me.data) : <Navigate to="/" replace />;
}
