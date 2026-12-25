import {
  focusManager,
  MutationCache,
  type Query,
  QueryCache,
  QueryClient,
  type QueryKey,
  queryOptions,
  useMutation,
  useQueryClient,
} from '@tanstack/react-query';
import {
  ApiError,
  type App,
  getMe,
  listApps,
  listInstallations,
  listRepositories,
  logout,
  type Me,
} from './api';
import { GITHUB_FRESH_MS, readListing } from './listing';
import { appStatus, deploymentStatus } from './status';

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: ({ signal }) => getMe(signal),
});

/** 상태가 진행 중인 앱이나 배포가 있는지. 있으면 결과가 나올 때까지 다시 읽는다. */
export const isChanging = (apps: App[] | undefined): boolean =>
  apps?.some(
    (app) =>
      appStatus(app).inProgress ||
      (app.last_deployment && deploymentStatus(app.last_deployment.status).inProgress),
  ) ?? false;

/**
 * 처음 읽는 동안에만 먼저 보일 값. 읽지 못한 뒤에는 다시 읽는 동안에도 보이지 않는다.
 * 조회에 저장하지 않으므로 답이 오면 바로 바뀐다.
 */
export const untilRead =
  <T>(client: QueryClient, queryKey: QueryKey, find: () => T | undefined) =>
  (): T | undefined =>
    client.getQueryState(queryKey)?.errorUpdatedAt ? undefined : find();

/** 목록에서 같은 ID의 앱을 바뀐 앱으로 바꾼다. */
export function replaceApp<L extends { apps: { id: number }[] }>(
  list: L | undefined,
  changed: L['apps'][number],
): L | undefined {
  return (
    list && { ...list, apps: list.apps.map((each) => (each.id === changed.id ? changed : each)) }
  );
}

/** 같은 조회가 이어서 실패한 횟수. */
const failures = new WeakMap<object, number>();

const POLL_MS = 5_000;
const POLL_MAX_MS = 60_000;

/** 서버가 정한 다시 할 수 있는 시각까지 남은 시간. */
const retryWait = ({ state }: Pick<Query, 'state'>): number =>
  state.error instanceof ApiError && state.error.retryAt
    ? Math.max(0, state.error.retryAt.getTime() - Date.now())
    : 0;

export const isNotWaiting = (query: Pick<Query, 'state'>) => retryWait(query) === 0;

/** 다시 읽을 간격. 실패가 이어지면 두 배씩 늘리고, 서버가 기다리라고 한 동안은 부르지 않는다. */
export const pollInterval = (query: Pick<Query, 'state'>, changing: boolean): number | false =>
  changing
    ? Math.max(Math.min(POLL_MS * 2 ** (failures.get(query) ?? 0), POLL_MAX_MS), retryWait(query))
    : false;

export const appsQuery = queryOptions({
  queryKey: ['apps'],
  queryFn: ({ signal }) => listApps(signal),
  refetchInterval: (query) => pollInterval(query, isChanging(query.state.data?.apps)),
  refetchOnWindowFocus: isNotWaiting,
  refetchOnReconnect: isNotWaiting,
});

// GitHub에서 권한을 바꾸고 온 것일 수 있어 신선해도 다시 읽는다. 실패한 뒤에는 누를 때만 읽는다.
const refetchUnlessFailed = (query: Pick<Query, 'state'>) =>
  query.state.status !== 'error' && 'always';

export const GITHUB = {
  retry: false,
  // 읽다가 멈춘 목록은 다시 열 때 이어 읽는다.
  staleTime: ({ state }: Pick<Query, 'state'>) =>
    (state.data as { isComplete: boolean } | undefined)?.isComplete === false ? 0 : GITHUB_FRESH_MS,
  refetchOnWindowFocus: refetchUnlessFailed,
  refetchOnReconnect: refetchUnlessFailed,
} as const;

export const installationsQuery = queryOptions({
  queryKey: ['github', 'installations'],
  queryFn: (context) => readListing(context, listInstallations),
  ...GITHUB,
});

export const repositoriesQuery = (installationId: number) =>
  queryOptions({
    queryKey: ['github', 'repositories', installationId],
    queryFn: (context) =>
      readListing(context, (page, signal) => listRepositories(installationId, page, signal)),
    ...GITHUB,
  });

/** 로그인한 사람의 조회를 모두 지운다. 읽던 것은 취소되고 늦게 온 응답은 버려진다. */
function clearPrivateData(client: QueryClient): void {
  client.removeQueries({ predicate: ({ queryKey }) => queryKey[0] !== meQuery.queryKey[0] });
}

export function createQueryClient(): QueryClient {
  // 로그인이 끝났거나 관리자가 아니게 되면 내 정보를 다시 읽는다.
  // 내 정보의 오류에는 다시 부르지 않아 되풀이하지 않는다.
  const recheckMe = (error: Error, query?: { queryKey: QueryKey }) => {
    if (query?.queryKey[0] === meQuery.queryKey[0]) return;
    if (error instanceof ApiError && (error.status === 401 || error.status === 403)) {
      client.invalidateQueries(meQuery);
    }
  };
  // 보던 것이 GitHub에서 없어졌으면 그것이 있던 목록을 다시 읽는다.
  const rereadParent = (error: Error) => {
    if (!(error instanceof ApiError)) return;
    if (error.code === 'installation_not_found') client.invalidateQueries(installationsQuery);
    if (error.code === 'repository_not_found') {
      client.invalidateQueries({ queryKey: ['github', 'repositories'] });
    }
    if (error.code === 'branch_not_found')
      client.invalidateQueries({ queryKey: ['github', 'branches'] });
  };
  let identity: string | null | undefined;
  const client: QueryClient = new QueryClient({
    queryCache: new QueryCache({
      onSuccess: (data, query) => {
        failures.delete(query);
        // 앞사람의 목록이 새 사람의 화면에 남지 않게 한다.
        if (query.queryKey[0] !== meQuery.queryKey[0]) return;
        const next = (data as Me | null)?.login ?? null;
        const previous = identity;
        identity = next;
        if (previous !== undefined && previous !== next) clearPrivateData(client);
      },
      onError: (error, query) => {
        failures.set(query, (failures.get(query) ?? 0) + 1);
        recheckMe(error, query);
        rereadParent(error);
      },
    }),
    mutationCache: new MutationCache({
      onError: (error) => {
        recheckMe(error);
        rereadParent(error);
      },
    }),
    defaultOptions: {
      queries: {
        retry: (count, error) => count < 1 && !(error instanceof ApiError && error.status < 500),
      },
      // 기본값은 오프라인에서 미뤄 둔 요청을 다시 연결될 때 사용자 모르게 실행한다.
      mutations: { networkMode: 'always' },
    },
  });

  return client;
}

/** 기본값은 탭을 바꿀 때만 확인한다. 다른 창에 다녀왔을 때도 확인하게 한다. */
export function refetchOnWindowReturn(): void {
  focusManager.setEventListener((handleFocus) => {
    const onReturn = () => handleFocus();
    window.addEventListener('visibilitychange', onReturn);
    window.addEventListener('focus', onReturn);
    return () => {
      window.removeEventListener('visibilitychange', onReturn);
      window.removeEventListener('focus', onReturn);
    };
  });
}

export function useLogout(onLoggedOut: () => void) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: logout,
    onSuccess: async () => {
      // 늦게 도착한 응답이 로그인한 화면을 되살리지 않게 한다.
      await client.cancelQueries();
      clearPrivateData(client);
      client.setQueryData(meQuery.queryKey, null);
      onLoggedOut();
    },
  });
}
