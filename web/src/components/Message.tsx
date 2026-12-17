import { Button } from '@astryxdesign/core/Button';
import type { ReactNode, Ref } from 'react';
import css from './Message.module.css';

interface MessageProps {
  title: string;
  body: ReactNode;
  titleRef?: Ref<HTMLHeadingElement>;
}

/** 상태 화면의 큰 제목과 설명. */
export function Message({ title, body, titleRef }: MessageProps) {
  return (
    <div className={css.message}>
      <h1 ref={titleRef} tabIndex={-1}>
        {title}
      </h1>
      <p>{body}</p>
    </div>
  );
}

interface MainActionProps {
  label: string;
  isLoading?: boolean;
  onClick: () => void;
}

/** 상태 화면에서 할 일 하나. 한 화면에 하나만 둔다. */
export function MainAction(props: MainActionProps) {
  return <Button {...props} variant="primary" size="lg" className={css.action} />;
}
