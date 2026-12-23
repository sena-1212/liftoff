import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query';
import { ApiError, createApp, getApp, listBranches, type NewApp } from '../api';
import { readListing } from '../listing';
import { appsQuery, GITHUB } from '../queries';

// 가져오기 화면에서만 쓰는 요청이라, 첫 화면 묶음에 넣지 않고 이 화면 파일과 함께 받는다.

export const branchesQuery = (fullName: string) =>
  queryOptions({
    queryKey: ['github', 'branches', fullName],
    queryFn: (context) =>
      readListing(context, (page, signal) => listBranches(fullName, page, signal)),
    ...GITHUB,
  });

/**
 * 보낸 요청이 처리됐는지 알 수 없는 오류. 응답을 받지 못했거나(연결이 끊김·시간 초과),
 * 서버가 아닌 곳(프록시 등)이 5xx로 끊어 서버가 준 오류 코드가 없는 경우다.
 */
export function isOutcomeUnknown(error: unknown): boolean {
  return !(error instanceof ApiError) || (error.status >= 500 && error.code === undefined);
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
      // 상한 때문에 거절됐으면 화면이 아는 앱 수와 빌드 시간이 예전 것이다.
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

/** 만들기 확인의 결과. 보낸 저장소·브랜치·포트·준비 확인 경로가 모두 같은 앱이 있으면 만들어진 것이다. */
export type CreateCheck = 'created' | 'absent' | 'other';

/** 만들기 응답을 받지 못했을 때, 서버에 그 이름의 내 앱이 있는지 물어 결과를 가린다. */
export function useCheckCreate() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (sent: NewApp): Promise<CreateCheck> => {
      const found = await getApp(sent.name);
      if (!found) return 'absent';
      // 보낸 내용과 모두 같은 앱이어야 방금 보낸 요청으로 만들어진 것이다. 포트나 경로가 다르면
      // 다른 설정으로 다시 가져오려는 것이라, 만들어진 것으로 보면 새 설정이 적용되지 않는다.
      const same =
        found.repository.full_name.toLowerCase() === `${sent.owner}/${sent.repo}`.toLowerCase() &&
        found.branch === sent.branch &&
        found.port === sent.port &&
        found.health_path === sent.health_path;
      return same ? 'created' : 'other';
    },
    onSuccess: (result) =>
      result === 'created'
        ? client.invalidateQueries({ ...appsQuery, refetchType: 'all' })
        : undefined,
  });
}
