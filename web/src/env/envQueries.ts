import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  ApiError,
  type App,
  type EnvChange,
  type EnvVar,
  getEnv,
  isOutcomeUnknown,
  saveEnv,
} from '../api';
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

/** 이 변경이 반영된 목록인지. Secret은 값을 볼 수 없어 반영됐다고 보지 않는다. */
export const isApplied = (vars: EnvVar[], { set = [], unset = [] }: EnvChange): boolean =>
  set.every(({ name, value, secret }) =>
    vars.some((each) => each.name === name && !each.secret && !secret && each.value === value),
  ) && !vars.some(({ name }) => unset.includes(name));

/** 저장하거나 삭제한다. 응답만 끊겼을 수 있으면 목록을 읽어, 반영됐으면 성공으로 본다. */
async function changeEnv(app: Target, change: EnvChange): Promise<EnvVar[]> {
  try {
    return await saveEnv(app, change);
  } catch (error) {
    const vars = isOutcomeUnknown(error) && (await getEnv(app).catch(() => undefined));
    if (vars && isApplied(vars, change)) return vars;
    throw error;
  }
}

export function useSaveEnv(app: Target) {
  const client = useQueryClient();
  return useMutation({
    // 응답이 엇갈려 예전 값이 남지 않게, 같은 앱의 변경은 차례로 보낸다.
    scope: { id: `env-${app.id}` },
    // 보낸 비밀값이 끝난 요청의 기록에 남지 않게 한다.
    gcTime: 0,
    mutationFn: (change: EnvChange) => changeEnv(app, change),
    onSuccess: async (vars) => {
      await client.cancelQueries({ queryKey: envKey(app) });
      // 적용되지 않은 변경이 있는지는 앱 정보에 있다. 목록과 알림이 한 번에 바뀌게 먼저 읽는다.
      await client.invalidateQueries({ queryKey: [...appsQuery.queryKey, 'detail', app.name] });
      client.setQueryData(envKey(app), vars);
    },
    // 거절됐으면 다른 화면에서 바꾼 것일 수 있고, 결과를 모르면 이미 반영됐을 수 있다.
    onError: (error) => {
      const reread = client.invalidateQueries({ queryKey: appsQuery.queryKey });
      // 연결이 끊겼으면 오래 걸릴 수 있어 기다리지 않고 알린다.
      return isOutcomeUnknown(error) ? undefined : reread;
    },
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

const FAILED = {
  save: '저장하지 못했습니다. 다시 시도해 주세요.',
  delete: '삭제하지 못했습니다. 다시 시도해 주세요.',
};
const UNSURE = {
  save: '저장되었는지 알 수 없습니다. 다시 저장해 주세요.',
  delete: '삭제되었는지 알 수 없습니다. 목록에 남아 있으면 다시 삭제해 주세요.',
};

export function explainSave(error: Error, action: keyof typeof FAILED = 'save'): SaveFailure {
  const { code = '', envName } = error instanceof ApiError ? error : {};
  return {
    message: isOutcomeUnknown(error)
      ? UNSURE[action]
      : (ENV_ERRORS[code] ?? REFUSED[code] ?? FAILED[action]),
    name: envName || undefined,
    field: VALUE_CODES.includes(code) ? 'value' : 'name',
  };
}
