import type { ReactNode, Ref } from 'react';
import css from './EntryPage.module.css';
import { Logo } from './Logo';

interface EntryPageProps {
  title: string;
  body: string;
  titleRef?: Ref<HTMLHeadingElement>;
  children: ReactNode;
}

/** 앱 틀 밖의 화면(로그인, 전체 오류). 가운데 한 열로 둔다. */
export function EntryPage({ title, body, titleRef, children }: EntryPageProps) {
  return (
    <main className={css.page}>
      <div className={css.column}>
        <Logo />
        <div className={css.heading}>
          <h1 ref={titleRef} tabIndex={-1}>
            {title}
          </h1>
          <p>{body}</p>
        </div>
        {children}
      </div>
    </main>
  );
}
