import { Avatar } from '@astryxdesign/core/Avatar';
import { Button } from '@astryxdesign/core/Button';
import { useToast } from '@astryxdesign/core/Toast';
import { NavLink, useNavigate } from 'react-router';
import type { Me } from '../api';
import { useLogout } from '../queries';
import css from './Header.module.css';
import { Logo } from './Logo';

/** 로그인하기 전이면 로고만 보인다. 높이가 같아 로그인 상태를 확인한 뒤에도 화면이 밀리지 않는다. */
export function Header({ me }: { me?: Me | null }) {
  return (
    <header className={css.header}>
      <Logo />
      {me && <Account me={me} />}
    </header>
  );
}

function Account({ me }: { me: Me }) {
  const navigate = useNavigate();
  const toast = useToast();
  const logout = useLogout(() => navigate('/', { replace: true }));

  return (
    <>
      {me.admin && (
        <nav className={css.nav} aria-label="주요 화면">
          <NavLink to="/" end>
            홈
          </NavLink>
          <NavLink to="/admin/users">사용자 관리</NavLink>
        </nav>
      )}
      <div className={css.account}>
        <span className={css.who}>
          <Avatar src={me.avatar_url} name={me.login} alt="" size={28} tooltip={false} />
          <span className={css.login}>{me.login}</span>
        </span>
        <Button
          label="로그아웃"
          variant="ghost"
          size="sm"
          isLoading={logout.isPending}
          onClick={() =>
            logout.mutate(undefined, {
              onError: () =>
                toast({
                  type: 'error',
                  isAutoHide: true,
                  uniqueID: 'logout',
                  body: '로그아웃하지 못했어요. 인터넷 연결을 확인하고 다시 눌러 주세요.',
                }),
            })
          }
        />
      </div>
    </>
  );
}
