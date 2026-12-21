import type { App } from '../api';
import { StatusText } from './StatusText';

const STATE = {
  taking_down: { label: '일시 중지하는 중', tone: 'waiting' },
  down: { label: '일시 중지됨', tone: 'off' },
  restoring: { label: '재개하는 중', tone: 'waiting' },
  deleting: { label: '삭제 중', tone: 'waiting' },
} as const;

/** 앱의 상태. 일시 중지·재개·삭제 중이 아니면 주소에서 응답하는지로 보인다. */
export function AppStatus({ app }: { app: Pick<App, 'state' | 'serving' | 'service_state'> }) {
  if (app.state !== 'active') {
    const { label, tone } = STATE[app.state];
    return <StatusText tone={tone}>{label}</StatusText>;
  }
  // 프록시 상태가 기록과 달라 확인하는 중이면, 서비스한 적 없는 앱으로 보이지 않게 한다.
  if (app.service_state === 'checking') {
    return <StatusText tone="waiting">상태 확인 중</StatusText>;
  }
  return (
    <StatusText tone={app.serving ? 'ok' : 'off'}>
      {app.serving ? '서비스 중' : '서비스 전'}
    </StatusText>
  );
}
