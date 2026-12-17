import { Avatar } from '@astryxdesign/core/Avatar';
import { DropdownMenu } from '@astryxdesign/core/DropdownMenu';
import { useToast } from '@astryxdesign/core/Toast';
import type { ReactNode, Ref } from 'react';
import { NavLink, useNavigate } from 'react-router';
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

/** 로그인한 화면의 틀: 위 막대, 메뉴, 화면 제목. */
export function AppFrame({ me, title, titleRef, titleDescribedBy, children }: AppFrameProps) {
  return (
    <div className={css.frame}>
      <header className={css.bar}>
        <Logo />
        <AccountMenu me={me} />
      </header>
      <nav className={css.nav} aria-label="메뉴">
        <NavLink to="/" end>
          <svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
            <rect x="2" y="2" width="5" height="5" rx="1" />
            <rect x="9" y="2" width="5" height="5" rx="1" />
            <rect x="2" y="9" width="5" height="5" rx="1" />
            <rect x="9" y="9" width="5" height="5" rx="1" />
          </svg>
          앱
        </NavLink>
        {me.admin && (
          <NavLink to="/admin/users">
            <svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
              <circle cx="6" cy="5" r="2.75" />
              <path d="M1 13.5c0-2.5 2.2-4 5-4s5 1.5 5 4M10.5 2.5a2.75 2.75 0 0 1 0 5M12.5 9.9c1.5.6 2.5 1.8 2.5 3.6" />
            </svg>
            사용자
          </NavLink>
        )}
      </nav>
      <main className={css.main}>
        <h1 ref={titleRef} tabIndex={-1} aria-describedby={titleDescribedBy}>
          {title}
        </h1>
        {children}
      </main>
    </div>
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
