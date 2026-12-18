import {
  focusManager,
  keepPreviousData,
  MutationCache,
  type Query,
  QueryCache,
  QueryClient,
  queryOptions,
  useMutation,
  useQueryClient,
} from '@tanstack/react-query';
import {
  ApiError,
  type Apps,
  changeStatus,
  createApp,
  getMe,
  listApps,
  listBranches,
  listInstallations,
  listRepositories,
  listUsers,
  logout,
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

export const appsQuery = queryOptions({
  queryKey: ['apps'],
  queryFn: ({ signal }) => listApps(signal),
  refetchInterval: (query) => (isDeploying(query.state.data) ? 5_000 : false),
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

export function createQueryClient(): QueryClient {
  // 로그인이 끝났거나 관리자가 아니게 되면 내 정보를 다시 읽어, 맞는 화면으로 옮긴다.
  const recheckMe = (error: Error) => {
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
      onError: (error) => {
        recheckMe(error);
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
      client.removeQueries({ queryKey: ['users'] });
      client.removeQueries(appsQuery);
      client.removeQueries({ queryKey: ['github'] });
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
      if (error instanceof ApiError && error.code === 'app_limit_reached') {
        client.invalidateQueries(appsQuery);
      }
    },
  });
}
