import { useQueryClient } from '@tanstack/react-query';
import type { Installation } from './api';
import { installationsQuery, repositoriesQuery } from './queries';

// 가져오기 화면이 처음 보일 GitHub 계정. 첫 화면도 미리 읽을 때 쓰므로, 따로 받는 가져오기 화면 코드와 나눠 둔다.

export const SEEN_KEY = 'liftoff-github-accounts';

export interface Seen {
  account: number;
  all: number[];
}

export function readSeen(): Seen | null {
  try {
    const seen = JSON.parse(sessionStorage.getItem(SEEN_KEY) ?? 'null');
    return Array.isArray(seen?.all) ? seen : null;
  } catch {
    return null;
  }
}

/** 처음 보일 계정. GitHub에 다녀오면 새로 연결한 계정을, 없으면 보던 계정을 먼저 보인다. */
export function firstAccount(list: Installation[], seen: Seen | null): Installation | undefined {
  const added = seen && list.find((each) => !seen.all.includes(each.id));
  return added ?? list.find((each) => each.id === seen?.account) ?? list[0];
}

/** 미리 읽은 목록은 30초 동안 다시 부르지 않는다. 버튼 위를 여러 번 지나가도 GitHub를 한 번만 부른다. */
const PREFETCHED_FRESH = 30_000;

/**
 * 가져오기 화면이 처음 보일 계정과 그 저장소 목록을 미리 읽는다.
 * 실패는 무시하고, 화면에 들어가면 그 화면이 오류를 알린다.
 */
export function usePrefetchSource(): () => void {
  const client = useQueryClient();
  return () => {
    client
      .query({ ...installationsQuery, staleTime: PREFETCHED_FRESH })
      .then(({ installations }) => {
        const account = firstAccount(installations, readSeen());
        if (!account) return;
        return client.query({ ...repositoriesQuery(account.id), staleTime: PREFETCHED_FRESH });
      })
      .catch(() => {});
  };
}
