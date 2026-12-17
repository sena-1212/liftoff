import { Avatar } from '@astryxdesign/core/Avatar';
import { DropdownMenu } from '@astryxdesign/core/DropdownMenu';
import { useToast } from '@astryxdesign/core/Toast';
import type { ReactNode, Ref } from 'react';
import { Link, NavLink, useNavigate } from 'react-router';
import type { Me } from '../api';
import { useLogout } from '../queries';
import css from './AppFrame.module.css';
import { Logo } from './Logo';

interface AppFrameProps {
  me: Me;
  title: string;
  titleRef?: Ref<HTMLHeadingElement>;
  /** 제목으로 초점이 갈 때 함께 읽을 요소의 id. */
  titleDescribedBy?: string;
  children: ReactNode;
}

/** 로그인한 화면의 틀: 위 막대, 탭, 화면 제목. 승인 전에는 쓸 수 있는 탭이 없다. */
export function AppFrame({ me, title, titleRef, titleDescribedBy, children }: AppFrameProps) {
  return (
    <>
      <header className={css.header}>
        <div className={css.bar}>
          <Link to="/" className={css.logo} aria-label="Liftoff">
            <Logo size={22} />
          </Link>
          <span className={css.slash} aria-hidden="true">
            /
          </span>
          <span className={css.who}>
            <Avatar src={me.avatar_url} name={me.login} alt="" size={20} tooltip={false} />
            <span title={me.login}>{me.login}</span>
          </span>
          <AccountMenu me={me} />
        </div>
        {me.status === 'approved' && (
          <nav className={css.tabs} aria-label="메뉴" lang="en">
            <NavLink to="/" end>
              Apps
            </NavLink>
            {me.admin && <NavLink to="/admin/users">Users</NavLink>}
          </nav>
        )}
      </header>
      <main className={css.main}>
        <h1 ref={titleRef} tabIndex={-1} aria-describedby={titleDescribedBy}>
          {title}
        </h1>
        {children}
      </main>
    </>
  );
}

function AccountMenu({ me }: { me: Me }) {
  const navigate = useNavigate();
  const toast = useToast();
  const logout = useLogout(() => navigate('/', { replace: true }));
  const onLogout = () =>
    logout.mutate(undefined, {
      onError: () =>
        toast({
          type: 'error',
          isAutoHide: true,
          uniqueID: 'logout',
          body: '로그아웃하지 못했습니다. 다시 시도해 주세요.',
        }),
    });

  return (
    <DropdownMenu
      alignment="end"
      menuWidth={200}
      renderTrigger={(props) => (
        <button {...props} type="button" className={css.account} aria-label="계정 메뉴">
          <Avatar src={me.avatar_url} name={me.login} alt="" size={28} tooltip={false} />
        </button>
      )}
      items={[
        {
          type: 'section',
          title: me.login,
          items: [{ label: '로그아웃', isDisabled: logout.isPending, onClick: onLogout }],
        },
      ]}
    />
  );
}
