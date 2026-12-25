import type { UseQueryResult } from '@tanstack/react-query';
import type { Me } from '../api';
import { Problem } from './Problem';

/** 내 정보를 읽지 못했을 때의 화면. */
export function Disconnected({ me }: { me: UseQueryResult<Me | null> }) {
  return (
    <Problem
      title="서버에 연결할 수 없습니다"
      body="잠시 후 다시 시도해 주세요."
      actionLabel="다시 시도"
      isLoading={me.isFetching}
      onAction={() => me.refetch()}
    />
  );
}
