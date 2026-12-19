import {
  focusManager,
  keepPreviousData,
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
  type Apps,
  changeStatus,
  createApp,
  getApp,
  getMe,
  isOutcomeUnknown,
  listApps,
  listBranches,
  listInstallations,
  listRepositories,
  listUsers,
  logout,
  type Me,
  type NewApp,
  type Status,
  type StatusAction,
  type User,
} from './api';

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: ({ signal }) => getMe(signal),
});

export const usersQuery = (status: Status, page: number) =>
  queryOptions({
    queryKey: ['users', status, page],
    queryFn: ({ signal }) => listUsers(status, page, signal),
    placeholderData: keepPreviousData,
  });

/** 배포가 끝나지 않은 앱이 있으면 결과가 나올 때까지 다시 읽는다. */
const IN_PROGRESS = new Set(['queued', 'running', 'verifying']);
export const isDeploying = (apps: Apps | undefined) =>
  apps?.apps.some(({ last_deployment: last }) => last && IN_PROGRESS.has(last.status)) ?? false;

/** 같은 조회가 이어서 실패한 횟수. 성공하면 지운다. */
const failures = new WeakMap<object, number>();

const POLL_MS = 5_000;
const POLL_MAX_MS = 60_000;

/** 서버가 정한 다시 할 수 있는 시각까지 남은 시간. 없으면 0이다. */
const retryWait = ({ state }: Pick<Query, 'state'>): number =>
  state.error instanceof ApiError && state.error.retryAt
    ? Math.max(0, state.error.retryAt.getTime() - Date.now())
    : 0;

export const appsQuery = queryOptions({
  queryKey: ['apps'],
  queryFn: ({ signal }) => listApps(signal),
  // 실패가 이어지면 간격을 두 배씩 늘리고, 서버가 기다리라고 한 동안(429 등)은 부르지 않는다.
  refetchInterval: (query) =>
    isDeploying(query.state.data)
      ? Math.max(Math.min(POLL_MS * 2 ** (failures.get(query) ?? 0), POLL_MAX_MS), retryWait(query))
      : false,
  refetchOnWindowFocus: (query) => retryWait(query) === 0,
  refetchOnReconnect: (query) => retryWait(query) === 0,
});

// 실패하면 사용자가 다시 시도할 때까지 GitHub를 부르지 않는다.
const GITHUB = {
  retry: false,
  refetchOnWindowFocus: (query: Pick<Query, 'state'>) => query.state.status !== 'error',
  refetchOnReconnect: (query: Pick<Query, 'state'>) => query.state.status !== 'error',
} as const;

export const installationsQuery = queryOptions({
  queryKey: ['github', 'installations'],
  queryFn: ({ signal }) => listInstallations(signal),
  ...GITHUB,
});

export const repositoriesQuery = (installationId: number) =>
  queryOptions({
    queryKey: ['github', 'repositories', installationId],
    queryFn: ({ signal }) => listRepositories(installationId, signal),
    ...GITHUB,
  });

export const branchesQuery = (fullName: string) =>
  queryOptions({
    queryKey: ['github', 'branches', fullName],
    queryFn: ({ signal }) => listBranches(fullName, signal),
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
  const client: QueryClient = new QueryClient({
    queryCache: new QueryCache({
      onSuccess: (_, query) => failures.delete(query),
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

  // 다른 사람으로 바뀌었거나 로그아웃되면, 앞사람의 목록이 새 사람의 화면에 남지 않게 한다.
  let identity: string | null | undefined;
  client.getQueryCache().subscribe((event) => {
    const { query } = event as { query: Query };
    if (event.type !== 'updated' || event.action.type !== 'success') return;
    if (query.queryKey[0] !== meQuery.queryKey[0]) return;
    const next = (query.state.data as Me | null | undefined)?.login ?? null;
    const previous = identity;
    identity = next;
    if (previous !== undefined && previous !== next) clearPrivateData(client);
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

export function useChangeStatus(
  user: User,
  action: StatusAction,
  callbacks: { onSuccess: () => Promise<void>; onError: (error: Error) => void },
) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => changeStatus(user.id, action),
    onSuccess: callbacks.onSuccess,
    onError: callbacks.onError,
    // 목록을 다시 읽을 때까지 진행 중으로 두어, 처리한 사용자의 버튼을 다시 누르지 못하게 한다.
    onSettled: () => client.invalidateQueries({ queryKey: ['users'] }),
  });
}

/** 앱 만들기 요청. 진행 중인지는 `useIsMutating({ mutationKey })`로 다른 곳에서도 본다. */
export const CREATE_APP_KEY = ['apps', 'create'];

export function useCreateApp() {
  const client = useQueryClient();
  return useMutation({
    mutationKey: CREATE_APP_KEY,
    mutationFn: (app: NewApp) => createApp(app),
    // 목록을 다 읽은 뒤에 끝나, 첫 화면에 새 앱이 바로 보인다.
    onSuccess: () => client.invalidateQueries({ ...appsQuery, refetchType: 'all' }),
    onError: (error) => {
      // 결과를 모를 때도 목록을 다시 읽어 둔다. 만들어졌다면 첫 화면에 이미 보인다.
      if (
        isOutcomeUnknown(error) ||
        (error instanceof ApiError && error.code === 'app_limit_reached')
      ) {
        client.invalidateQueries(appsQuery);
      }
    },
  });
}

/** 만들기 확인의 결과. 같은 저장소의 앱이 있으면 만들어진 것이다. */
export type CreateCheck = 'created' | 'absent' | 'other';

/** 만들기 응답을 받지 못했을 때, 서버에 그 이름의 내 앱이 있는지 물어 결과를 가린다. */
export function useCheckCreate() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (sent: NewApp): Promise<CreateCheck> => {
      const found = await getApp(sent.name);
      if (!found) return 'absent';
      const same =
        found.repository.full_name.toLowerCase() === `${sent.owner}/${sent.repo}`.toLowerCase();
      return same ? 'created' : 'other';
    },
    onSuccess: (result) =>
      result === 'created'
        ? client.invalidateQueries({ ...appsQuery, refetchType: 'all' })
        : undefined,
  });
}
