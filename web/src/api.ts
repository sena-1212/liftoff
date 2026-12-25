import { syncClock } from './clock';
import type { ListPage } from './listing';

export type Status = 'pending' | 'approved' | 'revoked';

export interface Me {
  login: string;
  avatar_url: string;
  status: Status;
  admin: boolean;
}

export interface User extends Me {
  id: number;
  created_at: string;
}

export const LOGIN_URL = '/api/auth/github/login';
/** 로그인이나 다시 연결이 끝나면 `/apps/new`로 돌아온다. */
export const NEW_APP_LOGIN_URL = `${LOGIN_URL}?to=new-app`;
export const PAGE_SIZE = 10;

const TIMEOUT_MS = 15_000;

export class ApiError extends Error {
  readonly status: number;
  /** 서버의 `error.code`. 서버의 답이 아니면 없다. */
  readonly code?: string;
  /** 요청 한도를 넘었을 때 다시 할 수 있는 시각. */
  readonly retryAt?: Date;
  /** 거절된 환경 변수의 이름. */
  readonly envName?: string;

  constructor(status: number, message: string, code?: string, retryAt?: Date, envName?: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.retryAt = retryAt;
    this.envName = envName;
  }
}

/** 요청이 처리됐는지 알 수 없는 오류. 응답이 없거나, 프록시 등이 5xx로 끊어 오류 코드가 없다. */
export function isOutcomeUnknown(error: unknown): boolean {
  return !(error instanceof ApiError) || (error.status >= 500 && error.code === undefined);
}

/** `Retry-After`는 초 수이거나 날짜다. */
function retryAt(header: string | null): Date | undefined {
  if (!header) return undefined;
  const seconds = Number(header);
  if (seconds > 0) return new Date(Date.now() + seconds * 1000);
  const date = Date.parse(header);
  return Number.isNaN(date) ? undefined : new Date(date);
}

async function toApiError(res: Response, request: string): Promise<ApiError> {
  const body = await res.json().catch(() => null);
  return new ApiError(
    res.status,
    `${request}: ${res.status}`,
    body?.error?.code,
    retryAt(res.headers.get('Retry-After')),
    body?.error?.name,
  );
}

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  const timeout = AbortSignal.timeout(TIMEOUT_MS);
  const sentAt = Date.now();
  const res = await fetch(path, {
    ...init,
    headers: init.body
      ? { Accept: 'application/json', 'Content-Type': 'application/json' }
      : { Accept: 'application/json' },
    signal: init.signal ? AbortSignal.any([init.signal, timeout]) : timeout,
  });
  syncClock(res.headers.get('Date'), sentAt, Date.now());
  if (!res.ok) throw await toApiError(res, `${init.method ?? 'GET'} ${path}`);
  return res;
}

/** 로그인하지 않았으면 null이다. */
export async function getMe(signal?: AbortSignal): Promise<Me | null> {
  try {
    return await (await request('/api/me', { signal })).json();
  } catch (error) {
    if (error instanceof ApiError && error.status === 401) return null;
    throw error;
  }
}

export async function logout(): Promise<void> {
  try {
    await request('/api/auth/logout', { method: 'POST' });
  } catch (error) {
    // 세션이 이미 끝났으면 로그아웃된 것과 같다.
    if (!(error instanceof ApiError && error.status === 401)) throw error;
  }
}

export interface UserPage {
  users: User[];
  total: number;
}

export async function listUsers(
  status: Status,
  page: number,
  signal?: AbortSignal,
): Promise<UserPage> {
  const query = new URLSearchParams({ status, page: String(page), limit: String(PAGE_SIZE) });
  return (await request(`/api/admin/users?${query}`, { signal })).json();
}

export type StatusAction = 'approve' | 'revoke';

export async function changeStatus(id: number, action: StatusAction): Promise<User> {
  return (await request(`/api/admin/users/${id}/${action}`, { method: 'POST' })).json();
}

export interface Installation {
  id: number;
  account: { login: string; avatar_url: string };
}

export interface InstallationPage extends ListPage<Installation> {
  /** 저장소를 연결하거나 바꾸는 GitHub 화면. */
  installUrl: string;
}

export async function listInstallations(
  page: number,
  signal?: AbortSignal,
): Promise<InstallationPage> {
  const response = await request(`/api/github/installations?page=${page}`, { signal });
  const { installations, last_page, install_url } = await response.json();
  return { items: installations, last: last_page, installUrl: install_url };
}

export interface Repository {
  id: number;
  name: string;
  full_name: string;
  private: boolean;
  default_branch: string;
  /** 마지막으로 푸시한 시각. GitHub가 주지 않으면 null이다. */
  pushed_at: string | null;
}

export async function listRepositories(
  installationId: number,
  page: number,
  signal?: AbortSignal,
): Promise<ListPage<Repository>> {
  const path = `/api/github/installations/${installationId}/repositories?page=${page}`;
  const { repositories, last_page, total_count } = await (await request(path, { signal })).json();
  return { items: repositories, last: last_page, total: total_count };
}

export async function listBranches(
  fullName: string,
  page: number,
  signal?: AbortSignal,
): Promise<ListPage<string>> {
  const name = fullName.split('/').map(encodeURIComponent).join('/');
  const path = `/api/github/repositories/${name}/branches?page=${page}`;
  const { branches, last_page } = await (await request(path, { signal })).json();
  return { items: branches, last: last_page };
}

export type DeploymentStatus =
  'queued' | 'running' | 'verifying' | 'succeeded' | 'failed' | 'skipped' | 'canceled';

export type DeploymentTrigger =
  | 'push'
  | 'app_create'
  | 'deploy_latest'
  | 'redeploy'
  | 'rollback'
  | 'auto_deploy_resume'
  | 'restore'
  | 'env_change';

/** 실패·취소·건너뜀·대기의 이유. */
export interface Reason {
  code: string;
  detail?: {
    /** 빌드 출력의 끝부분. */
    output?: string;
    timeout_seconds?: number;
    port?: number;
    path?: string;
    reset_at?: string;
  };
}

export interface Deployment {
  id: number;
  trigger: DeploymentTrigger;
  status: DeploymentStatus;
  /** 커밋이 정해지기 전이면 비어 있다. */
  commit_sha: string;
  commit_message?: string;
  created_at: string;
  started_at?: string | null;
  finished_at?: string | null;
  reason?: Reason | null;
  redeployable: boolean;
}

export interface ServingVersion {
  commit_sha: string;
  commit_message?: string;
  started_at?: string | null;
}

/** `checking`은 프록시 상태가 기록과 달라 서비스 중인지 확인하는 중이다. */
export type ServiceState = 'serving' | 'checking' | 'none';

/** 앱 주인의 지금 주기 빌드 시간. */
export interface Usage {
  used_minutes: number;
  limit_minutes: number;
  reset_at: string;
}

/** 일시 중지·재개·삭제는 서버가 비동기로 처리해 중간 상태가 있다. */
export type AppState = 'active' | 'taking_down' | 'down' | 'restoring' | 'deleting';

export interface App {
  /** 같은 이름으로 다시 만든 앱과 구분한다. */
  id: number;
  state: AppState;
  /** 관리자가 일시 중지한 이유와 시각. */
  takedown: { reason: string; at: string } | null;
  name: string;
  url: string;
  repository: { full_name: string; html_url: string };
  branch: string;
  port: number;
  health_path: string;
  /** 주소에서 응답하는 버전이 있는지. 마지막 배포의 결과와 다를 수 있다. */
  serving: boolean;
  serving_version: ServingVersion | null;
  service_state: ServiceState;
  last_deployment: Deployment | null;
  access: { lost: boolean; reason?: string; reconnect_url?: string };
  /** 저장한 환경 변수가 서비스 중인 버전에 적용되지 않았다. 관리자 응답에는 없다. */
  env_unapplied?: boolean;
  /** 지금 저장된 환경 변수를 쓰는 배포가 대기 중이거나 진행 중이다. 관리자 응답에는 없다. */
  env_deploying?: boolean;
  /** 방법을 고르지 않고 배포하면 새로 빌드한다. 옛 서버와 관리자 응답에는 없다. */
  env_needs_build?: boolean;
}

export interface DeployContext {
  deploy_latest_enabled: boolean;
  /** 옛 서버가 답하면 없다. */
  usage?: Usage;
}

export interface Apps extends DeployContext {
  apps: App[];
  limit: number;
  /** 상한에 드는 앱 수. 삭제 중이어도 주소가 응답하면 센다. */
  count: number;
}

export async function listApps(signal?: AbortSignal): Promise<Apps> {
  return (await request('/api/apps', { signal })).json();
}

export interface NewApp {
  name: string;
  owner: string;
  repo: string;
  branch: string;
  port: number;
  health_path: string;
  env?: EnvSet[];
}

export async function createApp(app: NewApp): Promise<App> {
  return (
    await request('/api/apps', {
      method: 'POST',
      body: JSON.stringify(app),
    })
  ).json();
}

export type AppDetail = App & DeployContext;

/** 이름으로 내 앱 하나를 읽는다. 없으면 null이다. */
export async function getApp(name: string, signal?: AbortSignal): Promise<AppDetail | null> {
  try {
    return await (await request(`/api/apps/${encodeURIComponent(name)}`, { signal })).json();
  } catch (error) {
    if (error instanceof ApiError && error.status === 404 && error.code === 'app_not_found') {
      return null;
    }
    throw error;
  }
}

export interface EnvVar {
  name: string;
  secret: boolean;
  /** Secret과, 서버가 읽지 못한 Variable에는 없다. */
  value?: string;
}

/** 값이 없으면 지금 값을, 종류가 없으면 지금 종류나 이름의 기본 종류를 쓴다. */
export interface EnvSet {
  name: string;
  value?: string;
  secret?: boolean;
}

export interface EnvChange {
  set?: EnvSet[];
  unset?: string[];
}

const envPath = (app: Pick<App, 'name' | 'id'>, rest = '') =>
  `/api/apps/${encodeURIComponent(app.name)}/env${rest}?id=${app.id}`;

export async function getEnv(
  app: Pick<App, 'name' | 'id'>,
  signal?: AbortSignal,
): Promise<EnvVar[]> {
  return (await (await request(envPath(app), { signal })).json()).variables;
}

export async function saveEnv(app: Pick<App, 'name' | 'id'>, change: EnvChange): Promise<EnvVar[]> {
  const body = JSON.stringify(change);
  return (await (await request(envPath(app), { method: 'PATCH', body })).json()).variables;
}

/**
 * 서비스 중인 커밋을 저장한 환경 변수로 배포하고 배포의 ID를 돌려준다.
 * `rebuild`가 없으면 새로 빌드할지 서버가 정한다.
 */
export async function deployEnv(app: Pick<App, 'name' | 'id'>, rebuild?: boolean): Promise<number> {
  const body = rebuild === undefined ? undefined : JSON.stringify({ rebuild });
  return (await (await request(envPath(app, '/deployments'), { method: 'POST', body })).json())
    .deployment_id;
}

const deploymentsPath = (app: Pick<App, 'name'>) =>
  `/api/apps/${encodeURIComponent(app.name)}/deployments`;

export async function deployLatest(app: Pick<App, 'name' | 'id'>): Promise<void> {
  await request(`${deploymentsPath(app)}?id=${app.id}`, { method: 'POST' });
}

/** 그 배포의 커밋을 다시 배포하고 새 배포의 ID를 돌려준다. */
export async function redeploy(
  app: Pick<App, 'name' | 'id'>,
  deploymentId: number,
): Promise<number> {
  const path = `${deploymentsPath(app)}/${deploymentId}/redeploy?id=${app.id}`;
  return (await (await request(path, { method: 'POST' })).json()).deployment_id;
}

/** 목록의 이유에는 빌드 출력이 없다. */
export interface HistoryDeployment extends Deployment {
  app: { id: number; name: string; branch: string; repository_url: string };
  /** 지금 주소에서 응답하는 배포인지. */
  serving: boolean;
}

export interface DeploymentPage {
  deployments: HistoryDeployment[];
  next_before: number | null;
}

export interface DeploymentDetail extends HistoryDeployment {
  latest: boolean;
  serving_version: ServingVersion | null;
  /** 옛 서버가 답하면 `stages`와 `logs`가 없다. */
  stages?: DeploymentStage[];
  logs?: LogSummary;
}

export type StageName = 'source' | 'build' | 'deploy';

export type StageStatus =
  'waiting' | 'running' | 'verifying' | 'succeeded' | 'failed' | 'canceled' | 'skipped';

export interface DeploymentStage {
  name: StageName;
  status: StageStatus;
  started_at: string | null;
  finished_at: string | null;
}

export interface LogSummary {
  /** `legacy`는 출력 끝부분만 있는 예전 기록, `expired`는 보관 기간이 지난 것이다. */
  state: 'stored' | 'legacy' | 'expired' | 'none';
  /** 서버가 로그 일부를 받지 못했다. */
  missing: boolean;
  /** 크기 상한으로 앞부분을 지웠으면 남은 첫 줄의 번호. */
  trimmed_before_line: number | null;
}

export interface LogChunk {
  seq: number;
  stage: 'source' | 'build';
  first_line: number;
  text: string;
}

export interface LogPage {
  /** 다시 빌드하면 바뀐다. */
  generation: number;
  chunks: LogChunk[];
  /** 이어서 읽을 `after` 값. */
  next: number | null;
  complete: boolean;
}

/** `in_progress`는 대기·배포 중·확인 중이다. */
export type DeploymentFilterStatus =
  'in_progress' | 'succeeded' | 'failed' | 'skipped' | 'canceled';

export interface DeploymentFilter {
  app: number | null;
  status: DeploymentFilterStatus | null;
}

/** 내 배포를 최신순으로 읽는다. `before`가 있으면 그보다 먼저 만든 것부터, `limit`이 있으면 그만큼만이다. */
export async function listDeployments(
  { app, status }: DeploymentFilter,
  { before, limit }: { before?: number; limit?: number } = {},
  signal?: AbortSignal,
): Promise<DeploymentPage> {
  const query = new URLSearchParams();
  if (app !== null) query.set('app', String(app));
  if (status !== null) query.set('status', status);
  if (before !== undefined) query.set('before', String(before));
  if (limit !== undefined) query.set('limit', String(limit));
  return (await request(`/api/deployments${query.size ? `?${query}` : ''}`, { signal })).json();
}

/** 내 배포 하나를 읽는다. 없으면 null이다. */
export async function getDeployment(
  id: number,
  signal?: AbortSignal,
): Promise<DeploymentDetail | null> {
  try {
    return await (await request(`/api/deployments/${id}`, { signal })).json();
  } catch (error) {
    if (
      error instanceof ApiError &&
      error.status === 404 &&
      error.code === 'deployment_not_found'
    ) {
      return null;
    }
    throw error;
  }
}

/** `after` 뒤의 로그를 읽는다. 배포가 없으면 null이다. */
export async function getDeploymentLogs(
  id: number,
  after: number | null,
  signal?: AbortSignal,
): Promise<LogPage | null> {
  const query = after === null ? '' : `?after=${after}`;
  try {
    return await (await request(`/api/deployments/${id}/logs${query}`, { signal })).json();
  } catch (error) {
    if (
      error instanceof ApiError &&
      error.status === 404 &&
      error.code === 'deployment_not_found'
    ) {
      return null;
    }
    throw error;
  }
}

/** 앱을 삭제한다. 이름과 ID가 같은 앱을 가리키지 않으면 404다. */
export async function deleteApp(app: Pick<App, 'name' | 'id'>): Promise<App> {
  const path = `/api/apps/${encodeURIComponent(app.name)}?id=${app.id}`;
  return (await request(path, { method: 'DELETE' })).json();
}

export interface AdminApp extends App {
  owner: { id: number; login: string };
  /** 일시 중지·재개마다 늘어난다. 보낸 값이 다르면 409다. */
  version: number;
  takedown: { reason: string; at: string; by_login: string } | null;
}

export interface AdminAppPage {
  apps: AdminApp[];
  total: number;
}

export type AdminAppFilter = 'all' | 'taken_down';

export async function listAdminApps(
  filter: AdminAppFilter,
  page: number,
  signal?: AbortSignal,
): Promise<AdminAppPage> {
  const query = new URLSearchParams({ filter, page: String(page), limit: String(PAGE_SIZE) });
  return (await request(`/api/admin/apps?${query}`, { signal })).json();
}

export async function takeDownApp(
  app: Pick<AdminApp, 'id' | 'version'>,
  reason: string,
): Promise<AdminApp> {
  const body = JSON.stringify({ reason, version: app.version });
  return (await request(`/api/admin/apps/${app.id}/takedown`, { method: 'POST', body })).json();
}

export async function restoreApp(app: Pick<AdminApp, 'id' | 'version'>): Promise<AdminApp> {
  const body = JSON.stringify({ version: app.version });
  return (await request(`/api/admin/apps/${app.id}/restore`, { method: 'POST', body })).json();
}
