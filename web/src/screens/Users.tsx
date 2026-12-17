import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Avatar } from '@astryxdesign/core/Avatar';
import { Badge } from '@astryxdesign/core/Badge';
import { Button } from '@astryxdesign/core/Button';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { useToast } from '@astryxdesign/core/Toast';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { ApiError, type Status, type User } from '../api';
import { Header } from '../components/Header';
import { Loading } from '../components/Loading';
import { meQuery, useChangeStatus, usersQuery } from '../queries';
import css from './Users.module.css';

const TABS: Record<Status, { label: string; empty: string; hint: string }> = {
  pending: {
    label: '대기 중',
    empty: '기다리는 사람이 없어요',
    hint: '새로 가입한 사람이 있으면 여기에 보여요.',
  },
  approved: {
    label: '승인됨',
    empty: '승인한 사람이 없어요',
    hint: '대기 중 탭에서 승인하면 여기로 옮겨져요.',
  },
  revoked: {
    label: '취소됨',
    empty: '승인을 취소한 사람이 없어요',
    hint: '승인을 취소하면 여기로 옮겨져요. 여기서 다시 승인할 수 있어요.',
  },
};
const ORDER: Status[] = ['pending', 'approved', 'revoked'];

/** `/admin/users`. 관리자가 아니면 `/`로 보낸다. */
export function Users() {
  const me = useQuery(meQuery);
  const [params, setParams] = useSearchParams();
  const status = ORDER.find((s) => s === params.get('status')) ?? 'pending';

  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : !me.data?.admin) return <Navigate to="/" replace />;
  // 관리자인지 알기 전에는 관리 화면의 틀을 보이지 않는다.
  if (!me.data) {
    return (
      <>
        <Header />
        <main className={css.main}>
          <Loading />
        </main>
      </>
    );
  }
  return (
    <>
      <title>사용자 관리 | Liftoff</title>
      <Header me={me.data} />
      <main className={css.main}>
        <h1 className={css.title}>사용자 관리</h1>
        <TabList
          role="tablist"
          className={css.tabs}
          aria-label="사용자 상태"
          value={status}
          onChange={(next) => setParams(next === 'pending' ? {} : { status: next })}
        >
          {ORDER.map((s) => (
            <Tab key={s} value={s} label={TABS[s].label} panelId="users" />
          ))}
        </TabList>
        <UserList key={status} status={status} />
      </main>
    </>
  );
}

function UserList({ status }: { status: Status }) {
  const list = useInfiniteQuery(usersQuery(status));
  const panel = useRef<HTMLDivElement>(null);
  const users = list.data?.pages.flatMap((page) => page.users);

  return (
    <div
      id="users"
      ref={panel}
      className={css.panel}
      role="tabpanel"
      aria-label={TABS[status].label}
      tabIndex={-1}
    >
      {users === undefined && list.isError ? (
        <div className={css.notice} role="alert">
          <h2>사용자를 불러오지 못했어요</h2>
          <p>인터넷 연결을 확인하고 다시 시도해 주세요.</p>
          <Button label="다시 시도" isLoading={list.isFetching} onClick={() => list.refetch()} />
        </div>
      ) : users === undefined ? (
        <Rows />
      ) : users.length === 0 && !list.hasNextPage ? (
        <div className={css.notice}>
          <h2>{TABS[status].empty}</h2>
          <p>{TABS[status].hint}</p>
        </div>
      ) : (
        <>
          <ul className={css.list}>
            {users.map((user) => (
              // 누른 버튼이 줄과 함께 사라지므로 초점을 목록으로 옮긴다.
              <UserRow key={user.id} user={user} onMoved={() => panel.current?.focus()} />
            ))}
          </ul>
          {list.hasNextPage && (
            <div className={css.more}>
              {list.isFetchNextPageError && (
                <p role="alert">더 불러오지 못했어요. 다시 눌러 주세요.</p>
              )}
              <Button
                label="더 보기"
                isLoading={list.isFetchingNextPage}
                onClick={() => list.fetchNextPage()}
              />
            </div>
          )}
        </>
      )}
    </div>
  );
}

const thisYear = new Intl.DateTimeFormat('ko-KR', { month: 'long', day: 'numeric' });
const otherYear = new Intl.DateTimeFormat('ko-KR', { dateStyle: 'long' });

function joined(createdAt: string): string {
  const date = new Date(createdAt);
  const format = date.getFullYear() === new Date().getFullYear() ? thisYear : otherYear;
  return `${format.format(date)} 가입`;
}

function UserRow({ user, onMoved }: { user: User; onMoved: () => void }) {
  const toast = useToast();
  const [confirming, setConfirming] = useState(false);
  const revoking = user.status === 'approved';

  const change = useChangeStatus(user, revoking ? 'revoke' : 'approve', {
    onSuccess: () => {
      setConfirming(false);
      onMoved();
      toast({
        body: revoking ? `${user.login} 님의 승인을 취소했어요.` : `${user.login} 님을 승인했어요.`,
      });
    },
    onError: (error) => {
      setConfirming(false);
      const alreadyChanged = error instanceof ApiError && [404, 409].includes(error.status);
      toast({
        type: 'error',
        isAutoHide: true,
        body: alreadyChanged
          ? `${user.login} 님의 상태가 그사이 바뀌었어요. 목록을 새로 불러왔어요.`
          : `${user.login} 님의 상태를 바꾸지 못했어요. 다시 눌러 주세요.`,
      });
    },
  });

  const action = revoking ? '승인 취소' : user.status === 'revoked' ? '다시 승인' : '승인';
  return (
    <li className={css.row}>
      <Avatar src={user.avatar_url} name={user.login} alt="" size={48} tooltip={false} />
      <div className={css.who}>
        <span className={css.name}>
          <strong>{user.login}</strong>
          {user.admin && <Badge label="관리자" />}
        </span>
        <span className={css.joined}>{joined(user.created_at)}</span>
      </div>
      {!user.admin && (
        <Button
          label={`${user.login} ${action}`}
          variant={revoking ? 'ghost' : 'secondary'}
          isLoading={change.isPending && !revoking}
          onClick={() => (revoking ? setConfirming(true) : change.mutate())}
        >
          {action}
        </Button>
      )}
      {revoking && (
        <AlertDialog
          isOpen={confirming}
          onOpenChange={setConfirming}
          title={`${user.login} 님의 승인을 취소할까요?`}
          description="취소하면 바로 Liftoff를 쓸 수 없게 돼요. 나중에 다시 승인할 수 있어요."
          cancelLabel="그대로 두기"
          actionLabel="승인 취소"
          isActionLoading={change.isPending}
          onAction={() => change.mutate()}
        />
      )}
    </li>
  );
}

function Rows() {
  return (
    <div className={css.skeleton} role="status" aria-label="사용자를 불러오고 있어요">
      {[0, 1, 2].map((i) => (
        <div key={i} className={css.row}>
          <Skeleton width={48} height={48} radius="rounded" index={i} />
          <div className={css.who}>
            <Skeleton width={120} height={18} index={i} />
            <Skeleton width={84} height={14} index={i} />
          </div>
        </div>
      ))}
    </div>
  );
}
