import type { ReactNode, Ref } from 'react';
import css from './EntryPage.module.css';

interface EntryPageProps {
  /** 제목 위의 `Tile`들. 여럿이면 선으로 잇는다. */
  mark: ReactNode;
  title: string;
  body: string;
  titleRef?: Ref<HTMLHeadingElement>;
  footer?: ReactNode;
  children: ReactNode;
}

/** 앱 틀 밖의 화면(로그인, 전체 오류). 가운데 상자 하나로 둔다. */
export function EntryPage({ mark, title, body, titleRef, footer, children }: EntryPageProps) {
  return (
    <main className={css.page}>
      <div className={css.box}>
        <div className={css.mark}>{mark}</div>
        <h1 ref={titleRef} tabIndex={-1}>
          {title}
        </h1>
        <p>{body}</p>
        <div className={css.action}>{children}</div>
      </div>
      {footer && <div className={css.footer}>{footer}</div>}
    </main>
  );
}

export function Tile({ children }: { children: ReactNode }) {
  return <span className={css.tile}>{children}</span>;
}
