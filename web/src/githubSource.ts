import { type QueryClient, type QueryKey, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import type { Installation } from './api';
import { GITHUB_FRESH_MS } from './listing';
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

/** 마우스가 이만큼 머물러야 읽는다. 스치기만 하면 부르지 않는다(React Router와 같은 값). */
const HOVER_DELAY = 100;

function recentlyFailed(client: QueryClient, queryKey: QueryKey): boolean {
  const state = client.getQueryState(queryKey);
  return state?.status === 'error' && Date.now() - state.errorUpdatedAt < GITHUB_FRESH_MS;
}

async function prefetch(client: QueryClient): Promise<void> {
  // 읽은 목록은 화면이 같은 신선도로 이어 쓴다. 실패했어도 그동안은 다시 부르지 않는다.
  if (recentlyFailed(client, installationsQuery.queryKey)) return;
  const { items: installations } = await client.query(installationsQuery);
  const account = firstAccount(installations, readSeen());
  if (!account) return;
  const repositories = repositoriesQuery(account.id);
  if (recentlyFailed(client, repositories.queryKey)) return;
  await client.query(repositories);
}

/**
 * 가져오기 화면이 처음 보일 계정과 그 저장소 목록을 미리 읽는 버튼 이벤트.
 * 마우스는 잠시 머물면, 포커스와 터치는 바로 읽는다. 실패는 무시하고, 화면에 들어가면 그 화면이 알린다.
 * `onIntent`는 읽기를 시작할 때 함께 부른다. 화면 코드를 미리 받는 일처럼 버튼이 정할 일에 쓴다.
 */
export function usePrefetchSource(onIntent?: () => void) {
  const client = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const start = () => {
    clearTimeout(timer.current);
    onIntent?.();
    prefetch(client).catch(() => {});
  };
  return {
    onMouseEnter: () => {
      clearTimeout(timer.current);
      timer.current = setTimeout(start, HOVER_DELAY);
    },
    onMouseLeave: () => clearTimeout(timer.current),
    onFocus: start,
    onTouchStart: start,
  };
}
