import type { ReactNode } from 'react';
import type { Deployment, Status } from '../api';
import { deploymentStatus, type Tone } from '../status';
import { Elapsed } from './Elapsed';
import css from './StatusText.module.css';

interface StatusTextProps {
  tone: Tone;
  /** 지금 서버가 일하고 있으면 점 대신 도는 고리를 보인다. */
  isMoving?: boolean;
  /** 있으면 이때부터 지난 시간을 붙인다. */
  since?: string | null;
  children: ReactNode;
}

export function StatusText({ tone, isMoving, since, children }: StatusTextProps) {
  return (
    <span className={css.status} data-tone={tone} data-moving={isMoving || undefined}>
      {children}
      {since && (
        <>
          <span aria-hidden="true">·</span>
          <Elapsed since={since} />
        </>
      )}
    </span>
  );
}

interface DeploymentStatusProps {
  status: Deployment['status'];
  /** 있으면 이때부터 지난 시간을 붙인다. */
  since?: string | null;
}

export function DeploymentStatus({ status, since }: DeploymentStatusProps) {
  const { label, tone, isMoving } = deploymentStatus(status);
  return (
    <StatusText tone={tone} isMoving={isMoving} since={since}>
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
