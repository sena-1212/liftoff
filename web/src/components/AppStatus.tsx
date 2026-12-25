import type { App } from '../api';
import { appStatus } from '../status';
import { StatusText } from './StatusText';

export function AppStatus({ app }: { app: Pick<App, 'state' | 'serving' | 'service_state'> }) {
  const { label, tone } = appStatus(app);
  return <StatusText tone={tone}>{label}</StatusText>;
}
