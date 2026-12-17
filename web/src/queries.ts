import {
  focusManager,
  type InfiniteData,
  infiniteQueryOptions,
  MutationCache,
  QueryCache,
  QueryClient,
  queryOptions,
  useMutation,
  useQueryClient,
} from '@tanstack/react-query';
import {
  ApiError,
  changeStatus,
  getMe,
  listUsers,
  logout,
  type Status,
  type StatusAction,
  type User,
  type UserPage,
} from './api';

export const meQuery = queryOptions({
  queryKey: ['me'],
  queryFn: ({ signal }) => getMe(signal),
});

export const usersQuery = (status: Status) =>
  infiniteQueryOptions({
    queryKey: ['users', status],
    queryFn: ({ pageParam, signal }) => listUsers(status, pageParam, signal),
    initialPageParam: null as number | null,
    getNextPageParam: (page) => page.next,
  });

export function createQueryClient(): QueryClient {
  // 로그인이 끝났거나 관리자가 아니게 되면 내 정보를 다시 읽어, 맞는 화면으로 옮긴다.
  const recheckMe = (error: Error) => {
    if (error instanceof ApiError && (error.status === 401 || error.status === 403)) {
      client.invalidateQueries(meQuery);
    }
  };
  const client: QueryClient = new QueryClient({
    queryCache: new QueryCache({ onError: recheckMe }),
    mutationCache: new MutationCache({ onError: recheckMe }),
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
      client.setQueryData(meQuery.queryKey, null);
      onLoggedOut();
    },
  });
}

export function useChangeStatus(
  user: User,
  action: StatusAction,
  callbacks: { onSuccess: () => void; onError: (error: Error) => void },
) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: () => changeStatus(user.id, action),
    onSuccess: () => {
      client.setQueryData<InfiniteData<UserPage, number | null>>(
        usersQuery(user.status).queryKey,
        (data) =>
          data && {
            ...data,
            pages: data.pages.map((page) => ({
              ...page,
              users: page.users.filter(({ id }) => id !== user.id),
            })),
          },
      );
      callbacks.onSuccess();
    },
    onError: callbacks.onError,
    onSettled: () => {
      client.invalidateQueries({ queryKey: ['users'] });
    },
  });
}
