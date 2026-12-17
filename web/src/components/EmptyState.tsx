import type { ReactNode } from 'react';
import css from './EmptyState.module.css';

interface EmptyStateProps {
  title: string;
  body?: string;
  action?: ReactNode;
}

/** 목록이 들어올 자리에 목록 대신 보이는 안내. */
export function EmptyState({ title, body, action }: EmptyStateProps) {
  return (
    <div className={css.empty}>
      <h2>{title}</h2>
      {body && <p>{body}</p>}
      {action}
    </div>
  );
}
