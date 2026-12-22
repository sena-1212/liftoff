import { Avatar } from '@astryxdesign/core/Avatar';
import {
  DropdownMenu,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
} from '@astryxdesign/core/DropdownMenu';
import { IconButton } from '@astryxdesign/core/IconButton';
import { useToast } from '@astryxdesign/core/Toast';
import type { ReactNode, Ref } from 'react';
import { Link, NavLink, useLocation, useNavigate } from 'react-router';
import type { Me } from '../api';
import { useLogout } from '../queries';
import css from './AppFrame.module.css';
import { useColorMode } from './ColorMode';
import { Icon } from './Icon';
import { Logo } from './Logo';

interface AppFrameProps {
  me: Me;
  title: string;
  titleRef?: Ref<HTMLHeadingElement>;
  /** 제목으로 초점이 갈 때 함께 읽을 요소의 id. */
  titleDescribedBy?: string;
  /** 제목 위의 경로. */
  above?: ReactNode;
  /** 제목 오른쪽에 붙는 상태. */
  beside?: ReactNode;
  /** 제목 아래의 설명 한 줄. 글이 아닌 목록 등도 넣을 수 있다. */
  below?: ReactNode;
  /** 제목 줄의 오른쪽 끝. */
  aside?: ReactNode;
  children: ReactNode;
}

/** 로그인한 화면의 틀: 위 막대, 탭, 화면 제목. 승인 대기 중에는 쓸 수 있는 탭이 없다. */
export function AppFrame({
  me,
  title,
  titleRef,
  titleDescribedBy,
  above,
  beside,
  below,
  aside,
  children,
}: AppFrameProps) {
  const { pathname } = useLocation();
  const heading = (
    <h1 ref={titleRef} tabIndex={-1} aria-describedby={titleDescribedBy}>
      {title}
    </h1>
  );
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
          <div className={css.menus}>
            <ThemeMenu />
            <AccountMenu me={me} />
          </div>
        </div>
        {(me.status === 'approved' || me.status === 'revoked') && (
          <nav className={css.tabs} aria-label="메뉴" lang="en">
            <Link
              to="/"
              aria-current={
                pathname === '/' ? 'page' : /^\/apps?\//.test(pathname) ? 'true' : undefined
              }
            >
              Apps
            </Link>
            <NavLink to="/deployments">Deployments</NavLink>
            {/* 관리자 메뉴는 내 메뉴 뒤에 선으로 나눠 둔다. */}
            {me.admin && (
              <>
                <span className={css.divider} aria-hidden="true" />
                <NavLink to="/admin/users">Users</NavLink>
                <NavLink to="/admin/apps">User Apps</NavLink>
              </>
            )}
          </nav>
        )}
      </header>
      <main className={css.main}>
        {above}
        {beside || below || aside ? (
          <div className={css.heading}>
            <div className={css.title}>
              <div className={css.titleLine}>
                {heading}
                {beside}
              </div>
              {below && <div className={css.below}>{below}</div>}
            </div>
            {aside && <div className={css.aside}>{aside}</div>}
          </div>
        ) : (
          heading
        )}
        {children}
      </main>
    </>
  );
}

const THEMES = {
  light: { label: '라이트', icon: 'sun' },
  dark: { label: '다크', icon: 'moon' },
  system: { label: '시스템 설정', icon: 'monitor' },
} as const;

function ThemeMenu() {
  const [mode, choose] = useColorMode();
  return (
    <DropdownMenu
      alignment="end"
      menuWidth={160}
      renderTrigger={(props) => (
        <IconButton
          {...props}
          className={css.theme}
          variant="ghost"
          label="테마"
          icon={<Icon name={THEMES[mode].icon} />}
        />
      )}
    >
      <DropdownMenuRadioGroup
        label="테마"
        value={mode}
        onChange={(value) => choose(value as keyof typeof THEMES)}
      >
        {Object.entries(THEMES).map(([value, { label, icon }]) => (
          <DropdownMenuRadioItem
            key={value}
            value={value}
            label={label}
            icon={<Icon name={icon} />}
            endContent={value === mode && <Icon name="check" />}
          />
        ))}
      </DropdownMenuRadioGroup>
    </DropdownMenu>
  );
}

function AccountMenu({ me }: { me: Me }) {
  const navigate = useNavigate();
  const toast = useToast();
  // 바로 옮기지 않으면 보던 화면이 로그아웃된 것을 먼저 알고 `/login`으로 보낸다.
  const logout = useLogout(() => navigate('/', { replace: true, flushSync: true }));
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
