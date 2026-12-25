import type { ReactNode } from 'react';
import css from './EntryPage.module.css';

interface EntryPageProps {
  mark: ReactNode;
  title: string;
  body?: string;
  footer?: ReactNode;
  children: ReactNode;
}

/** 앱 틀 밖의 화면(로그인, 전체 오류). */
export function EntryPage({ mark, title, body, footer, children }: EntryPageProps) {
  return (
    <main className={css.page}>
      <div className={css.box}>
        <div className={css.mark}>{mark}</div>
        <h1 tabIndex={-1}>{title}</h1>
        {body && <p>{body}</p>}
        <div className={css.action}>{children}</div>
      </div>
      {footer && <div className={css.footer}>{footer}</div>}
    </main>
  );
}

export function Tile({ children }: { children: ReactNode }) {
  return <span className={css.tile}>{children}</span>;
}
