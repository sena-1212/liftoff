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
    // 응답이 엇갈려 예전 값이 남지 않게, 같은 앱의 변경은 차례로 보낸다.
    scope: { id: `env-${app.id}` },
    // 보낸 비밀값이 끝난 요청의 기록에 남지 않게 한다.
    gcTime: 0,
    mutationFn: (change: EnvChange) => saveEnv(app, change),
    onSuccess: async (vars) => {
      await client.cancelQueries({ queryKey: envKey(app) });
      // 적용되지 않은 변경이 있는지는 앱 정보에 있다. 목록과 알림이 한 번에 바뀌게 먼저 읽는다.
      await client.invalidateQueries({ queryKey: [...appsQuery.queryKey, 'detail', app.name] });
      client.setQueryData(envKey(app), vars);
    },
    // 거절됐으면 다른 화면에서 바꾼 것일 수 있다.
    onError: (error) =>
      error instanceof ApiError &&
      error.status < 500 &&
      client.invalidateQueries({ queryKey: appsQuery.queryKey }),
  });
}

const REFUSED: Record<string, string> = {
  approval_required: '승인이 취소되어 환경 변수를 바꿀 수 없습니다.',
  app_deleting: '삭제 중인 앱의 환경 변수는 바꿀 수 없습니다.',
  app_not_found: '앱을 찾을 수 없습니다.',
};

/** 값 칸에 보일 오류. 나머지는 이름 칸에 보인다. */
const VALUE_CODES = ['invalid_env_value', 'invalid_env_port'];

export interface SaveFailure {
  message: string;
  /** 거절된 변수와 그 칸. */
  name?: string;
  field: 'name' | 'value';
}

export function explainSave(error: Error): SaveFailure {
  const { code = '', envName } = error instanceof ApiError ? error : {};
  return {
    message: ENV_ERRORS[code] ?? REFUSED[code] ?? '저장하지 못했습니다. 다시 시도해 주세요.',
    name: envName || undefined,
    field: VALUE_CODES.includes(code) ? 'value' : 'name',
  };
}
