import { useToast } from '@astryxdesign/core/Toast';
import { type QueryClient, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { ApiError, type AppDetail, deployEnv, deployLatest, getApp, redeploy } from '../api';
import { formatResetTime } from '../deploymentText';
import { DEPLOY_WITH } from '../env/envText';
import { appsQuery, isNotWaiting, pollInterval, untilRead } from '../queries';

// 앱 목록을 다시 읽을 때 함께 읽히도록 목록의 키를 앞에 둔다.
const detailKey = (name: string) => [...appsQuery.queryKey, 'detail', name] as const;

export const appDetailQuery = (client: QueryClient, name: string) =>
  queryOptions({
    queryKey: detailKey(name),
    queryFn: ({ signal }) => getApp(name, signal),
    // push는 화면 밖에서 들어오므로 상태와 상관없이 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, query.state.data !== null),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
    placeholderData: untilRead(client, detailKey(name), () => seenApp(client, name)),
  });

/** 앱 목록에서 이미 읽은 앱. */
function seenApp(client: QueryClient, name: string): AppDetail | undefined {
  const list = client.getQueryData(appsQuery.queryKey);
  const app = list?.apps.find((each) => each.name === name);
  return (
    app && {
      ...app,
      usage: list?.usage,
      deploy_latest_enabled: list?.deploy_latest_enabled ?? false,
    }
  );
}

export type DeployRequest = { app: { name: string; id: number } } & (
  | { type: 'latest' }
  | { type: 'redeploy'; deploymentId: number }
  /** `after`는 요청할 때의 마지막 배포다. */
  | { type: 'env'; after?: number; rebuild?: boolean }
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

/** 환경 변수를 배포하지 못한 이유. 빌드 시간이 없어도 할 수 있는 것을 함께 알린다. */
export function explainEnvRefusal(error: Error, canReuse: boolean): string {
  const reason = explainRefusal(error);
  return canReuse && error instanceof ApiError && error.code === 'build_minutes_exhausted'
    ? `${reason} 앱이 실행할 때 읽는 값은 ‘지금 배포’ 옆 메뉴의 ‘${DEPLOY_WITH.reuse}’로 적용할 수 있습니다.`
    : reason;
}

export function explainRefusal(error: Error): string {
  if (error instanceof ApiError && error.code === 'build_minutes_exhausted') {
    const until = error.retryAt
      ? ` ${formatResetTime(error.retryAt.toISOString())}에 초기화됩니다.`
      : '';
    return `빌드 시간을 모두 썼습니다.${until}`;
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
    mutationFn: (request: DeployRequest): Promise<number | undefined> =>
      request.type === 'latest'
        ? deployLatest(request.app).then(() => undefined)
        : request.type === 'env'
          ? deployEnv(request.app, request.rebuild)
          : redeploy(request.app, request.deploymentId),
    onSuccess: () => toast({ body: '배포를 요청했습니다.' }),
    // 환경 변수를 배포하지 못한 까닭은 고칠 때까지 화면에 남긴다.
    onError: (error, request) =>
      request.type !== 'env' &&
      toast({ type: 'error', isAutoHide: true, body: explainRefusal(error) }),
    // 읽을 때까지 버튼을 진행 중으로 둔다. 배포 이력과 상세도 키가 이어져 함께 다시 읽는다.
    onSettled: () => client.invalidateQueries({ queryKey: appsQuery.queryKey }),
  });
}
