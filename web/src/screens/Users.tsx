import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Avatar } from '@astryxdesign/core/Avatar';
import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { useAnnounce, useMediaQuery } from '@astryxdesign/core/hooks';
import { Pagination } from '@astryxdesign/core/Pagination';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { useToast } from '@astryxdesign/core/Toast';
import { useQuery } from '@tanstack/react-query';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { ApiError, PAGE_SIZE, type Status, type User } from '../api';
import { AppFrame } from '../components/AppFrame';
import { EmptyState } from '../components/EmptyState';
import { Loading } from '../components/Loading';
import { USER_STATUS, UserStatus } from '../components/StatusText';
import { meQuery } from '../queries';
import css from './Users.module.css';
import { useChangeStatus, usersQuery } from './usersQueries';

const EMPTY: Record<Status, string> = {
  pending: '승인 대기 중인 사용자가 없습니다',
  approved: '승인된 사용자가 없습니다',
  revoked: '승인이 취소된 사용자가 없습니다',
};
const ORDER: Status[] = ['pending', 'approved', 'revoked'];

// 서버가 받는 가장 큰 페이지. 이보다 커도 마지막 페이지로 가게 한다.
const MAX_PAGE = 2 ** 31 - 1;

const pageParam = (value: string | null) =>
  value && /^[1-9]\d*$/.test(value) ? Math.min(Number(value), MAX_PAGE) : 1;

/** `/admin/users`. 로그인하지 않았으면 `/login`으로, 관리자가 아니면 `/`로 보낸다. */
export function Users() {
  const me = useQuery(meQuery);
  const [params, setParams] = useSearchParams();
  const status = ORDER.find((s) => s === params.get('status')) ?? 'pending';

  if (me.data === null) return <Navigate to="/login" replace />;
  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : !me.data.admin) return <Navigate to="/" replace />;
  // 관리자인지 알기 전에는 관리 화면의 틀을 보이지 않는다.
  if (!me.data) return <Loading />;
  return (
    <AppFrame me={me.data} title="사용자">
      <title>사용자 | Liftoff</title>
      <TabList
        role="tablist"
        className={css.tabs}
        aria-label="상태"
        value={status}
        onChange={(next) => setParams(next === 'pending' ? {} : { status: next })}
      >
        {ORDER.map((s) => (
          <Tab key={s} value={s} label={USER_STATUS[s]} panelId="users" />
        ))}
      </TabList>
      <UserList key={`${me.data.login}/${status}`} status={status} />
    </AppFrame>
  );
}

function UserList({ status }: { status: Status }) {
  const [params, setParams] = useSearchParams();
  const announce = useAnnounce();
  // 이보다 좁으면 현재 페이지의 앞뒤 번호까지 한 줄에 들어가지 않는다.
  const isNarrow = useMediaQuery('(max-width: 479px)');
  const page = pageParam(params.get('page'));
  const list = useQuery(usersQuery(status, page));
  const panel = useRef<HTMLDivElement>(null);
  // 다시 읽다가 실패해 마지막으로 읽은 내용만 남은 상태.
  const isStale = list.isRefetchError;

  // 캐시에 남은 예전 응답이 아니라 이 페이지를 지금 읽은 결과인지. 예전 인원으로 페이지를 판단하지 않는다.
  const isCurrent = list.isSuccess && !list.isPlaceholderData && !list.isFetching;

  // 새 페이지를 읽는 중이거나 읽지 못해도 다른 페이지로 갈 수 있게, 마지막으로 안 인원을 남긴다.
  const [total, setTotal] = useState(list.data?.total ?? 0);
  if (isCurrent && list.data.total !== total) setTotal(list.data.total);

  // 인원이 있는데 비어 있으면 마지막 페이지를 넘은 것이다. 빈 화면 대신 마지막 페이지로 간다.
  const users = list.data?.users.length === 0 && list.data.total > 0 ? undefined : list.data?.users;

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

  // 번호를 눌러 옮기면 새 페이지가 보일 때 맨 위로 올리고, 초점도 목록으로 옮긴다.
  const chosen = useRef<number>(undefined);
  useEffect(() => {
    if (chosen.current !== page || list.isPlaceholderData || list.isPending) return;
    chosen.current = undefined;
    panel.current?.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  }, [page, list.isPlaceholderData, list.isPending]);

  return (
    <div
      id="users"
      ref={panel}
      className={css.panel}
      role="tabpanel"
      aria-label={USER_STATUS[status]}
      tabIndex={-1}
    >
      {isStale && (
        <div role="alert" className={css.stale}>
          <Banner
            status="warning"
            title="사용자 목록을 새로 읽지 못했습니다"
            description="마지막으로 읽은 내용입니다. 방금 처리한 사용자는 목록을 다시 읽을 때까지 누를 수 없습니다."
            endContent={
              <Button
                label="다시 시도"
                size="sm"
                isLoading={list.isFetching}
                onClick={() => list.refetch()}
              />
            }
          />
        </div>
      )}
      {users === undefined && list.isError ? (
        <div role="alert">
          <EmptyState
            title="사용자 목록을 불러오지 못했습니다"
            action={
              <Button
                label="다시 시도"
                size="sm"
                isLoading={list.isFetching}
                onClick={() => list.refetch()}
              />
            }
          />
        </div>
      ) : users?.length === 0 ? (
        <EmptyState title={EMPTY[status]} />
      ) : (
        <>
          <table className={css.table} aria-busy={list.isPlaceholderData}>
            <thead>
              <tr>
                <th scope="col">사용자</th>
                <th scope="col">상태</th>
                <th scope="col">가입일</th>
                <th scope="col">
                  <span className={css.hidden}>작업</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {users ? (
                users.map((user) => (
                  // 누른 버튼이 줄과 함께 사라지므로 초점을 목록으로 옮긴다.
                  <UserRow
                    key={user.id}
                    user={user}
                    isStale={isStale}
                    onMoved={() => panel.current?.focus()}
                  />
                ))
              ) : (
                <LoadingRows />
              )}
            </tbody>
          </table>
          {users === undefined && (
            <p className={css.hidden} role="status">
              불러오는 중
            </p>
          )}
        </>
      )}
      {total > PAGE_SIZE && (
        <div className={css.pages}>
          <Pagination
            size="sm"
            variant="pages"
            siblingCount={isNarrow ? 0 : 1}
            page={page}
            totalItems={total}
            pageSize={PAGE_SIZE}
            onChange={(next) => {
              if (next === page) return;
              chosen.current = next;
              goTo(next);
            }}
          />
        </div>
      )}
    </div>
  );
}

const day = new Intl.DateTimeFormat('ko-KR', {
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
});

interface UserRowProps {
  user: User;
  /** 목록을 다시 읽지 못해 이 줄이 지금도 맞는지 모르는 상태. */
  isStale: boolean;
  onMoved: () => void;
}

function UserRow({ user, isStale, onMoved }: UserRowProps) {
  const toast = useToast();
  const [confirming, setConfirming] = useState(false);
  // 처리했는데 목록을 다시 읽지 못했으면 이 줄은 이미 바뀌었을 수 있어 다시 누르지 못하게 한다.
  const [isHandled, setHandled] = useState(false);
  const revoking = user.status === 'approved';
  const dialog = useRef<HTMLDialogElement>(null);

  const change = useChangeStatus(user, revoking ? 'revoke' : 'approve', {
    onSuccess: async () => {
      setHandled(true);
      // 확인창이 닫히기 전에는 바깥에 초점을 줄 수 없고, 닫힐 때 초점이 곧 사라질 버튼으로 돌아간다.
      const closed =
        dialog.current?.open &&
        new Promise((resolve) =>
          dialog.current?.addEventListener('close', resolve, { once: true }),
        );
      setConfirming(false);
      await closed;
      onMoved();
      toast({
        body: revoking
          ? `${user.login} 사용자의 승인을 취소했습니다.`
          : `${user.login} 사용자를 승인했습니다.`,
      });
    },
    onError: (error) => {
      setConfirming(false);
      const alreadyChanged = error instanceof ApiError && [404, 409].includes(error.status);
      toast({
        type: 'error',
        isAutoHide: true,
        body: alreadyChanged
          ? `${user.login} 사용자의 상태가 이미 변경되어 목록을 새로고침했습니다.`
          : `${user.login} 사용자의 상태를 변경하지 못했습니다. 다시 시도해 주세요.`,
      });
    },
  });

  const action = revoking ? '승인 취소' : '승인';
  return (
    <tr>
      <td>
        <div className={css.user}>
          <Avatar src={user.avatar_url} name={user.login} alt="" size={28} tooltip={false} />
          <span className={css.login}>{user.login}</span>
          {user.admin && <Badge label="관리자" />}
        </div>
      </td>
      <td>
        <UserStatus status={user.status} />
      </td>
      <td className={css.joined}>
        {/* 좁은 화면에서는 표 머리글이 보이지 않아, 날짜가 무엇인지 값에 붙여 읽게 한다. */}
        <span className={css.compactLabel}>가입일 </span>
        {day.format(new Date(user.created_at))}
      </td>
      <td>
        {!user.admin && (
          <Button
            label={`${user.login} ${action}`}
            size="sm"
            isLoading={change.isPending && !confirming}
            isDisabled={isHandled && isStale}
            onClick={() => (revoking ? setConfirming(true) : change.mutate())}
          >
            {action}
          </Button>
        )}
        {revoking && (
          <AlertDialog
            ref={dialog}
            isOpen={confirming}
            onOpenChange={setConfirming}
            title="승인을 취소하시겠습니까?"
            description={`${user.login} 사용자가 Liftoff를 이용할 수 없게 됩니다.`}
            cancelLabel="닫기"
            actionLabel="승인 취소"
            isActionLoading={change.isPending}
            onAction={() => change.mutate()}
          />
        )}
      </td>
    </tr>
  );
}

function LoadingRows() {
  return [0, 1, 2].map((i) => (
    <tr key={i} className={css.loading}>
      <td>
        <div className={css.user}>
          <Skeleton width={28} height={28} radius="rounded" index={i} />
          <Skeleton width={120} height={14} index={i} />
        </div>
      </td>
      <td>
        <Skeleton width={56} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={80} height={14} index={i} />
      </td>
      <td />
    </tr>
  ));
}
