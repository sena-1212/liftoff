import { useToast } from '@astryxdesign/core/Toast';
import { type QueryClient, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  type Apps,
  type DeploymentDetail,
  type DeploymentFilter,
  type DeploymentPage,
  getDeployment,
  getDeploymentLogs,
  type HistoryDeployment,
  type LogChunk,
  listDeployments,
} from '../api';
import { appsQuery, isNotWaiting, pollInterval, untilRead } from '../queries';

// 앱 목록을 다시 읽을 때 함께 읽히도록 목록의 키를 앞에 둔다.
const historyKey = ({ app, status }: DeploymentFilter) =>
  [...appsQuery.queryKey, 'history', app, status] as const;

/** `listed`는 항목을 이을 때 앱 목록에 있던 앱이다. */
type History = DeploymentPage & { listed?: number[] };

const listedApps = (client: QueryClient) =>
  client.getQueryData(appsQuery.queryKey)?.apps.map((app) => app.id);

/**
 * 새로 읽은 첫 페이지에 이미 보던 그 뒤의 항목을 잇는다. 삭제한 앱의 것은 버린다.
 * 앱 목록은 늦거나 읽지 못할 수 있어, 있다가 없어진 앱만 삭제로 본다.
 */
function mergeFirstPage(
  seen: History | undefined,
  first: DeploymentPage,
  listed: number[] | undefined,
): History {
  const next = { ...first, listed };
  const oldest = first.deployments.at(-1);
  if (!seen || !oldest || first.next_before === null) return next;
  // 겹치는 것이 없으면 그 사이를 알 수 없어 새로 읽은 것부터 다시 보인다.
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

export const historyAppsQuery = queryOptions({
  ...appsQuery,
  refetchInterval: (query) => pollInterval(query, true),
});

/** 배포 이력. 다시 읽을 때는 첫 페이지만 읽고, 더 읽은 항목은 그대로 둔다. */
export function historyQuery(client: QueryClient, filter: DeploymentFilter) {
  const queryKey = historyKey(filter);
  return queryOptions({
    queryKey,
    queryFn: async ({ signal }) => {
      const first = await listDeployments(filter, {}, signal);
      return mergeFirstPage(client.getQueryData<History>(queryKey), first, listedApps(client));
    },
    // 조건을 바꾸는 동안 앞 목록을 남긴다. 비어 있던 것은 새 조건의 결과로 읽힐 수 있어 남기지 않는다.
    placeholderData: (previous: History | undefined) =>
      untilRead(client, queryKey, () => (previous?.deployments.length ? previous : undefined))(),
    // push는 화면 밖에서 들어오므로 상태와 상관없이 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, true),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });
}

export const RECENT = 5;

/** 앱 화면에 보이는 최근 배포. */
export const recentQuery = (app: number) =>
  queryOptions({
    queryKey: [...appsQuery.queryKey, 'recent', app],
    queryFn: ({ signal }) => listDeployments({ app, status: null }, { limit: RECENT }, signal),
    refetchInterval: (query) => pollInterval(query, true),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });

export function useMoreDeployments() {
  const client = useQueryClient();
  const toast = useToast();
  return useMutation({
    // 읽는 사이 조건을 바꿔도 그 조건의 목록에만 잇도록 조건을 함께 넘긴다.
    mutationFn: ({ filter, before }: { filter: DeploymentFilter; before: number }) =>
      listDeployments(filter, { before }),
    onSuccess: (page, { filter, before }) =>
      client.setQueryData<History>(historyKey(filter), (seen) =>
        // 읽는 사이 목록이 새로 시작됐으면 이어 붙이지 않는다.
        seen?.next_before === before
          ? {
              deployments: [...seen.deployments, ...page.deployments],
              next_before: page.next_before,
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

const deploymentKey = (id: number | null) => [...appsQuery.queryKey, 'deployment', id] as const;

export const deploymentQuery = (client: QueryClient, id: number | null) =>
  queryOptions({
    queryKey: deploymentKey(id),
    queryFn: ({ signal }) => (id === null ? null : getDeployment(id, signal)),
    // 새 배포가 들어오면 마지막 배포가 아니게 되므로 끝난 배포도 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, query.state.data !== null),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
    placeholderData: untilRead(client, deploymentKey(id), () => seenDeployment(client, id)),
  });

/** 앱 목록과 배포 이력에서 이미 읽은 배포. 여러 곳에 있으면 가장 나중에 읽은 것이다. */
function seenDeployment(client: QueryClient, id: number | null): DeploymentDetail | undefined {
  const lists = client
    .getQueryCache()
    .findAll({ queryKey: appsQuery.queryKey })
    .sort((a, b) => b.state.dataUpdatedAt - a.state.dataUpdatedAt);
  for (const { queryKey, state } of lists) {
    const kind = queryKey[1];
    const found =
      kind === undefined
        ? lastDeployments(state.data as Apps | undefined).find((each) => each.id === id)
        : kind === 'history' || kind === 'recent'
          ? (state.data as DeploymentPage | undefined)?.deployments.find((each) => each.id === id)
          : undefined;
    // 마지막 배포인지는 상세를 읽어야 안다.
    if (found) return { ...found, latest: false, serving_version: null };
  }
}

const lastDeployments = (list: Apps | undefined): HistoryDeployment[] =>
  (list?.apps ?? []).flatMap(({ id, name, branch, repository, last_deployment: last }) =>
    last
      ? [
          {
            ...last,
            app: { id, name, branch, repository_url: repository.html_url },
            serving: false,
          },
        ]
      : [],
  );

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

/** 배포의 빌드 로그. 받은 조각 뒤만 읽어 잇고, 다시 빌드했으면 처음부터 읽는다. */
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
