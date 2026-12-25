import type { ReactNode } from 'react';
import type { Deployment, Status } from '../api';
import { deploymentStatus, type Tone } from '../status';
import css from './StatusText.module.css';

interface StatusTextProps {
  tone: Tone;
  /** 지금 서버가 일하고 있으면 점 대신 도는 고리를 보인다. */
  isMoving?: boolean;
  children: ReactNode;
}

export function StatusText({ tone, isMoving, children }: StatusTextProps) {
  return (
    <span className={css.status} data-tone={tone} data-moving={isMoving || undefined}>
      {children}
    </span>
  );
}

export function DeploymentStatus({ status }: Pick<Deployment, 'status'>) {
  const { label, tone, isMoving } = deploymentStatus(status);
  return (
    <StatusText tone={tone} isMoving={isMoving}>
      {label}
    </StatusText>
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
