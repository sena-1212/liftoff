import { Badge } from '@astryxdesign/core/Badge';
import type { Status } from '../api';

export const STATUS_LABEL: Record<Status, string> = {
  pending: '승인 대기',
  approved: '승인됨',
  revoked: '승인 취소됨',
};
const VARIANT = { pending: 'yellow', approved: 'green', revoked: 'neutral' } as const;

export function StatusBadge({ status }: { status: Status }) {
  return <Badge variant={VARIANT[status]} label={STATUS_LABEL[status]} />;
}
