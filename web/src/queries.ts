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
import { readListing } from './listing';

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: ({ signal }) => getMe(signal),
});

/** 배포가 끝나지 않았거나 일시 중지·재개·삭제가 처리 중인 앱이 있으면 결과가 나올 때까지 다시 읽는다. */
const IN_PROGRESS = new Set(['queued', 'running', 'verifying']);
const SETTLING = new Set(['taking_down', 'restoring', 'deleting']);
export const isChanging = (apps: Pick<App, 'state' | 'last_deployment'>[] | undefined) =>
  apps?.some(
    ({ state, last_deployment: last }) =>
      SETTLING.has(state) || (last && IN_PROGRESS.has(last.status)),
  ) ?? false;

/** 앱 목록에서 같은 ID의 앱을 서버가 돌려준 바뀐 앱으로 바꾼다. 목록을 아직 읽지 않았으면 그대로 둔다. */
export function replaceApp<L extends { apps: { id: number }[] }>(
  list: L | undefined,
  changed: L['apps'][number],
): L | undefined {
  return (
    list && { ...list, apps: list.apps.map((each) => (each.id === changed.id ? changed : each)) }
  );
}

/** 같은 조회가 이어서 실패한 횟수. 성공하면 지운다. */
const failures = new WeakMap<object, number>();

const POLL_MS = 5_000;
const POLL_MAX_MS = 60_000;

/** 서버가 정한 다시 할 수 있는 시각까지 남은 시간. 없으면 0이다. */
const retryWait = ({ state }: Pick<Query, 'state'>): number =>
  state.error instanceof ApiError && state.error.retryAt
    ? Math.max(0, state.error.retryAt.getTime() - Date.now())
    : 0;

export const isNotWaiting = (query: Pick<Query, 'state'>) => retryWait(query) === 0;

/** 다시 읽을 간격. 실패가 이어지면 두 배씩 늘리고, 서버가 기다리라고 한 동안(429 등)은 부르지 않는다. */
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

/** 읽은 GitHub 목록은 이 시간 안에는 새로 읽지 않는다. 미리 읽기와 화면이 같은 값을 쓴다. */
export const GITHUB_FRESH_MS = 30_000;

// 창으로 돌아오면 GitHub에서 권한을 바꾸고 온 것일 수 있어 신선해도 다시 읽는다. 실패한 뒤에는 누를 때만 읽는다.
const refetchUnlessFailed = (query: Pick<Query, 'state'>) =>
  query.state.status !== 'error' && 'always';

export const GITHUB = {
  // 실패하면 사용자가 다시 시도할 때까지 GitHub를 부르지 않는다.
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

/** 내 정보 밖의 조회는 모두 로그인한 사람의 것이다. 읽던 중이던 것은 취소되고, 늦게 온 응답은 버려진다. */
function clearPrivateData(client: QueryClient): void {
  client.removeQueries({ predicate: ({ queryKey }) => queryKey[0] !== meQuery.queryKey[0] });
}

export function createQueryClient(): QueryClient {
  // 로그인이 끝났거나 관리자가 아니게 되면 내 정보를 다시 읽어, 맞는 화면으로 옮긴다.
  // 내 정보를 확인하다 받은 오류는 확인을 다시 부르지 않는다. 그러면 막힌 동안 계속 되풀이한다.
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
        // 다른 사람으로 바뀌었거나 로그아웃되면, 앞사람의 목록이 새 사람의 화면에 남지 않게 한다.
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
      // 오프라인이어도 바로 보내 실패를 보인다. 기본값은 연결될 때까지 미뤄 두었다가,
      // 다른 관리자가 이미 처리했을 수 있는데도 다시 연결되면 사용자가 모르는 새 실행한다.
      mutations: { networkMode: 'always' },
    },
  });

  return client;
}

/** 기본값은 탭을 바꿀 때만 다시 확인한다. 다른 창에 다녀왔을 때도 확인하게 한다. */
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
      // 늦게 도착한 이전 응답이 로그인한 화면을 되살리지 않게 한다.
      await client.cancelQueries();
      clearPrivateData(client);
      client.setQueryData(meQuery.queryKey, null);
      onLoggedOut();
    },
  });
}
