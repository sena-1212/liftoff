import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link as TextLink } from '@astryxdesign/core/Link';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { Tab } from '@astryxdesign/core/TabList';
import { TextArea } from '@astryxdesign/core/TextArea';
import { useToast } from '@astryxdesign/core/Toast';
import { useQuery } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import { type AdminApp, type AdminAppFilter, ApiError, PAGE_SIZE } from '../api';
import { AppFrame } from '../components/AppFrame';
import { AppStatus } from '../components/AppStatus';
import { EmptyState } from '../components/EmptyState';
import { closeDialog, FormDialog } from '../components/FormDialog';
import { Icon } from '../components/Icon';
import { Loading } from '../components/Loading';
import { PageTabs } from '../components/PageTabs';
import { meQuery } from '../queries';
import css from './AdminApps.module.css';
import { adminAppsQuery, useChangeApp } from './adminAppsQueries';
import { Pager, usePage, usePager } from './usePager';

const FILTER: Record<AdminAppFilter, string> = { all: '전체', taken_down: '일시 중지된 앱' };
const EMPTY: Record<AdminAppFilter, string> = {
  all: '앱이 없습니다',
  taken_down: '일시 중지된 앱이 없습니다',
};
const ORDER: AdminAppFilter[] = ['all', 'taken_down'];

/** `/admin/apps`. 로그인하지 않았으면 `/login`으로, 관리자가 아니면 `/`로 보낸다. */
export function AdminApps() {
  const me = useQuery(meQuery);
  const [params, setParams] = useSearchParams();
  const filter = ORDER.find((each) => each === params.get('filter')) ?? 'all';

  if (me.data === null) return <Navigate to="/login" replace />;
  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : !me.data.admin) return <Navigate to="/" replace />;
  // 관리자인지 알기 전에는 관리 화면의 틀을 보이지 않는다.
  if (!me.data) return <Loading />;
  return (
    <AppFrame me={me.data} title="사용자 앱">
      <title>사용자 앱 | Liftoff</title>
      <PageTabs
        aria-label="구분"
        value={filter}
        onChange={(next) => setParams(next === 'all' ? {} : { filter: next })}
      >
        {ORDER.map((each) => (
          <Tab key={each} value={each} label={FILTER[each]} panelId="admin-apps" />
        ))}
      </PageTabs>
      <AppList key={`${me.data.login}/${filter}`} filter={filter} />
    </AppFrame>
  );
}

function AppList({ filter }: { filter: AdminAppFilter }) {
  const page = usePage();
  const list = useQuery(adminAppsQuery(filter, page));
  const { total, panel, isStale, onPageChange } = usePager(page, list);

  // 앱이 있는데 비어 있으면 마지막 페이지를 넘은 것이다. 빈 화면 대신 마지막 페이지로 간다.
  const apps = list.data?.apps.length === 0 && list.data.total > 0 ? undefined : list.data?.apps;

  const retry = (
    <Button
      label="다시 시도"
      size="sm"
      isLoading={list.isFetching}
      onClick={() => list.refetch()}
    />
  );
  return (
    <div
      id="admin-apps"
      ref={panel}
      className={css.panel}
      role="tabpanel"
      aria-label={FILTER[filter]}
      tabIndex={-1}
    >
      {isStale && (
        <div role="alert" className={css.stale}>
          <Banner
            status="warning"
            title="앱 목록을 새로 불러오지 못했습니다"
            description="이전에 불러온 내용입니다. 방금 처리한 앱은 목록을 새로 불러온 뒤에 누를 수 있습니다."
            endContent={retry}
          />
        </div>
      )}
      {apps === undefined && list.isError ? (
        <div role="alert">
          <EmptyState title="앱 목록을 불러오지 못했습니다" action={retry} />
        </div>
      ) : apps?.length === 0 ? (
        <EmptyState title={EMPTY[filter]} />
      ) : (
        <>
          <table className={css.table} aria-busy={list.isPlaceholderData}>
            <thead>
              <tr>
                <th scope="col">앱</th>
                <th scope="col">소유자</th>
                <th scope="col">저장소</th>
                <th scope="col">상태</th>
                <th scope="col">
                  <span className={css.hidden}>작업</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {apps ? (
                apps.map((app) => (
                  // 누른 버튼이 줄과 함께 사라질 수 있으므로 초점을 목록으로 옮긴다.
                  <AppRow
                    key={app.id}
                    app={app}
                    isStale={isStale}
                    onMoved={() => panel.current?.focus()}
                  />
                ))
              ) : (
                <LoadingRows />
              )}
            </tbody>
          </table>
          {apps === undefined && (
            <p className={css.hidden} role="status">
              불러오는 중
            </p>
          )}
        </>
      )}
      {total > PAGE_SIZE && (
        <div className={css.pages}>
          <Pager page={page} total={total} onChange={onPageChange} />
        </div>
      )}
    </div>
  );
}

interface AppRowProps {
  app: AdminApp;
  /** 목록을 다시 읽지 못해 이 줄이 지금도 맞는지 모르는 상태. */
  isStale: boolean;
  onMoved: () => void;
}

function AppRow({ app, isStale, onMoved }: AppRowProps) {
  const toast = useToast();
  const [dialog, setDialog] = useState<'takedown' | 'restore' | null>(null);
  const [reason, setReason] = useState('');
  const [invalidReason, setInvalidReason] = useState(false);
  // 처리했는데 목록을 다시 읽지 못했으면 이 줄은 이미 바뀌었을 수 있어 다시 누르지 못하게 한다.
  const [isHandled, setHandled] = useState(false);
  const takedownRef = useRef<HTMLDialogElement>(null);
  const restoreRef = useRef<HTMLDialogElement>(null);
  // 확인창을 연 순간의 앱. 열린 동안 목록이 새로 읽혀도 이 값으로 요청한다.
  const opened = useRef(app);
  const open = (kind: 'takedown' | 'restore') => {
    opened.current = app;
    setDialog(kind);
  };

  // 일시 중지하는 중이거나 일시 중지한 앱은 재개하고, 그 밖의 앱은 일시 중지한다. 일시 중지하는 중에 재개하거나 재개하는 중에 일시 중지해도 마지막 요청대로 끝난다.
  const isDown = app.state === 'taking_down' || app.state === 'down';
  const close = () => {
    setDialog(null);
    setReason('');
    setInvalidReason(false);
  };

  const change = useChangeApp({
    onSuccess: async () => {
      setHandled(true);
      await closeDialog((dialog === 'takedown' ? takedownRef : restoreRef).current, close);
      onMoved();
      toast({
        body: isDown ? `${app.name} 앱을 재개했습니다.` : `${app.name} 앱을 일시 중지했습니다.`,
      });
    },
    onError: (error) => {
      if (error instanceof ApiError && error.code === 'invalid_reason') {
        setInvalidReason(true);
        return;
      }
      close();
      const alreadyChanged = error instanceof ApiError && [404, 409].includes(error.status);
      toast({
        type: 'error',
        isAutoHide: true,
        body: alreadyChanged
          ? `${app.name} 앱이 이미 변경되었습니다.`
          : `${app.name} 앱을 ${isDown ? '재개하지' : '일시 중지하지'} 못했습니다. 다시 시도해 주세요.`,
      });
    },
  });

  const isEmpty = reason.trim() === '';
  const host = app.url.replace(/^https?:\/\//, '');
  const action = isDown ? '재개' : '일시 중지';
  return (
    <tr>
      <td>
        <div className={css.app}>
          <span className={css.name}>{app.name}</span>
          <TextLink href={app.url} isExternalLink newTabLabel="(새 탭에서 열림)">
            {host}
          </TextLink>
        </div>
      </td>
      <td className={css.owner}>
        <span className={css.ownerLabel}>소유자</span>
        {app.owner.login}
      </td>
      <td>
        <div className={css.source}>
          <TextLink href={app.repository.html_url} isExternalLink newTabLabel="(새 탭에서 열림)">
            {app.repository.full_name}
          </TextLink>
          <span className={css.branch}>
            <Icon name="branch" />
            <span className={css.hidden}>브랜치</span>
            <span className={css.branchName}>{app.branch}</span>
          </span>
        </div>
      </td>
      <td>
        <AppStatus app={app} />
        {app.takedown && (
          <p className={css.reason} title={app.takedown.reason}>
            {app.takedown.reason}
          </p>
        )}
      </td>
      <td>
        {app.state !== 'deleting' && (
          <Button
            label={`${app.name} ${action}`}
            size="sm"
            isLoading={change.isPending && dialog === null}
            isDisabled={isHandled && isStale}
            onClick={() => open(isDown ? 'restore' : 'takedown')}
          >
            {action}
          </Button>
        )}
        <FormDialog
          dialogRef={takedownRef}
          title="앱을 일시 중지하시겠습니까?"
          isOpen={dialog === 'takedown'}
          onOpenChange={(isOpen) => (isOpen ? open('takedown') : close())}
          submitLabel="일시 중지"
          submitVariant="destructive"
          isSubmitDisabled={isEmpty}
          isSubmitting={change.isPending}
          onSubmit={() =>
            change.mutate({ target: opened.current, type: 'takedown', reason: reason.trim() })
          }
        >
          <p>{app.name} 앱의 주소가 응답하지 않고 컨테이너가 중지됩니다.</p>
          <TextArea
            label="이유"
            description="앱 소유자에게 그대로 보입니다. 512자까지 쓸 수 있습니다."
            width="100%"
            rows={3}
            controlClassName={css.reason}
            value={reason}
            onChange={(next) => {
              setReason(next);
              setInvalidReason(false);
            }}
            status={
              invalidReason
                ? { type: 'error', message: '이유를 512자 이내로 적어 주세요.' }
                : undefined
            }
            statusVariant="detached"
          />
        </FormDialog>
        <AlertDialog
          ref={restoreRef}
          isOpen={dialog === 'restore'}
          onOpenChange={(isOpen) => (isOpen ? open('restore') : close())}
          title="앱을 재개하시겠습니까?"
          description={`${app.name} 앱이 일시 중지 전에 서비스하던 버전으로 다시 응답합니다.`}
          cancelLabel="닫기"
          actionLabel="재개"
          actionVariant="primary"
          isActionLoading={change.isPending}
          onAction={() => change.mutate({ target: opened.current, type: 'restore' })}
        />
      </td>
    </tr>
  );
}

function LoadingRows() {
  return [0, 1, 2].map((i) => (
    <tr key={i} className={css.loading}>
      <td>
        <Skeleton width={120} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={80} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={140} height={14} index={i} />
      </td>
      <td>
        <Skeleton width={56} height={14} index={i} />
      </td>
      <td />
    </tr>
  ));
}
