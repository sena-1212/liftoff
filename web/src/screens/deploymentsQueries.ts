import { useToast } from '@astryxdesign/core/Toast';
import { type QueryClient, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  type App,
  type DeploymentFilter,
  type DeploymentPage,
  getDeployment,
  listDeployments,
} from '../api';
import { appsQuery, isNotWaiting, pollInterval } from '../queries';

// 앱 목록의 키를 앞에 두어, 앱이 바뀌거나 배포를 요청한 뒤에 함께 다시 읽는다.
const historyKey = ({ app, status }: DeploymentFilter) =>
  [...appsQuery.queryKey, 'history', app, status] as const;

/**
 * 새로 읽은 첫 페이지에 이미 보던 그 뒤의 항목을 잇는다. 같은 배포는 새로 읽은 값을 쓴다.
 * 첫 페이지가 담는 범위에서 빠진 것(삭제한 앱, 거른 상태를 벗어난 배포)과, 그 뒤의 항목 중 앱 목록에 없는
 * 앱의 것은 버린다. 앱 목록을 아직 모르면 그대로 둔다.
 */
function mergeFirstPage(
  seen: DeploymentPage | undefined,
  first: DeploymentPage,
  apps: App[] | undefined,
): DeploymentPage {
  const oldest = first.deployments.at(-1);
  if (!seen || !oldest || first.next_before === null) return first;
  // 겹치는 것이 없으면 그 사이를 알 수 없으므로 새로 읽은 것부터 다시 보인다.
  const known = new Set(seen.deployments.map((each) => each.id));
  if (!first.deployments.some((each) => known.has(each.id))) return first;
  // 서비스 중인 배포가 새로 생긴 앱의 예전 항목에는 표시를 남기지 않는다.
  const serving = new Set(first.deployments.filter((d) => d.serving).map((d) => d.app.id));
  const existing = apps && new Set(apps.map((app) => app.id));
  const older = seen.deployments
    .filter((each) => each.id < oldest.id && (existing?.has(each.app.id) ?? true))
    .map((each) => (each.serving && serving.has(each.app.id) ? { ...each, serving: false } : each));
  if (!older.length) return first;
  return { deployments: [...first.deployments, ...older], next_before: seen.next_before };
}

/** 이력 화면의 빌드 시간 사용량과 앱 필터도 이력처럼 계속 다시 읽는다. */
export const historyAppsQuery = queryOptions({
  ...appsQuery,
  refetchInterval: (query) => pollInterval(query, true),
});

/** 거른 조건의 배포 이력. 다시 읽을 때는 첫 페이지만 읽고, 더 읽은 항목은 그대로 둔다. */
export function historyQuery(client: QueryClient, filter: DeploymentFilter) {
  const queryKey = historyKey(filter);
  return queryOptions({
    queryKey,
    queryFn: async ({ signal }) => {
      const first = await listDeployments(filter, undefined, signal);
      const apps = client.getQueryData(appsQuery.queryKey)?.apps;
      return mergeFirstPage(client.getQueryData<DeploymentPage>(queryKey), first, apps);
    },
    // push는 화면 밖에서 들어오므로 상태와 상관없이 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, true),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });
}

/** 지금 보이는 마지막 항목 뒤의 한 페이지를 읽어 잇는다. */
export function useMoreDeployments(filter: DeploymentFilter) {
  const client = useQueryClient();
  const toast = useToast();
  return useMutation({
    mutationFn: (before: number) => listDeployments(filter, before),
    onSuccess: (page, before) =>
      client.setQueryData<DeploymentPage>(historyKey(filter), (seen) =>
        // 읽는 사이 목록이 새로 시작됐으면 이어 붙이지 않는다.
        seen?.next_before === before
          ? {
              deployments: [...seen.deployments, ...page.deployments],
              next_before: page.next_before,
            }
          : seen,
      ),
    onError: () =>
      toast({
        type: 'error',
        isAutoHide: true,
        body: '배포 이력을 더 불러오지 못했습니다. 다시 시도해 주세요.',
      }),
  });
}

export const deploymentQuery = (id: number | null) =>
  queryOptions({
    queryKey: [...appsQuery.queryKey, 'deployment', id],
    queryFn: ({ signal }) => (id === null ? null : getDeployment(id, signal)),
    // 앱의 새 배포가 들어오면 마지막 배포가 아니게 되므로 끝난 배포도 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, query.state.data !== null),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });
