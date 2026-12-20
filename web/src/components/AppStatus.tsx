import type { App } from '../api';
import { StatusText } from './StatusText';

const STATE = {
  taking_down: { label: '내리는 중', tone: 'waiting' },
  down: { label: '내림', tone: 'off' },
  restoring: { label: '되돌리는 중', tone: 'waiting' },
  deleting: { label: '삭제 중', tone: 'waiting' },
} as const;

/** 앱의 상태. 내리기·되돌리기·삭제 중이 아니면 주소에서 응답하는지로 보인다. */
export function AppStatus({ app }: { app: Pick<App, 'state' | 'serving'> }) {
  if (app.state !== 'active') {
    const { label, tone } = STATE[app.state];
    return <StatusText tone={tone}>{label}</StatusText>;
  }
  return (
    <StatusText tone={app.serving ? 'ok' : 'off'}>
      {app.serving ? '서비스 중' : '서비스 전'}
    </StatusText>
  );
}
