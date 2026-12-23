import type { QueryFunctionContext } from '@tanstack/react-query';

/** 목록의 한 쪽. `last`는 지금 아는 마지막 쪽 번호이고, `total`은 전체 개수를 아는 목록에만 있다. */
export interface ListPage<T> {
  items: T[];
  last: number;
  total?: number;
}

/** 쪽을 이어 읽은 목록. 다 읽기 전에는 읽은 것만 있고 `isComplete`가 거짓이다. */
export interface Listing<P extends ListPage<unknown>> {
  items: P['items'];
  total: number | undefined;
  /** 이번에 읽은 개수. `items`에는 아직 다시 읽지 않은 보던 것도 있어 더 많을 수 있다. */
  loaded: number;
  isComplete: boolean;
  /** 쪽 번호 순서. 아직 읽지 않은 쪽은 비어 있다. */
  pages: (P | undefined)[];
}

/** 읽은 GitHub 목록은 이 시간 안에는 새로 읽지 않는다. 미리 읽기와 화면이 같은 값을 쓴다. */
export const GITHUB_FRESH_MS = 30_000;
/** 함께 읽는 쪽의 수. 차례로 읽으면 큰 조직의 목록이 너무 오래 걸린다. */
const AT_ONCE = 5;
/** 읽는 중에 개수가 바뀌어 처음부터 다시 읽는 횟수. 계속 바뀌는 목록에서 끝없이 요청하지 않게 한다. */
const MAX_RESTARTS = 3;

const lastOf = (pages: Listing<ListPage<unknown>>['pages']) =>
  pages.reduce((last, page) => Math.max(last, page?.last ?? 1), 1);

const keyOf = (item: string | { id: number }) => (typeof item === 'string' ? item : item.id);

/** `shown`은 보던 것이다. 다 읽기 전에는 아직 다시 읽지 않은 것도 남겨, 고른 것이 사라지지 않게 한다. */
function toListing<T extends string | { id: number }, P extends ListPage<T>>(
  pages: (P | undefined)[],
  shown: T[] = [],
): Listing<P> {
  // 읽는 사이 목록이 밀리면 같은 것이 두 쪽에 온다.
  const items = new Map<string | number, T>();
  let read = 0;
  for (const page of pages) {
    if (!page) continue;
    read += 1;
    for (const item of page.items) items.set(keyOf(item), item);
  }
  const loaded = items.size;
  const isComplete = read === lastOf(pages);
  if (!isComplete) {
    for (const item of shown) if (!items.has(keyOf(item))) items.set(keyOf(item), item);
  }
  return {
    items: [...items.values()],
    total: pages.find((page) => page)?.total,
    loaded,
    isComplete,
    pages: [...pages],
  };
}

/**
 * 목록을 끝까지 읽는다. 처음 읽는 동안에는 읽은 것까지 바로 보이고, 실패해도 남겨 다음에 이어 읽는다.
 * 다 읽은 목록을 다시 읽을 때는 끝난 뒤에 한 번에 바꾼다.
 */
export async function readListing<T extends string | { id: number }, P extends ListPage<T>>(
  { client, queryKey, signal }: Pick<QueryFunctionContext, 'client' | 'queryKey' | 'signal'>,
  read: (page: number, signal: AbortSignal) => Promise<P>,
): Promise<Listing<P>> {
  const state = client.getQueryState<Listing<P>>(queryKey);
  const previous = state?.data;
  // 실패로 멈췄으면 이어 읽는다. 읽다가 떠난 지 오래됐으면 그사이 바뀌었을 수 있어 처음부터 읽는다.
  const stoppedAt = state?.status === 'error' ? state.errorUpdatedAt : Date.now();
  const canResume = stoppedAt - (state?.dataUpdatedAt ?? 0) < GITHUB_FRESH_MS;
  let pages = previous && !previous.isComplete && canResume ? [...previous.pages] : [];

  const save = () => {
    if (previous?.isComplete || signal.aborted) return;
    const shown = client.getQueryData<Listing<P>>(queryKey)?.items as T[] | undefined;
    client.setQueryData(queryKey, toListing<T, P>(pages, shown));
  };

  for (let restarts = 0; ; restarts += 1) {
    const reading = new Set<number>();
    let failure: { error: unknown } | undefined;
    let isChanged = false;

    const readRest = async (): Promise<void> => {
      while (!failure && !isChanged) {
        let number = 1;
        while (pages[number - 1] || reading.has(number)) number += 1;
        if (number > lastOf(pages)) return;
        reading.add(number);
        try {
          const page = await read(number, signal);
          const total = pages.find((each) => each)?.total;
          if (total !== undefined && page.total !== total && restarts < MAX_RESTARTS) {
            isChanged = true;
            return;
          }
          pages[number - 1] = page;
        } catch (error) {
          failure ??= { error };
          return;
        } finally {
          reading.delete(number);
        }
        save();
      }
    };

    // 첫 쪽을 읽어야 몇 쪽인지 안다.
    if (!pages[0]) {
      const first = await read(1, signal);
      pages[0] = first;
      save();
    }
    await Promise.all(Array.from({ length: AT_ONCE }, readRest));
    if (failure) {
      // 실패할 때마다 남긴 때를 새로 적어, 여러 번 실패해도 이어 읽는다.
      save();
      throw (failure as { error: unknown }).error;
    }
    if (!isChanged) return toListing<T, P>(pages);
    pages = [];
  }
}
