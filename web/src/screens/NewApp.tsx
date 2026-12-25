import { Avatar } from '@astryxdesign/core/Avatar';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Collapsible } from '@astryxdesign/core/Collapsible';
import { useAnimatedLayout } from '@astryxdesign/core/hooks';
import { RadioList, RadioListItem } from '@astryxdesign/core/RadioList';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { TextInput } from '@astryxdesign/core/TextInput';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { type UseQueryResult, useIsMutating, useQuery } from '@tanstack/react-query';
import {
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from 'react';
import { flushSync } from 'react-dom';
import { Link, useNavigate, useSearchParams } from 'react-router';
import {
  ApiError,
  type Installation,
  type InstallationPage,
  type Me,
  NEW_APP_LOGIN_URL,
  PAGE_SIZE,
  type Repository,
} from '../api';
import { AppFrame } from '../components/AppFrame';
import { EmptyState } from '../components/EmptyState';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { Select } from '../components/Select';
import { SignedIn } from '../components/SignedIn';
import { Pager } from '../components/usePager';
import { formatResetTime, isExhausted, relativeTime } from '../deploymentText';
import {
  checkDrafts,
  type DraftErrors,
  type EnvDraft,
  filled,
  focusFirstError,
  isLong,
  toSet,
  useFocusOnError,
} from '../env/EnvFields';
import { explainSave } from '../env/envQueries';
import { ENV_ERRORS, kindOf } from '../env/envText';
import { useLeaveGuard, useUnsaved } from '../env/leaveGuard';
import { NewAppEnv } from '../env/NewAppEnv';
import { firstAccount, readSeen, SEEN_KEY } from '../githubSource';
import type { Listing, ListPage } from '../listing';
import { appsQuery, installationsQuery, repositoriesQuery } from '../queries';
import css from './NewApp.module.css';
import {
  branchesQuery,
  CREATE_APP_KEY,
  firstDeployment,
  isOutcomeUnknown,
  useCheckCreate,
  useCreateApp,
} from './newAppQueries';

type Repositories = Listing<ListPage<Repository>>;
type Branches = Listing<ListPage<string>>;

const LOGIN_ERRORS: Record<string, string> = {
  cancelled: 'GitHub 연결을 취소했습니다.',
  expired: '연결 요청이 만료되었습니다. 다시 시도해 주세요.',
  github: 'GitHub에 연결할 수 없습니다. 잠시 후 다시 시도해 주세요.',
};
const OTHER_LOGIN_ERROR = 'GitHub에 연결하지 못했습니다. 잠시 후 다시 시도해 주세요.';

/** `/apps/new`. 승인된 사용자만 볼 수 있다. */
export function NewApp() {
  return (
    <SignedIn allow="approved">
      {/* 앞사람이 고른 계정과 저장소가 남지 않게 한다. */}
      {(me) => <Source key={me.login} me={me} />}
    </SignedIn>
  );
}

function Source({ me }: { me: Me }) {
  const { loginError, isRequested } = useArrival();
  const installations = useQuery(installationsQuery);
  const usage = useQuery(appsQuery).data?.usage;
  const list = installations.data?.items;
  const installUrl = installations.data?.pages[0]?.installUrl ?? '';
  const [account, chooseAccount] = useAccount(installations);
  const [repositoryId, setRepositoryId] = useState<number>();
  // 저장소를 다시 고르는 동안에도 적던 설정은 숨긴 채 남긴다.
  const [isPicking, setPicking] = useState(true);

  const repositories = useQuery({
    ...repositoriesQuery(account?.id ?? 0),
    enabled: account !== undefined,
  });
  const repository = repositories.data?.items.find(({ id }) => id === repositoryId);
  const isGone =
    repositoryId !== undefined && !repository && repositories.data?.isComplete === true;
  if (isGone && !isPicking) setPicking(true);
  const branches = useQuery({
    ...branchesQuery(repository?.full_name ?? ''),
    enabled: repository !== undefined,
  });

  const installationsError = useFailure(installations, 'installations');
  const needsReconnect = [installations, repositories, branches].some(
    ({ error }) => error instanceof ApiError && error.code === 'github_reconnect_required',
  );
  const [isAwaiting, stopAwaiting] = useAwaiting(isRequested, {
    accounts: idsOf(installations.data),
    [String(account?.id)]: idsOf(repositories.data),
  });
  const panel = useRef<HTMLDivElement>(null);
  // 만드는 동안 다른 저장소를 고르면 앱을 하나 더 만들 수 있다.
  const isCreating = useIsMutating({ mutationKey: CREATE_APP_KEY }) > 0;

  const cannotBuild = usage !== undefined && isExhausted(usage);
  // 연결한 계정이 없으면 목록 자리의 안내가 대신한다.
  const hasNoList = installationsError !== null && !installations.data;
  const showsRequest = isAwaiting && (cannotBuild || needsReconnect || hasNoList || !!account);

  return (
    <AppFrame me={me} title="저장소 가져오기">
      <title>저장소 가져오기 | Liftoff</title>
      {!cannotBuild && <p className={css.about}>배포할 GitHub 저장소와 브랜치를 선택해 주세요.</p>}
      <div className={css.panel} ref={panel} tabIndex={-1}>
        {loginError && (
          <div role="alert">
            <Banner status="error" title={loginError} />
          </div>
        )}
        {showsRequest && (
          <div role="status">
            <Banner
              status="info"
              title="조직 관리자에게 승인을 요청했습니다"
              description="승인되면 여기에 저장소가 표시됩니다."
              isDismissable
              dismissLabel="닫기"
              onDismiss={() => {
                stopAwaiting();
                // 누른 버튼이 사라지므로 초점을 옮긴다.
                panel.current?.focus({ preventScroll: true });
              }}
            />
          </div>
        )}
        {cannotBuild ? (
          <div role="status">
            <Banner
              status="warning"
              title="빌드 시간을 모두 써서 앱을 만들 수 없습니다"
              description={`${formatResetTime(usage.reset_at)}에 초기화됩니다.`}
              endContent={<Button label="앱 목록으로" size="sm" as={Link} href="/" />}
            />
          </div>
        ) : needsReconnect ? (
          <Reconnect />
        ) : (
          <>
            {installationsError && (
              <Failure
                error={installationsError}
                what="저장소를"
                query={installations}
                region={panel}
                isList
              />
            )}
            {installations.data && account && list ? (
              <>
                <RepositoryPicker
                  key={account.id}
                  accounts={list}
                  account={account}
                  onAccount={(id) => {
                    chooseAccount(id);
                    setRepositoryId(undefined);
                    setPicking(true);
                  }}
                  query={repositories}
                  value={repositoryId}
                  chosen={isPicking ? undefined : repository}
                  isGone={isGone}
                  onChange={(id) => {
                    setRepositoryId(id);
                    setPicking(false);
                  }}
                  onReopen={() => setPicking(true)}
                  isDisabled={isCreating}
                />
                {(isPicking || !repository) && <Help url={installUrl} />}
                {repository && (
                  <CreateForm
                    key={repository.id}
                    repository={repository}
                    query={branches}
                    isHidden={isPicking}
                  />
                )}
              </>
            ) : installations.data?.isComplete ? (
              <Connect url={installUrl} isAwaiting={isAwaiting} />
            ) : (
              !installationsError && <LoadingRows />
            )}
          </>
        )}
      </div>
    </AppFrame>
  );
}

/** 주소에 적혀 온 결과를 한 번 읽고 지운다. GitHub가 붙인 설치 ID는 읽지 않는다. */
function useArrival(): { loginError: string | null; isRequested: boolean } {
  const [params, setParams] = useSearchParams();
  const [{ code, isRequested }] = useState(() => ({
    code: params.get('login_error'),
    isRequested: params.get('setup_action') === 'request',
  }));
  const hasParams = params.size > 0;
  useEffect(() => {
    if (hasParams) setParams({}, { replace: true, preventScrollReset: true });
  }, [hasParams, setParams]);

  if (code === null) return { loginError: null, isRequested };
  const known = Object.hasOwn(LOGIN_ERRORS, code) ? LOGIN_ERRORS[code] : undefined;
  return { loginError: known ?? OTHER_LOGIN_ERROR, isRequested: false };
}

/** 끝까지 읽은 목록의 ID. 다 읽지 않았으면 없다. */
const idsOf = (list: Listing<ListPage<{ id: number }>> | undefined) =>
  list?.isComplete ? list.items.map(({ id }) => id) : undefined;

/**
 * 조직 관리자의 승인을 기다리는지와, 그만 기다리게 하는 함수.
 * `lists`에 처음 읽은 것에 없던 ID가 나타나면 승인된 것으로 본다.
 */
function useAwaiting(isRequested: boolean, lists: Record<string, number[] | undefined>) {
  const [isAwaiting, setAwaiting] = useState(isRequested);
  const [first, setFirst] = useState<Record<string, number[]>>({});
  if (isAwaiting) {
    const loaded = Object.entries(lists).filter((each): each is [string, number[]] => !!each[1]);
    const added = loaded.filter(([name]) => !Object.hasOwn(first, name));
    if (added.length > 0) setFirst({ ...first, ...Object.fromEntries(added) });
    if (loaded.some(([name, ids]) => ids.some((id) => first[name]?.includes(id) === false))) {
      setAwaiting(false);
    }
  }
  return [isAwaiting, () => setAwaiting(false)] as const;
}

/** 보고 있는 계정. 새로 연결한 계정을 놓치지 않게, 목록을 다 읽었거나 읽지 못했을 때 정한다. */
function useAccount({ data, error }: UseQueryResult<Listing<InstallationPage>>) {
  const [seen] = useState(readSeen);
  const [id, setId] = useState<number>();
  const list = id !== undefined || data?.isComplete || error ? data?.items : undefined;
  const account =
    list?.find((each) => each.id === id) ??
    (id === undefined && list ? firstAccount(list, seen) : undefined) ??
    list?.[0];
  if (account && account.id !== id) setId(account.id);

  const ids = idsOf(data);
  const all = ids && JSON.stringify(ids);
  useEffect(() => {
    if (!account || !all) return;
    try {
      sessionStorage.setItem(SEEN_KEY, `{"account":${account.id},"all":${all}}`);
    } catch {}
  }, [account, all]);

  return [account, setId] as const;
}

/** 읽지 못한 이유. 다시 시도하는 동안에도 남겨 누른 버튼이 사라지지 않게 한다. */
function useFailure(query: UseQueryResult<unknown>, key: string): Error | null {
  const [last, setLast] = useState<{ key: string; error: Error }>();
  if (query.error && query.error !== last?.error) setLast({ key, error: query.error });
  if (query.error) return query.error;
  const isRetrying = query.data === undefined && query.isFetching;
  return isRetrying && last?.key === key ? last.error : null;
}

const clock = new Intl.DateTimeFormat('ko-KR', { hour: 'numeric', minute: '2-digit' });
const MINUTE = 60_000;

function explain(error: Error, what: string): { title: string; description: string } {
  const later = '잠시 후 다시 시도해 주세요.';
  if (error instanceof ApiError && error.code === 'github_rate_limited') {
    // 적힌 시각에 바로 눌러도 되게 올림한다.
    const at = error.retryAt && Math.ceil(error.retryAt.getTime() / MINUTE) * MINUTE;
    return {
      title: 'GitHub 요청 한도를 초과했습니다',
      description: at ? `${clock.format(at)} 이후에 다시 시도해 주세요.` : later,
    };
  }
  if (error instanceof ApiError && error.code === 'github_unavailable') {
    return { title: 'GitHub에 연결할 수 없습니다', description: later };
  }
  return { title: `${what} 불러오지 못했습니다`, description: later };
}

interface FailureProps {
  error: Error;
  what: string;
  query: UseQueryResult<unknown>;
  /** 누른 버튼이 사라질 때 초점을 옮길 곳. */
  region: RefObject<HTMLElement | null>;
  isList?: boolean;
}

function Failure({ error, what, query, region, isList }: FailureProps) {
  const box = useRef<HTMLDivElement>(null);
  const retry = async () => {
    const { isSuccess } = await query.refetch();
    // 이어 읽는 동안 다른 곳으로 옮겨 갔으면 그대로 둔다.
    const at = document.activeElement;
    const isHere = at === document.body || box.current?.contains(at);
    if (isSuccess && isHere) region.current?.focus({ preventScroll: true });
  };
  const { title, description } = explain(error, what);
  const button = (
    <Button label="다시 시도" size="sm" isLoading={query.isFetching} onClick={retry} />
  );
  return (
    <div role="alert" ref={box}>
      {isList && query.data === undefined ? (
        <EmptyState
          title={title}
          action={
            <>
              <p className={css.why}>{description}</p>
              {button}
            </>
          }
        />
      ) : (
        <Banner status="error" title={title} description={description} endContent={button} />
      )}
    </div>
  );
}

function Reconnect() {
  return (
    <EmptyState
      title="GitHub에 다시 연결해 주세요"
      action={
        <div className={css.action}>
          <p>저장소를 불러오려면 GitHub 연결이 필요합니다.</p>
          <Button
            label="GitHub에 다시 연결"
            variant="primary"
            icon={<GitHubMark />}
            href={NEW_APP_LOGIN_URL}
          />
        </div>
      }
    />
  );
}

const ORGANIZATION_HELP = '조직 저장소는 조직 관리자의 승인이 필요할 수 있습니다.';

function Connect({ url, isAwaiting }: { url: string; isAwaiting: boolean }) {
  if (isAwaiting) {
    return (
      <div role="status">
        <EmptyState
          title="조직 관리자의 승인을 기다리고 있습니다"
          action={
            <div className={css.action}>
              <p>승인되면 저장소가 여기에 표시됩니다.</p>
              <Button label="다른 저장소 연결" icon={<GitHubMark />} href={url} />
            </div>
          }
        />
      </div>
    );
  }
  return (
    <EmptyState
      title="연결한 저장소가 없습니다"
      action={
        <div className={css.action}>
          <p>GitHub에서 Liftoff가 접근할 저장소를 선택해 주세요.</p>
          <Button label="GitHub 저장소 연결" variant="primary" icon={<GitHubMark />} href={url} />
          <p className={css.small}>{ORGANIZATION_HELP}</p>
        </div>
      }
    />
  );
}

function Help({ url }: { url: string }) {
  return (
    <div className={css.help}>
      <p>찾는 저장소가 없나요? {ORGANIZATION_HELP}</p>
      <Button label="GitHub에서 권한 설정" size="sm" href={url} />
    </div>
  );
}

type Order = 'name' | 'pushed';

const ORDERS: { value: Order; label: string }[] = [
  { value: 'name', label: '이름순' },
  { value: 'pushed', label: '최근 업데이트순' },
];

/** 푸시한 시각이 없는 저장소는 마지막에 둔다. */
function sortRepositories(list: Repository[], order: Order): Repository[] {
  const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
  const byName = (a: Repository, b: Repository) =>
    compare(a.name.toLowerCase(), b.name.toLowerCase());
  return [...list].sort((a, b) =>
    order === 'name' ? byName(a, b) : compare(b.pushed_at ?? '', a.pushed_at ?? '') || byName(a, b),
  );
}

interface RepositoryPickerProps {
  accounts: Installation[];
  account: Installation;
  onAccount: (id: number) => void;
  query: UseQueryResult<Repositories>;
  value: number | undefined;
  /** 고르기를 마친 저장소. 있으면 목록 대신 한 줄로 보인다. */
  chosen: Repository | undefined;
  isGone: boolean;
  onChange: (id: number) => void;
  onReopen: () => void;
  isDisabled: boolean;
}

function RepositoryPicker({
  accounts,
  account,
  onAccount,
  query,
  value,
  chosen,
  isGone,
  onChange,
  onReopen,
  isDisabled,
}: RepositoryPickerProps) {
  const [search, setSearch] = useState('');
  const [order, setOrder] = useState<Order>('name');
  const [chosenPage, setPage] = useState(1);
  const error = useFailure(query, String(account.id));
  const region = useRef<HTMLDivElement>(null);

  const { items: all, isComplete = false, total: count = 0, loaded = 0 } = query.data ?? {};
  const sorted = useMemo(() => all && sortRepositories(all, order), [all, order]);
  const word = search.trim().toLowerCase();
  const found = sorted?.filter(({ name }) => name.toLowerCase().includes(word));

  // 다 읽기 전에도 GitHub가 알려 준 전체 개수로 정한다.
  const total = found && (word || isComplete ? found.length : Math.max(count, found.length));
  const page = Math.min(chosenPage, Math.max(1, Math.ceil((total ?? 0) / PAGE_SIZE)));
  const shown = found?.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE);

  // 다시 고르러 돌아오면 고른 줄로 초점을 옮긴다.
  const isReopening = useRef(false);
  useEffect(() => {
    if (chosen || !isReopening.current) return;
    isReopening.current = false;
    const row = region.current?.querySelector<HTMLElement>('input:checked');
    (row ?? region.current)?.focus();
  }, [chosen]);

  const failure = error && (
    <Failure error={error} what="저장소를" query={query} region={region} isList />
  );
  if (chosen) {
    return (
      <div className={css.section} ref={region} tabIndex={-1}>
        {failure}
        <div className={css.chosen}>
          <GitHubMark />
          <RepositoryName repository={chosen} name={chosen.full_name} />
          <Button
            label="저장소 변경"
            size="sm"
            isDisabled={isDisabled}
            onClick={() => {
              isReopening.current = true;
              onReopen();
            }}
          />
        </div>
      </div>
    );
  }

  return (
    <div className={css.section} ref={region} tabIndex={-1}>
      <div className={css.filters}>
        <Select
          label="GitHub 계정"
          width="100%"
          options={accounts.map(({ id, account: { login, avatar_url } }) => ({
            value: String(id),
            label: login,
            // 스크린 리더가 이름을 두 번 읽지 않게 한다.
            icon: (
              <span className={css.avatar} aria-hidden="true">
                <Avatar src={avatar_url} name={login} alt="" size={20} tooltip={false} />
              </span>
            ),
          }))}
          value={String(account.id)}
          onChange={(id) => onAccount(Number(id))}
          isDisabled={isDisabled}
        />
        <TextInput
          type="search"
          label="저장소 검색"
          placeholder="저장소 이름"
          width="100%"
          startIcon={
            <span className={css.icon}>
              <Icon name="search" />
            </span>
          }
          hasClear
          value={search}
          onChange={(next) => {
            setSearch(next);
            setPage(1);
          }}
          isDisabled={isDisabled}
        />
        <Select
          label="정렬"
          width="100%"
          options={ORDERS}
          value={order}
          onChange={(next) => {
            setOrder(next as Order);
            setPage(1);
          }}
          isDisabled={isDisabled}
        />
      </div>
      {failure}
      {isGone && (
        <div role="status">
          <Banner
            status="warning"
            title="선택한 저장소에 접근할 수 없습니다"
            description="다른 저장소를 선택해 주세요."
          />
        </div>
      )}
      {!shown || (shown.length === 0 && !isComplete) ? (
        !error && <LoadingRows />
      ) : shown.length > 0 ? (
        <div className={css.list}>
          <RadioList
            label="저장소"
            isLabelHidden
            size="sm"
            value={String(value ?? '')}
            onChange={(id) => onChange(Number(id))}
            onKeyDown={browse}
            isDisabled={isDisabled}
          >
            {shown.map((repository) => (
              <RadioListItem
                key={repository.id}
                className={css.row}
                value={String(repository.id)}
                label={<RepositoryName repository={repository} name={repository.name} />}
                endContent={
                  repository.pushed_at && (
                    <time dateTime={repository.pushed_at}>
                      {relativeTime(repository.pushed_at, query.dataUpdatedAt)}
                    </time>
                  )
                }
                // 이미 고른 저장소를 다시 누르면 onChange가 오지 않는다.
                onClick={() => repository.id === value && onChange(repository.id)}
              />
            ))}
          </RadioList>
        </div>
      ) : (
        <div role="status">
          <EmptyState title={word ? '검색 결과가 없습니다' : '표시할 저장소가 없습니다'} />
        </div>
      )}
      {total !== undefined && total > PAGE_SIZE && (
        <div className={css.pages}>
          <Pager page={page} total={total} onChange={setPage} />
        </div>
      )}
      {all && !isComplete && (
        <p className={css.small}>
          {`저장소 ${count.toLocaleString('ko-KR')}개 중 ${loaded.toLocaleString('ko-KR')}개를 불러왔습니다.`}
        </p>
      )}
    </div>
  );
}

const STEPS: Record<string, number> = { ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1 };

/** 고르면 목록이 접히므로 화살표는 초점만 옮기고, Space나 Enter로 고른다. */
function browse(event: KeyboardEvent<HTMLElement>) {
  if (event.altKey || event.ctrlKey || event.metaKey) return;
  const radios = [...event.currentTarget.querySelectorAll<HTMLInputElement>('input')];
  const at = radios.indexOf(event.target as HTMLInputElement);
  if (at < 0) return;
  const step = STEPS[event.key];
  if (step) {
    event.preventDefault();
    radios.at((at + step) % radios.length)?.focus();
  } else if (event.key === 'Enter' || event.key === ' ') {
    event.preventDefault();
    // "저장소 변경"에서 누르고 있던 키가 이어서 오면 편 목록이 바로 접힌다.
    if (!event.repeat) radios[at]?.click();
  }
}

function RepositoryName({ repository, name }: { repository: Repository; name: string }) {
  return (
    <span className={css.name}>
      <span>{name}</span>
      {repository.private && (
        <span className={css.private}>
          <Icon name="lock" /> 비공개
        </span>
      )}
    </span>
  );
}

/** 저장소 이름을 앱 이름 규칙에 맞춘다. */
function toAppName(repository: string): string {
  return repository
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+/, '')
    .slice(0, 32)
    .replace(/-+$/, '');
}

type Field = 'name' | 'port' | 'path';

const FIELD_ERRORS: Record<string, [Field, string]> = {
  invalid_name: [
    'name',
    '영문 소문자, 숫자, 하이픈만 쓸 수 있고 하이픈으로 시작하거나 끝날 수 없습니다.',
  ],
  name_taken: ['name', '이미 사용 중인 이름입니다.'],
  invalid_port: ['port', '1~65535 사이의 숫자를 입력해 주세요.'],
  invalid_health_path: ['path', '/로 시작하는 경로를 입력해 주세요.'],
};

/** 입력 칸 밖에서 알릴 만들기 오류. */
function explainCreate(
  error: Error,
  branch: string,
  limit: number | undefined,
): { title: string; description?: ReactNode } {
  const later = '잠시 후 다시 시도해 주세요.';
  switch (error instanceof ApiError && error.code) {
    case 'dockerfile_missing':
      return {
        title: '저장소 루트에 Dockerfile이 없습니다',
        description: `${branch} 브랜치에 Dockerfile을 추가한 뒤 다시 시도해 주세요.`,
      };
    case 'app_limit_reached':
      return {
        title: limit ? `앱은 ${limit}개까지 만들 수 있습니다` : '만들 수 있는 앱 수를 넘었습니다',
        description: '더 만들려면 관리자에게 문의해 주세요.',
      };
    case 'build_minutes_exhausted': {
      const at = error instanceof ApiError ? error.retryAt : undefined;
      return {
        title: '빌드 시간을 모두 써서 앱을 만들 수 없습니다',
        description: at && `${formatResetTime(at.toISOString())}에 초기화됩니다.`,
      };
    }
    case 'repository_not_found':
      return { title: '저장소에 접근할 수 없습니다', description: '다른 저장소를 선택해 주세요.' };
    case 'env_too_large':
      return { title: '환경 변수가 너무 큽니다', description: ENV_ERRORS.env_too_large };
    case 'branch_not_found':
      return { title: '브랜치를 찾을 수 없습니다', description: '다른 브랜치를 선택해 주세요.' };
    case 'github_reconnect_required':
      return {
        title: 'GitHub에 다시 연결해 주세요',
        description: '저장소를 확인하려면 GitHub 연결이 필요합니다.',
      };
    case 'github_rate_limited':
    case 'github_unavailable':
      return explain(error, '');
    default:
      return { title: '앱을 만들지 못했습니다', description: later };
  }
}

interface CreateFormProps {
  repository: Repository;
  query: UseQueryResult<Branches>;
  isHidden: boolean;
}

function CreateForm({ repository, query, isHidden }: CreateFormProps) {
  const navigate = useNavigate();
  const apps = useQuery(appsQuery);
  const create = useCreateApp();
  const check = useCheckCreate();
  const [chosen, setChosen] = useState<string>();
  const [name, setName] = useState(() => toAppName(repository.name));
  const [port, setPort] = useState('8080');
  const [path, setPath] = useState('/');
  const [isAdvancedOpen, setAdvancedOpen] = useState(false);
  const [isPortValid, setPortValid] = useState(true);
  const [env, setEnv] = useState<EnvDraft[]>([]);
  const [isEnvOpen, setEnvOpen] = useState(false);
  // 처음 펼칠 때 만들고, 접어도 남겨 접히는 움직임을 잇는다.
  const [hasEnvFields, setEnvFields] = useState(false);
  if (isEnvOpen && !hasEnvFields) setEnvFields(true);
  const [envErrors, setEnvErrors] = useState<DraftErrors>({});
  /** 만들기 응답을 받지 못한 앱 이름. */
  const missed = useRef<string>(undefined);
  const form = useRef<HTMLFormElement>(null);
  const animatedLayout = useAnimatedLayout({ containerRef: form });
  const adviceId = useId();

  // 누른 줄이 사라지므로 새로 나온 설정으로 초점을 옮긴다.
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (!isHidden) heading.current?.focus();
  }, [isHidden]);
  // 뒤로 가면 만들기 화면이 아니라 그 앞 화면이 나오게 한다.
  const { mark, dialog } = useLeaveGuard();
  useUnsaved(mark, 'env', filled(env).length > 0);
  const leave = (deploymentId: number | undefined) => {
    mark('env', false);
    navigate(deploymentId === undefined ? '/' : `/deployments/${deploymentId}`, { replace: true });
  };

  const options = branchOptions(repository, query.data);
  // 고른 브랜치가 없어졌으면 기본 브랜치로 바꾸지 않고 다시 고르게 한다.
  const isBranchGone =
    chosen !== undefined && query.data?.isComplete === true && !options.includes(chosen);
  const branch = isBranchGone
    ? undefined
    : [chosen, repository.default_branch].find((each) => each && options.includes(each));
  const canCreate = query.data ? options.length > 0 : query.errorUpdatedAt === 0;
  // 보낸 요청이 끝나기 전에 고치거나 다시 보내면 앱이 둘 생길 수 있다.
  const isSending = create.isPending;
  // 응답을 받지 못했으면 만들어졌는지 확인하기 전에는 다시 보내지 못한다.
  const isUnsure = create.isError && isOutcomeUnknown(create.error);
  const isLocked = isSending || isUnsure;

  const error = create.error;
  const code = error instanceof ApiError ? error.code : undefined;
  const [field, message] =
    (check.data?.result === 'other' && FIELD_ERRORS.name_taken) ||
    (code && Object.hasOwn(FIELD_ERRORS, code) && FIELD_ERRORS[code]) ||
    [];
  const fieldError = (which: Field) =>
    which === 'port' && !isPortValid
      ? { type: 'error' as const, message: FIELD_ERRORS.invalid_port?.[1] }
      : field === which
        ? { type: 'error' as const, message }
        : undefined;

  const envCount = filled(env).length;
  // `PORT`를 넣으면 고급 설정의 포트 대신 쓴다.
  const envPort = env.find((each) => each.name === 'PORT')?.value;
  const refusedEnv = error instanceof ApiError && error.envName ? explainSave(error) : undefined;
  const refusedAt = refusedEnv && env.find((each) => each.name === refusedEnv.name)?.key;
  const shownEnvErrors =
    refusedEnv === undefined || refusedAt === undefined
      ? envErrors
      : { ...envErrors, [refusedAt]: { [refusedEnv.field]: refusedEnv.message } };
  useFocusOnError(
    error,
    () => refusedAt !== undefined && focusFirstError(form.current, env, shownEnvErrors),
  );

  const edit = (set: (value: string) => void) => (value: string) => {
    if (isLocked) return;
    set(value);
    setPortValid(true);
    create.reset();
    check.reset();
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!branch || isLocked) return;
    // 아주 긴 숫자는 JSON에서 null이 되어 서버 기본값으로 만들어진다.
    const portNumber = /^\d{1,5}$/.test(port.trim()) ? Number(port) : 0;
    if (portNumber < 1 || portNumber > 65_535) {
      setPortValid(false);
      setAdvancedOpen(true);
      return;
    }
    const wrong = checkDrafts(env);
    if (Object.keys(wrong).length > 0) {
      // 접혀 있으면 펼친 뒤에야 초점을 옮길 수 있다.
      flushSync(() => {
        setEnvErrors(wrong);
        setEnvOpen(true);
      });
      focusFirstError(form.current, env, wrong);
      return;
    }
    const slash = repository.full_name.indexOf('/');
    check.reset();
    create.mutate(
      {
        name: name.trim(),
        owner: repository.full_name.slice(0, slash),
        repo: repository.full_name.slice(slash + 1),
        branch,
        port: portNumber,
        health_path: path.trim(),
        ...(envCount > 0 && { env: filled(env).map(toSet) }),
      },
      {
        onSuccess: (app) => leave(firstDeployment(app)),
        onError: (failed, sent) => {
          const failedCode = failed instanceof ApiError ? failed.code : undefined;
          if (isOutcomeUnknown(failed)) missed.current = sent.name;
          if (failed instanceof ApiError && failed.envName) setEnvOpen(true);
          if (failedCode === 'invalid_port' || failedCode === 'invalid_health_path') {
            setAdvancedOpen(true);
          }
          // 응답을 놓친 요청이 뒤늦게 저장됐으면 이름이 이미 쓰이는 것으로 온다. 놓친 적이 없으면 예전에 만든 앱이다.
          if (failedCode === 'name_taken') {
            check.mutate(sent, {
              onSuccess: ({ result, deploymentId }) =>
                result === 'created' &&
                leave(missed.current === sent.name ? deploymentId : undefined),
            });
          }
        },
      },
    );
  };

  // 아직 없으면 서버가 처리 중일 수 있어 모르는 채로 둔다.
  const verify = () => {
    if (!create.variables) return;
    check.mutate(create.variables, {
      onSuccess: ({ result, deploymentId }) => {
        if (result === 'created') leave(deploymentId);
        else if (result === 'other') create.reset();
      },
    });
  };
  const retry = () => {
    create.reset();
    check.reset();
  };

  return (
    <>
      <form
        ref={form}
        className={css.form}
        hidden={isHidden}
        data-long={(isEnvOpen && isLong(env)) || undefined}
        onSubmit={submit}
        noValidate
        aria-labelledby="app-settings"
      >
        <div className={css.formHead}>
          <h2 id="app-settings" ref={heading} tabIndex={-1}>
            앱 설정
          </h2>
          <p>저장소 루트의 Dockerfile로 빌드합니다.</p>
        </div>
        <BranchPicker
          repository={repository}
          query={query}
          value={branch}
          onChange={(each) => {
            setChosen(each);
            create.reset();
            check.reset();
          }}
          isGone={isBranchGone}
          isDisabled={isLocked}
        />
        {canCreate && (
          <>
            <TextInput
              label="앱 이름"
              isDisabled={isLocked}
              description="앱 주소에 쓰입니다. 영문 소문자, 숫자, 하이픈(-)으로 32자까지 입력해 주세요."
              width="100%"
              autoComplete="off"
              hasSpellCheck={false}
              autoCapitalize="none"
              value={name}
              onChange={edit(setName)}
              status={fieldError('name')}
              statusVariant="detached"
            />
            <div className={css.advanced}>
              <Collapsible
                trigger={
                  <span className={css.summary}>
                    <span className={css.summaryName}>환경 변수</span>{' '}
                    <span className={css.values} aria-hidden={isEnvOpen || undefined}>
                      {envCount === 0 && <span>없음</span>}
                      {[true, false].map((secret) => {
                        const count = filled(env).filter((each) => each.secret === secret).length;
                        return (
                          count > 0 && (
                            <span key={String(secret)}>
                              {kindOf(secret).tab} <strong>{count}개</strong>
                            </span>
                          )
                        );
                      })}
                    </span>
                  </span>
                }
                chevronPosition="start"
                isOpen={isEnvOpen}
                onOpenChange={setEnvOpen}
                animatedLayout={animatedLayout}
              >
                <div className={css.envFields}>
                  {hasEnvFields && (
                    <NewAppEnv
                      drafts={env}
                      onChange={(next) => {
                        if (isLocked) return;
                        setEnv(next);
                        setEnvErrors({});
                        create.reset();
                        check.reset();
                      }}
                      errors={shownEnvErrors}
                      isDisabled={isLocked}
                    />
                  )}
                </div>
              </Collapsible>
            </div>
            <div className={css.advanced}>
              <Collapsible
                trigger={
                  <span className={css.summary}>
                    <span className={css.summaryName}>고급 설정</span>{' '}
                    <span className={css.values} aria-hidden={isAdvancedOpen || undefined}>
                      <span>
                        포트 <strong>{envPort || port.trim() || '없음'}</strong>
                      </span>{' '}
                      <span>
                        준비 확인 경로 <strong title={path.trim()}>{path.trim() || '없음'}</strong>
                      </span>
                    </span>
                  </span>
                }
                chevronPosition="start"
                isOpen={isAdvancedOpen}
                onOpenChange={setAdvancedOpen}
                animatedLayout={animatedLayout}
              >
                <div className={css.advancedFields}>
                  <TextInput
                    label="포트"
                    isDisabled={isLocked}
                    aria-describedby={adviceId}
                    width="100%"
                    inputMode="numeric"
                    autoComplete="off"
                    value={port}
                    onChange={edit(setPort)}
                    status={fieldError('port')}
                    statusVariant="detached"
                  />
                  <TextInput
                    label="준비 확인 경로"
                    isDisabled={isLocked}
                    aria-describedby={adviceId}
                    width="100%"
                    autoComplete="off"
                    hasSpellCheck={false}
                    autoCapitalize="none"
                    value={path}
                    onChange={edit(setPath)}
                    status={fieldError('path')}
                    statusVariant="detached"
                  />
                  <p id={adviceId}>
                    앱은 PORT 환경 변수로 받은 포트에서 요청을 받아야 합니다. 준비 확인 경로가 정상
                    응답하면 주소를 새 버전으로 바꿉니다.
                  </p>
                </div>
              </Collapsible>
            </div>
            {isUnsure && (
              <div role="alert">
                <Banner
                  status="warning"
                  title="앱이 만들어졌는지 알 수 없습니다"
                  description={
                    check.isError
                      ? '확인하지 못했습니다. 잠시 후 다시 확인해 주세요.'
                      : check.data?.result === 'absent'
                        ? '아직 찾지 못했습니다. 서버가 처리 중일 수 있으니 잠시 후 다시 확인해 주세요.'
                        : '응답을 받지 못했습니다. 확인한 뒤 다시 시도해 주세요.'
                  }
                  endContent={
                    <>
                      <Button
                        label="확인하기"
                        size="sm"
                        isLoading={check.isPending}
                        onClick={verify}
                      />
                      {check.data?.result === 'absent' && (
                        <Button label="다시 만들기" size="sm" onClick={retry} />
                      )}
                    </>
                  }
                />
              </div>
            )}
            {error && !field && !isUnsure && refusedAt === undefined && (
              <div role="alert">
                <Banner
                  status="error"
                  {...explainCreate(error, create.variables?.branch ?? '', apps.data?.limit)}
                  endContent={
                    code === 'github_reconnect_required' && (
                      <Button label="GitHub에 다시 연결" size="sm" href={NEW_APP_LOGIN_URL} />
                    )
                  }
                />
              </div>
            )}
            <div className={css.submit}>
              <Button
                type="submit"
                label="배포하기"
                variant="primary"
                isLoading={isSending}
                isDisabled={!branch || isUnsure}
              />
              {branch && (
                <p>
                  {`${branch} 브랜치의 최신 커밋을 배포하고, 이후 push할 때마다 다시 배포합니다.`}
                </p>
              )}
            </div>
          </>
        )}
      </form>
      {dialog}
    </>
  );
}

/** 다 읽기 전에도 기본 브랜치는 고를 수 있다. */
function branchOptions(repository: Repository, data: Branches | undefined): string[] {
  const branches = data?.items ?? [];
  return data?.isComplete || branches.includes(repository.default_branch)
    ? branches
    : [repository.default_branch, ...branches];
}

interface BranchPickerProps {
  repository: Repository;
  query: UseQueryResult<Branches>;
  value: string | undefined;
  onChange: (branch: string) => void;
  isGone: boolean;
  isDisabled: boolean;
}

function BranchPicker({
  repository,
  query,
  value,
  onChange,
  isGone,
  isDisabled,
}: BranchPickerProps) {
  const { full_name: fullName } = repository;
  const error = useFailure(query, fullName);
  const region = useRef<HTMLDivElement>(null);
  const isComplete = query.data?.isComplete ?? false;
  const options = branchOptions(repository, query.data);

  return (
    <div className={css.section} ref={region} tabIndex={-1}>
      {error && <Failure error={error} what="브랜치를" query={query} region={region} />}
      {isComplete && options.length === 0 ? (
        <div role="status">
          <Banner
            status="info"
            title="브랜치가 없습니다"
            description={`${fullName} 저장소에 코드를 푸시한 뒤 다시 선택해 주세요.`}
          />
        </div>
      ) : (
        (query.data || !error) && (
          <Select
            label="브랜치"
            width="100%"
            startIcon={<Icon name="branch" />}
            placeholder="브랜치 선택"
            hasSearch
            searchPlaceholder="브랜치 검색"
            emptySearchText={isComplete ? '검색 결과가 없습니다' : '불러오는 중'}
            isLoading={query.data === undefined}
            options={options}
            value={value}
            onChange={onChange}
            isDisabled={isDisabled}
            status={
              isGone
                ? {
                    type: 'error',
                    message: '선택한 브랜치를 찾을 수 없습니다. 다른 브랜치를 선택해 주세요.',
                  }
                : undefined
            }
            statusVariant="detached"
          />
        )
      )}
    </div>
  );
}

function LoadingRows() {
  return (
    <div className={`${css.list} ${css.loading}`}>
      <VisuallyHidden as="p" role="status">
        불러오는 중
      </VisuallyHidden>
      {[0, 1, 2].map((i) => (
        <div key={i} className={css.row}>
          <Skeleton width={160} height={14} index={i} />
        </div>
      ))}
    </div>
  );
}
