import { keepPreviousData, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { changeStatus, listUsers, type Status, type StatusAction, type User } from '../api';

// 사용자 화면에서만 쓰는 요청이라, 첫 화면 묶음에 넣지 않고 이 화면 파일과 함께 받는다.

export const usersQuery = (status: Status, page: number) =>
  queryOptions({
    queryKey: ['users', status, page],
    queryFn: ({ signal }) => listUsers(status, page, signal),
    placeholderData: keepPreviousData,
  });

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
