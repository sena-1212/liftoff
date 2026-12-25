import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { ApiError, type App, type EnvChange, getEnv, saveEnv } from '../api';
import { appsQuery, isNotWaiting } from '../queries';
import { ENV_ERRORS } from './envText';

type Target = Pick<App, 'name' | 'id'>;

const envKey = (app: Target) => [...appsQuery.queryKey, 'env', app.id] as const;

export const envQuery = (app: Target) =>
  queryOptions({
    queryKey: envKey(app),
    queryFn: ({ signal }) => getEnv(app, signal),
    refetchOnWindowFocus: isNotWaiting,
    refetchOnReconnect: isNotWaiting,
  });

export function useSaveEnv(app: Target) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (change: EnvChange) => saveEnv(app, change),
    onSuccess: async (vars) => {
      await client.cancelQueries({ queryKey: envKey(app) });
      client.setQueryData(envKey(app), vars);
      // 적용되지 않은 변경이 있는지는 앱 정보에 있다.
      return client.invalidateQueries({ queryKey: [...appsQuery.queryKey, 'detail', app.name] });
    },
  });
}

/** 저장하지 못한 이유. 변수 하나의 문제면 그 이름도 함께 준다. */
export function explainSave(error: Error): { name?: string; message: string } {
  if (error instanceof ApiError && error.code) {
    const { code, envName: name } = error;
    if (Object.hasOwn(ENV_ERRORS, code)) return { name, message: ENV_ERRORS[code] ?? '' };
    if (code === 'approval_required')
      return { message: '승인이 취소되어 환경 변수를 바꿀 수 없습니다.' };
    if (code === 'app_deleting') return { message: '삭제 중인 앱의 환경 변수는 바꿀 수 없습니다.' };
    if (code === 'app_not_found') return { message: '앱을 찾을 수 없습니다.' };
  }
  return { message: '저장하지 못했습니다. 다시 시도해 주세요.' };
}
