import { Avatar } from '@astryxdesign/core/Avatar';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { RadioList, RadioListItem } from '@astryxdesign/core/RadioList';
import { Selector } from '@astryxdesign/core/Selector';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { TextInput } from '@astryxdesign/core/TextInput';
import { type UseQueryResult, useQuery } from '@tanstack/react-query';
import { type ReactNode, type RefObject, useEffect, useRef, useState } from 'react';
import { Navigate, useSearchParams } from 'react-router';
import {
  ApiError,
  type Branches,
  type Installation,
  type Me,
  NEW_APP_LOGIN_URL,
  type Repositories,
  type Repository,
} from '../api';
import { AppFrame } from '../components/AppFrame';
import { EmptyState } from '../components/EmptyState';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { Loading } from '../components/Loading';
import { branchesQuery, installationsQuery, meQuery, repositoriesQuery } from '../queries';
import css from './NewApp.module.css';

const LOGIN_ERRORS: Record<string, string> = {
  cancelled: 'GitHub 연결을 취소했습니다.',
  expired: '연결 요청이 만료되었습니다. 다시 시도해 주세요.',
  github: 'GitHub에 연결할 수 없습니다. 잠시 후 다시 시도해 주세요.',
};
const OTHER_LOGIN_ERROR = 'GitHub에 연결하지 못했습니다. 잠시 후 다시 시도해 주세요.';

/** `/apps/new`. 로그인하지 않았으면 `/login`으로, 승인 전이면 `/`로 보낸다. */
export function NewApp() {
  const me = useQuery(meQuery);
  const [params] = useSearchParams();

  if (me.data === null) {
    const next = new URLSearchParams({ to: 'new-app' });
    const error = params.get('login_error');
    if (error !== null) next.set('login_error', error);
    return <Navigate to={`/login?${next}`} replace />;
  }
  // 내 정보를 읽지 못했을 때의 안내도 `/`에 있다.
  if (me.data === undefined ? me.isError : me.data.status !== 'approved') {
    return <Navigate to="/" replace />;
  }
  if (!me.data) return <Loading />;
  return <Source me={me.data} />;
}

function Source({ me }: { me: Me }) {
  const notice = useArrival();
  const installations = useQuery(installationsQuery);
  const list = installations.data?.installations;
  const [account, chooseAccount] = useAccount(list);
  const [repositoryId, setRepositoryId] = useState<number>();

  const repositories = useQuery({
    ...repositoriesQuery(account?.id ?? 0),
    enabled: account !== undefined,
  });
  const repository = repositories.data?.repositories.find(({ id }) => id === repositoryId);
  const branches = useQuery({
    ...branchesQuery(repository?.full_name ?? ''),
    enabled: repository !== undefined,
  });

  const installationsError = useFailure(installations, 'installations');
  const needsReconnect = [installations, repositories, branches].some(
    ({ error }) => error instanceof ApiError && error.code === 'github_reconnect_required',
  );
  const panel = useRef<HTMLDivElement>(null);

  return (
    <AppFrame me={me} title="저장소 선택">
      <title>저장소 선택 | Liftoff</title>
      <p className={css.about}>배포할 GitHub 저장소와 브랜치를 선택해 주세요.</p>
      <div className={css.panel} ref={panel} tabIndex={-1}>
        {notice}
        {needsReconnect ? (
          <Reconnect />
        ) : (
          <>
            {installationsError && (
              <Failure
                error={installationsError}
                what="저장소를"
                query={installations}
                region={panel}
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
                  }}
                  query={repositories}
                  value={repositoryId}
                  onChange={setRepositoryId}
                />
                <Help manageUrl={account.manage_url} installUrl={installations.data.install_url} />
                {repository && (
                  <BranchPicker key={repository.id} repository={repository} query={branches} />
                )}
              </>
            ) : installations.data ? (
              <Connect url={installations.data.install_url} />
            ) : (
              !installationsError && <LoadingRows />
            )}
          </>
        )}
      </div>
    </AppFrame>
  );
}

/** 주소에 적혀 온 결과를 한 번 읽어 안내로 바꾸고, 주소에서 지운다. GitHub가 붙인 설치 ID는 읽지 않는다. */
function useArrival(): ReactNode {
  const [params, setParams] = useSearchParams();
  const [{ loginError, isRequested }] = useState(() => ({
    loginError: params.get('login_error'),
    isRequested: params.get('setup_action') === 'request',
  }));
  const hasParams = params.size > 0;
  useEffect(() => {
    if (hasParams) setParams({}, { replace: true });
  }, [hasParams, setParams]);

  if (loginError !== null) {
    const known = Object.hasOwn(LOGIN_ERRORS, loginError) ? LOGIN_ERRORS[loginError] : undefined;
    return (
      <div role="alert">
        <Banner status="error" title={known ?? OTHER_LOGIN_ERROR} />
      </div>
    );
  }
  if (isRequested) {
    return (
      <div role="status">
        <Banner
          status="info"
          title="조직 관리자에게 승인을 요청했습니다"
          description="승인되면 여기에 저장소가 표시됩니다."
        />
      </div>
    );
  }
  return null;
}

const SEEN_KEY = 'liftoff-github-accounts';

interface Seen {
  account: number;
  all: number[];
}

function readSeen(): Seen | null {
  try {
    const seen = JSON.parse(sessionStorage.getItem(SEEN_KEY) ?? 'null');
    return Array.isArray(seen?.all) ? seen : null;
  } catch {
    return null;
  }
}

/** 보고 있는 계정. GitHub에 다녀오면 새로 연결한 계정을, 없으면 보던 계정을 먼저 보인다. */
function useAccount(list: Installation[] | undefined) {
  const [seen] = useState(readSeen);
  const [id, setId] = useState<number>();
  const account =
    list?.find((each) => each.id === id) ??
    (id === undefined && seen
      ? (list?.find((each) => !seen.all.includes(each.id)) ??
        list?.find((each) => each.id === seen.account))
      : undefined) ??
    list?.[0];
  if (account && account.id !== id) setId(account.id);

  const all = list && JSON.stringify(list.map((each) => each.id));
  useEffect(() => {
    if (!account || !all) return;
    try {
      sessionStorage.setItem(SEEN_KEY, `{"account":${account.id},"all":${all}}`);
    } catch {
      // 저장하지 못하면 첫 계정부터 보인다.
    }
  }, [account, all]);

  return [account, setId] as const;
}

/** 읽지 못한 이유. 처음 읽지 못해 다시 시도하는 동안에도 남겨, 누른 버튼이 사라지지 않게 한다. */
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
    // 적힌 시각에 바로 눌러도 되게 분 단위로 올린다.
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
  /** 조사까지 붙인 이름. */
  what: string;
  query: UseQueryResult<unknown>;
  /** 다시 읽으면 누른 버튼이 사라지므로 초점을 옮길 곳. */
  region: RefObject<HTMLElement | null>;
}

function Failure({ error, what, query, region }: FailureProps) {
  const retry = async () => {
    const { isSuccess } = await query.refetch();
    if (isSuccess) region.current?.focus({ preventScroll: true });
  };
  return (
    <div role="alert">
      <Banner
        status="error"
        {...explain(error, what)}
        endContent={
          <Button label="다시 시도" size="sm" isLoading={query.isFetching} onClick={retry} />
        }
      />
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

function Connect({ url }: { url: string }) {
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

function Help({ manageUrl, installUrl }: { manageUrl: string; installUrl: string }) {
  return (
    <div className={css.help}>
      <p>찾는 저장소가 없나요? {ORGANIZATION_HELP}</p>
      <div className={css.buttons}>
        <Button label="연결할 저장소 변경" size="sm" href={manageUrl} />
        <Button label="계정·조직 추가" size="sm" href={installUrl} />
      </div>
    </div>
  );
}

interface RepositoryPickerProps {
  accounts: Installation[];
  account: Installation;
  onAccount: (id: number) => void;
  query: UseQueryResult<Repositories>;
  value: number | undefined;
  onChange: (id: number) => void;
}

function RepositoryPicker({
  accounts,
  account,
  onAccount,
  query,
  value,
  onChange,
}: RepositoryPickerProps) {
  const [search, setSearch] = useState('');
  const error = useFailure(query, String(account.id));
  const region = useRef<HTMLDivElement>(null);

  const all = query.data?.repositories;
  const word = search.trim().toLowerCase();
  const found = all?.filter(({ name }) => name.toLowerCase().includes(word));
  const isGone = value !== undefined && all !== undefined && !all.some(({ id }) => id === value);

  return (
    <div className={css.section} ref={region} tabIndex={-1}>
      <div className={css.filters}>
        <Selector
          label="GitHub 계정"
          width="100%"
          placement="below"
          options={accounts.map(({ id, account: { login, avatar_url } }) => ({
            value: String(id),
            label: login,
            // 사진에도 이름이 붙어, 그대로 두면 스크린 리더가 이름을 두 번 읽는다.
            icon: (
              <span className={css.avatar} aria-hidden="true">
                <Avatar src={avatar_url} name={login} alt="" size={20} tooltip={false} />
              </span>
            ),
          }))}
          value={String(account.id)}
          onChange={(id) => onAccount(Number(id))}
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
          onChange={setSearch}
        />
      </div>
      {error && <Failure error={error} what="저장소를" query={query} region={region} />}
      {isGone && (
        <div role="status">
          <Banner
            status="warning"
            title="선택한 저장소에 접근할 수 없습니다"
            description="다른 저장소를 선택해 주세요."
          />
        </div>
      )}
      {found === undefined ? (
        !error && <LoadingRows />
      ) : found.length > 0 ? (
        <div className={css.list}>
          <RadioList
            label="저장소"
            isLabelHidden
            size="sm"
            value={String(value ?? '')}
            onChange={(id) => onChange(Number(id))}
          >
            {found.map(({ id, name, private: isPrivate }) => (
              <RadioListItem
                key={id}
                className={css.row}
                value={String(id)}
                label={
                  <span className={css.name}>
                    <span>{name}</span>
                    {isPrivate && (
                      <span className={css.private}>
                        <Icon name="lock" /> 비공개
                      </span>
                    )}
                  </span>
                }
              />
            ))}
          </RadioList>
        </div>
      ) : (
        <div role="status">
          <EmptyState title={word ? '검색 결과가 없습니다' : '표시할 저장소가 없습니다'} />
        </div>
      )}
      {query.data?.truncated && (
        <p className={css.small}>
          저장소가 많아 1,000개만 표시합니다. 찾는 저장소가 없으면 GitHub에서 필요한 저장소만 선택해
          주세요.
        </p>
      )}
    </div>
  );
}

interface BranchPickerProps {
  repository: Repository;
  query: UseQueryResult<Branches>;
}

function BranchPicker({ repository, query }: BranchPickerProps) {
  const { full_name: fullName, default_branch: defaultBranch } = repository;
  const [chosen, setChosen] = useState<string>();
  const error = useFailure(query, fullName);
  const region = useRef<HTMLDivElement>(null);

  const { branches, truncated } = query.data ?? { branches: [], truncated: false };
  // 읽는 동안과, 일부만 읽어 기본 브랜치가 빠졌을 때도 기본 브랜치는 고를 수 있다.
  const options =
    (query.data && !truncated) || branches.includes(defaultBranch)
      ? branches
      : [defaultBranch, ...branches];
  const value = [chosen, defaultBranch].find((name) => name && options.includes(name));

  return (
    <div className={css.section} ref={region} tabIndex={-1}>
      {error && <Failure error={error} what="브랜치를" query={query} region={region} />}
      {query.data && branches.length === 0 ? (
        <div role="status">
          <Banner
            status="info"
            title="브랜치가 없습니다"
            description={`${fullName} 저장소에 코드를 푸시한 뒤 다시 선택해 주세요.`}
          />
        </div>
      ) : (
        (query.data || !error) && (
          <Selector
            label="브랜치"
            description={fullName}
            width="100%"
            startIcon={<Icon name="branch" />}
            placeholder="브랜치 선택"
            hasSearch
            searchPlaceholder="브랜치 검색"
            emptySearchText="검색 결과가 없습니다"
            isLoading={query.data === undefined}
            options={options}
            value={value}
            onChange={setChosen}
          />
        )
      )}
      {truncated && <p className={css.small}>브랜치가 많아 1,000개만 표시합니다.</p>}
    </div>
  );
}

function LoadingRows() {
  return (
    <div className={`${css.list} ${css.loading}`}>
      <p className={css.hidden} role="status">
        불러오는 중
      </p>
      {[0, 1, 2].map((i) => (
        <div key={i} className={css.row}>
          <Skeleton width={160} height={14} index={i} />
        </div>
      ))}
    </div>
  );
}
