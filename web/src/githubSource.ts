import { type QueryClient, type QueryKey, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import type { Installation } from './api';
import { GITHUB_FRESH_MS } from './listing';
import { installationsQuery, repositoriesQuery } from './queries';

// 미리 읽기도 쓰므로 가져오기 화면 코드와 나눠 둔다.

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

/** 처음 보일 계정. 새로 연결한 계정, 보던 계정 순서로 고른다. */
export function firstAccount(list: Installation[], seen: Seen | null): Installation | undefined {
  const added = seen && list.find((each) => !seen.all.includes(each.id));
  return added ?? list.find((each) => each.id === seen?.account) ?? list[0];
}

/** 스치기만 하면 부르지 않는다(React Router와 같은 값). */
const HOVER_DELAY = 100;

function recentlyFailed(client: QueryClient, queryKey: QueryKey): boolean {
  const state = client.getQueryState(queryKey);
  return state?.status === 'error' && Date.now() - state.errorUpdatedAt < GITHUB_FRESH_MS;
}

async function prefetch(client: QueryClient): Promise<void> {
  // 실패했으면 한동안 다시 부르지 않는다.
  if (recentlyFailed(client, installationsQuery.queryKey)) return;
  const { items: installations } = await client.query(installationsQuery);
  const account = firstAccount(installations, readSeen());
  if (!account) return;
  const repositories = repositoriesQuery(account.id);
  if (recentlyFailed(client, repositories.queryKey)) return;
  await client.query(repositories);
}

/**
 * 가져오기 화면이 처음 보일 목록을 미리 읽는 버튼 이벤트. 실패는 무시한다.
 * `onIntent`는 읽기를 시작할 때 함께 부른다.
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
