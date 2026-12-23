import { keepPreviousData, queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { changeStatus, listUsers, type Status, type StatusAction, type User } from '../api';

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
    // 목록을 다시 읽을 때까지 진행 중으로 두어 버튼을 다시 누르지 못하게 한다.
    onSettled: () => client.invalidateQueries({ queryKey: ['users'] }),
  });
}
