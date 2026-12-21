import { keepPreviousData, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  type AdminApp,
  type AdminAppFilter,
  type AdminAppPage,
  listAdminApps,
  restoreApp,
  takeDownApp,
} from '../api';
import { isChanging, isNotWaiting, pollInterval, replaceApp } from '../queries';

// 관리 화면에서만 쓰는 요청이라, 첫 화면 묶음에 넣지 않고 이 화면 파일과 함께 받는다.

export const adminAppsQuery = (filter: AdminAppFilter, page: number) =>
  queryOptions({
    queryKey: ['admin', 'apps', filter, page],
    queryFn: ({ signal }) => listAdminApps(filter, page, signal),
    placeholderData: keepPreviousData,
    // 일시 중지하거나 재개하는 중인 앱이 있으면 끝날 때까지 다시 읽는다.
    refetchInterval: (query) => pollInterval(query, isChanging(query.state.data?.apps)),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });

// target은 관리자가 확인창을 열 때 본 앱이다. 목록이 그사이 새로 읽혀도 그때의 ID와 버전으로 보내,
// 다른 관리자가 바꾼 상태를 덮지 않고 409로 알린다.
export type AppAction = { target: AdminApp } & (
  | { type: 'takedown'; reason: string }
  | { type: 'restore' }
);

export function useChangeApp(callbacks: {
  onSuccess: (changed: AdminApp) => Promise<void>;
  onError: (error: Error) => void;
}) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (action: AppAction) =>
      action.type === 'takedown'
        ? takeDownApp(action.target, action.reason)
        : restoreApp(action.target),
    onSuccess: async (changed: AdminApp) => {
      // 목록을 다시 읽다 실패해도 바뀐 상태가 보이고, 처리 중이면 계속 다시 읽는다.
      // 요청 전에 출발한 조회가 늦게 도착해 이 상태를 덮지 않게 먼저 멈춘다.
      await client.cancelQueries({ queryKey: ['admin', 'apps'] });
      client.setQueriesData<AdminAppPage>({ queryKey: ['admin', 'apps'] }, (page) =>
        replaceApp(page, changed),
      );
      return callbacks.onSuccess(changed);
    },
    onError: callbacks.onError,
    // 목록을 다시 읽을 때까지 진행 중으로 두어, 처리한 앱의 버튼을 다시 누르지 못하게 한다.
    // 주인의 목록도 바뀌므로 함께 다시 읽는다.
    onSettled: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: ['admin', 'apps'] }),
        client.invalidateQueries({ queryKey: ['apps'] }),
      ]),
  });
}
