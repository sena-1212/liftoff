import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { Logo } from './Logo';
import css from './SiteHeader.module.css';

/** 로그인 전 화면의 위 막대. 로고를 누르면 소개 화면으로 간다. */
export function SiteHeader({ children }: { children?: ReactNode }) {
  return (
    <header className={css.header}>
      <div className={css.bar}>
        <Link to="/" className={css.brand}>
          <Logo size={24} />
          Liftoff
        </Link>
        {children}
      </div>
    </header>
  );
}
