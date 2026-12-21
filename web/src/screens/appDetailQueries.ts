import { useToast } from '@astryxdesign/core/Toast';
import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { ApiError, deployLatest, getApp, redeploy } from '../api';
import { formatResetTime } from '../deploymentText';
import { appsQuery, isNotWaiting, pollInterval } from '../queries';

// 앱 화면에서만 쓰는 요청이라, 첫 화면 묶음에 넣지 않고 이 화면 파일과 함께 받는다.

// 목록의 키를 앞에 두어, 앱이 바뀐 뒤 목록을 다시 읽을 때 함께 다시 읽는다.
export const appDetailQuery = (name: string) =>
  queryOptions({
    queryKey: [...appsQuery.queryKey, 'detail', name],
    queryFn: ({ signal }) => getApp(name, signal),
    // push는 화면 밖에서 들어오므로 상태와 상관없이 다시 읽는다. 없는 앱은 다시 읽지 않는다.
    refetchInterval: (query) => pollInterval(query, query.state.data !== null),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });

export type DeployRequest = { app: { name: string; id: number } } & (
  | { type: 'latest' }
  | { type: 'redeploy'; deploymentId: number }
);

const REFUSED: Record<string, string> = {
  approval_required: '승인이 취소되어 배포할 수 없습니다.',
  app_not_found: '앱을 찾을 수 없습니다.',
  not_redeployable: '이 배포는 다시 배포할 수 없습니다.',
  rollback_unfinished: '이전 롤백이 아직 진행 중입니다. 끝난 뒤 다시 시도해 주세요.',
  app_taken_down: '관리자가 앱을 일시 중지해 배포할 수 없습니다.',
  app_deleting: '삭제 중인 앱은 배포할 수 없습니다.',
  deploy_latest_disabled: '지금은 최신 커밋 배포를 쓸 수 없습니다.',
};

function explain(error: Error): string {
  if (error instanceof ApiError && error.code === 'build_minutes_exhausted') {
    const until = error.retryAt
      ? ` ${formatResetTime(error.retryAt.toISOString())}에 초기화됩니다.`
      : '';
    return `이번 달 빌드 시간을 모두 썼습니다.${until}`;
  }
  const code = error instanceof ApiError ? error.code : undefined;
  return code && Object.hasOwn(REFUSED, code)
    ? (REFUSED[code] ?? '')
    : '배포를 요청하지 못했습니다. 다시 시도해 주세요.';
}

export function useDeploy() {
  const client = useQueryClient();
  const toast = useToast();
  return useMutation({
    // 다시 배포는 새 배포의 ID를 돌려줘, 상세 화면이 그리로 옮겨 갈 수 있다.
    mutationFn: (request: DeployRequest): Promise<number | undefined> =>
      request.type === 'latest'
        ? deployLatest(request.app).then(() => undefined)
        : redeploy(request.app, request.deploymentId),
    onSuccess: () => toast({ body: '배포를 요청했습니다.' }),
    onError: (error) => toast({ type: 'error', isAutoHide: true, body: explain(error) }),
    // 접수됐든 거절됐든 상태를 다시 읽는다. 읽을 때까지 버튼을 진행 중으로 둔다.
    // 배포 이력과 상세의 조회 키도 앱 목록의 키로 시작해 함께 다시 읽는다.
    onSettled: () => client.invalidateQueries({ queryKey: appsQuery.queryKey }),
  });
}
