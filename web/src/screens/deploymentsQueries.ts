import { useToast } from '@astryxdesign/core/Toast';
import { type QueryClient, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  type DeploymentFilter,
  type DeploymentPage,
  getDeployment,
  getDeploymentLogs,
  type LogChunk,
  listDeployments,
} from '../api';
import { appsQuery, isNotWaiting, pollInterval } from '../queries';

// 앱 목록의 키를 앞에 두어, 앱이 바뀌거나 배포를 요청한 뒤에 함께 다시 읽는다.
const historyKey = ({ app, status }: DeploymentFilter) =>
  [...appsQuery.queryKey, 'history', app, status] as const;

/** 캐시에 담는 이력. `listed`는 항목을 이을 때 앱 목록에 있던 앱이다. */
type History = DeploymentPage & { listed?: number[] };

const listedApps = (client: QueryClient) =>
  client.getQueryData(appsQuery.queryKey)?.apps.map((app) => app.id);

/**
 * 새로 읽은 첫 페이지에 이미 보던 그 뒤의 항목을 잇는다. 같은 배포는 새로 읽은 값을 쓴다.
 * 첫 페이지가 담는 범위에서 빠진 것(삭제한 앱, 거른 상태를 벗어난 배포)과, 그 뒤의 항목 중 삭제한 앱의
 * 것은 버린다. 앱 목록은 늦거나 읽지 못할 수 있어, 목록에 없는 앱이 아니라 있다가 없어진 앱만 삭제로 본다.
 */
function mergeFirstPage(
  seen: History | undefined,
  first: DeploymentPage,
  listed: number[] | undefined,
): History {
  const next = { ...first, listed };
  const oldest = first.deployments.at(-1);
  if (!seen || !oldest || first.next_before === null) return next;
  // 겹치는 것이 없으면 그 사이를 알 수 없으므로 새로 읽은 것부터 다시 보인다.
  const known = new Set(seen.deployments.map((each) => each.id));
  if (!first.deployments.some((each) => known.has(each.id))) return next;
  // 서비스 중인 배포가 새로 생긴 앱의 예전 항목에는 표시를 남기지 않는다.
  const serving = new Set(first.deployments.filter((d) => d.serving).map((d) => d.app.id));
  const removed = new Set(listed && seen.listed?.filter((id) => !listed.includes(id)));
  const older = seen.deployments
    .filter((each) => each.id < oldest.id && !removed.has(each.app.id))
    .map((each) => (each.serving && serving.has(each.app.id) ? { ...each, serving: false } : each));
  if (!older.length) return next;
  return { ...next, deployments: [...first.deployments, ...older], next_before: seen.next_before };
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
      return mergeFirstPage(client.getQueryData<History>(queryKey), first, listedApps(client));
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
      client.setQueryData<History>(historyKey(filter), (seen) =>
        // 읽는 사이 목록이 새로 시작됐으면 이어 붙이지 않는다.
        seen?.next_before === before
          ? {
              deployments: [...seen.deployments, ...page.deployments],
              next_before: page.next_before,
              // 여기서 읽은 앱을 다음에 이을 때 삭제했는지 알 수 있게 남긴다.
              listed: [...(seen.listed ?? []), ...(listedApps(client) ?? [])],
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

export interface BuildLog {
  generation: number;
  chunks: LogChunk[];
  complete: boolean;
}

/** 한 번 읽을 때 이어 받는 횟수. 남은 것은 다음 갱신에서 받는다. */
const LOG_PAGES = 16;
/** 화면이 들고 있는 로그의 상한(글자). 서버가 남기는 4MB보다 넉넉하다. */
const LOG_KEEP = 8 * 1024 * 1024;

function keepLatest(chunks: LogChunk[]): LogChunk[] {
  let size = 0;
  let from = chunks.length;
  while (from > 0 && size < LOG_KEEP) size += chunks[--from]?.text.length ?? 0;
  return from > 0 ? chunks.slice(from) : chunks;
}

/**
 * 배포의 빌드 로그. 이미 받은 마지막 조각 뒤만 읽어 잇고, 다시 빌드해 세대가 바뀌면 처음부터 읽는다.
 * 더 올 줄이 없으면 다시 읽지 않는다.
 */
export function buildLogQuery(client: QueryClient, id: number) {
  const queryKey = [...appsQuery.queryKey, 'deployment', id, 'logs'] as const;
  return queryOptions({
    queryKey,
    queryFn: async ({ signal }): Promise<BuildLog | null> => {
      let seen = client.getQueryData<BuildLog | null>(queryKey) ?? undefined;
      for (let count = 0; count < LOG_PAGES; count++) {
        const page = await getDeploymentLogs(id, seen?.chunks.at(-1)?.seq ?? null, signal);
        if (!page) return null;
        if (seen && seen.generation !== page.generation) {
          seen = undefined;
          continue;
        }
        seen = {
          generation: page.generation,
          chunks: keepLatest([...(seen?.chunks ?? []), ...page.chunks]),
          complete: page.complete && page.next === null,
        };
        if (page.next === null) break;
      }
      return seen ?? null;
    },
    refetchInterval: (query) => {
      const { data } = query.state;
      return pollInterval(query, data !== null && !data?.complete);
    },
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });
}
