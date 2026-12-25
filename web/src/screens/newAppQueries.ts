import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { ApiError, type App, createApp, getApp, listBranches, type NewApp } from '../api';
import { readListing } from '../listing';
import { appsQuery, GITHUB } from '../queries';

export const branchesQuery = (fullName: string) =>
  queryOptions({
    queryKey: ['github', 'branches', fullName],
    queryFn: (context) =>
      readListing(context, (page, signal) => listBranches(fullName, page, signal)),
    ...GITHUB,
  });

/** 요청이 처리됐는지 알 수 없는 오류. 응답이 없거나, 프록시 등이 5xx로 끊어 오류 코드가 없다. */
export function isOutcomeUnknown(error: unknown): boolean {
  return !(error instanceof ApiError) || (error.status >= 500 && error.code === undefined);
}

/** 진행 중인지 다른 곳에서도 `useIsMutating`으로 본다. */
export const CREATE_APP_KEY = ['apps', 'create'];

export function useCreateApp() {
  const client = useQueryClient();
  return useMutation({
    mutationKey: CREATE_APP_KEY,
    // 보낸 비밀값이 끝난 요청의 기록에 남지 않게 한다.
    gcTime: 0,
    mutationFn: (app: NewApp) => createApp(app),
    // 목록을 다 읽은 뒤에 끝나, 첫 화면에 새 앱이 바로 보인다.
    onSuccess: () => client.invalidateQueries({ ...appsQuery, refetchType: 'all' }),
    onError: (error) => {
      // 결과를 모르거나 상한으로 거절됐으면 화면이 아는 값이 예전 것일 수 있다.
      const code = error instanceof ApiError ? error.code : undefined;
      if (
        isOutcomeUnknown(error) ||
        code === 'app_limit_reached' ||
        code === 'build_minutes_exhausted'
      ) {
        client.invalidateQueries(appsQuery);
      }
    },
  });
}

/** 앱을 만들며 시작한 배포의 ID. 그 뒤에 다른 배포가 있었으면 없다. */
export const firstDeployment = ({ last_deployment: last }: App): number | undefined =>
  last?.trigger === 'app_create' ? last.id : undefined;

/** 보낸 요청의 내용. 환경 변수를 넣은 순서는 보지 않는다. */
export const contentOf = ({ env = [], ...app }: NewApp): string =>
  JSON.stringify([app, env.toSorted((a, b) => (a.name < b.name ? -1 : 1))]);

export interface CreateCheck {
  result: 'created' | 'absent' | 'other';
  deploymentId?: number;
}

interface CheckInput {
  sent: NewApp;
  isOther: boolean;
}

/** 만들기 응답을 받지 못했을 때, 서버에 그 이름의 내 앱이 있는지 물어 결과를 가린다. `isOther`면 있어도 다른 앱으로 본다. */
export function useCheckCreate() {
  const client = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async ({ sent, isOther }: CheckInput): Promise<CreateCheck> => {
      const found = await getApp(sent.name);
      if (!found) return { result: 'absent' };
      // 포트나 경로가 다르면 다른 설정으로 다시 가져오려는 것이라 만들어진 것으로 보지 않는다.
      const same =
        !isOther &&
        found.repository.full_name.toLowerCase() === `${sent.owner}/${sent.repo}`.toLowerCase() &&
        found.branch === sent.branch &&
        found.port === sent.port &&
        found.health_path === sent.health_path;
      return same
        ? { result: 'created', deploymentId: firstDeployment(found) }
        : { result: 'other' };
    },
    onSuccess: ({ result }) =>
      result === 'created'
        ? client.invalidateQueries({ ...appsQuery, refetchType: 'all' })
        : undefined,
  });
}
