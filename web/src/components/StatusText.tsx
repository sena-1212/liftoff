import type { ReactNode } from 'react';
import type { Status } from '../api';
import css from './StatusText.module.css';

interface StatusTextProps {
  tone: 'ok' | 'waiting' | 'off' | 'error';
  children: ReactNode;
}

/** 색 점과 글자로 보이는 상태. */
export function StatusText({ tone, children }: StatusTextProps) {
  return (
    <span className={css.status} data-tone={tone}>
      {children}
    </span>
  );
}

export const USER_STATUS: Record<Status, string> = {
  pending: '승인 대기',
  approved: '승인됨',
  revoked: '승인 취소됨',
};
const TONE = { pending: 'waiting', approved: 'ok', revoked: 'off' } as const;

export function UserStatus({ status }: { status: Status }) {
  return <StatusText tone={TONE[status]}>{USER_STATUS[status]}</StatusText>;
}
