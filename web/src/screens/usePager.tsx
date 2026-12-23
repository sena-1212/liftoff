import { useAnnounce, useMediaQuery } from '@astryxdesign/core/hooks';
import { Pagination } from '@astryxdesign/core/Pagination';
import type { UseQueryResult } from '@tanstack/react-query';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useSearchParams } from 'react-router';
import { PAGE_SIZE } from '../api';
import css from './usePager.module.css';

// 서버가 받는 가장 큰 페이지. 이보다 커도 마지막 페이지로 가게 한다.
const MAX_PAGE = 2 ** 31 - 1;

const pageParam = (value: string | null) =>
  value && /^[1-9]\d*$/.test(value) ? Math.min(Number(value), MAX_PAGE) : 1;

/** 주소의 `page`. 없거나 잘못됐으면 1이다. */
export const usePage = () => pageParam(useSearchParams()[0].get('page'));

/**
 * 주소의 `page`로 나뉜 목록을 읽는 화면이 함께 쓰는 동작: 마지막 페이지를 넘으면 마지막으로 가고,
 * 번호를 눌러 옮기면 새 페이지가 보일 때 맨 위로 올리고 초점을 목록으로 옮긴다.
 */
export function usePager(page: number, list: UseQueryResult<{ total: number }>) {
  const [, setParams] = useSearchParams();
  const announce = useAnnounce();
  const panel = useRef<HTMLDivElement>(null);
  // 다시 읽다가 실패해 마지막으로 읽은 내용만 남은 상태.
  const isStale = list.isRefetchError;

  // 캐시에 남은 예전 응답이 아니라 이 페이지를 지금 읽은 결과인지. 예전 인원으로 페이지를 판단하지 않는다.
  const isCurrent = list.isSuccess && !list.isPlaceholderData && !list.isFetching;

  // 새 페이지를 읽는 중이거나 읽지 못해도 다른 페이지로 갈 수 있게, 마지막으로 안 수를 남긴다.
  const [total, setTotal] = useState(list.data?.total ?? 0);
  if (isCurrent && list.data.total !== total) setTotal(list.data.total);

  const goTo = (next: number, options?: { replace: boolean }) =>
    setParams((now) => {
      if (next === 1) now.delete('page');
      else now.set('page', String(next));
      return now;
    }, options);

  const last = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const isPastEnd = isCurrent && page > last;
  // biome-ignore lint/correctness/useExhaustiveDependencies: 넘어간 순간에 한 번만 옮긴다.
  useLayoutEffect(() => {
    if (!isPastEnd) return;
    goTo(last, { replace: true });
    announce(`${last} 페이지`);
  }, [isPastEnd]);

  const chosen = useRef<number>(undefined);
  useEffect(() => {
    if (chosen.current !== page || list.isPlaceholderData || list.isPending) return;
    chosen.current = undefined;
    panel.current?.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  }, [page, list.isPlaceholderData, list.isPending]);

  const onPageChange = (next: number) => {
    if (next === page) return;
    chosen.current = next;
    goTo(next);
  };

  return { page, total, panel, isStale, onPageChange };
}

interface PagerProps {
  page: number;
  total: number;
  onChange: (page: number) => void;
}

/** 한 페이지를 넘는 목록 아래의 쪽 번호. */
export function Pager({ page, total, onChange }: PagerProps) {
  // 이보다 좁으면 현재 페이지의 앞뒤 번호까지 한 줄에 들어가지 않는다.
  const isNarrow = useMediaQuery('(max-width: 479px)');
  return (
    <Pagination
      className={css.pager}
      size="md"
      variant="pages"
      siblingCount={isNarrow ? 0 : 1}
      page={page}
      totalItems={total}
      pageSize={PAGE_SIZE}
      onChange={onChange}
    />
  );
}
