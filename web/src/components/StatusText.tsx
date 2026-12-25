import type { ReactNode } from 'react';
import type { Deployment, Status } from '../api';
import { deploymentStatus, type Tone } from '../status';
import css from './StatusText.module.css';

interface StatusTextProps {
  tone: Tone;
  children: ReactNode;
}

export function StatusText({ tone, children }: StatusTextProps) {
  return (
    <span className={css.status} data-tone={tone}>
      {children}
    </span>
  );
}

export function DeploymentStatus({ status }: Pick<Deployment, 'status'>) {
  const { label, tone } = deploymentStatus(status);
  return <StatusText tone={tone}>{label}</StatusText>;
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
