import { vi } from 'vitest';
import type {
  AdminApp,
  App,
  Deployment,
  DeploymentDetail,
  DeploymentStage,
  EnvChange,
  EnvSet,
  HistoryDeployment,
  Installation,
  LogChunk,
  LogSummary,
  Me,
  NewApp,
  Repository,
  Status,
  Usage,
  User,
} from '../api';
import { syncClock } from '../clock';

type Reply = { status: number; body?: unknown; headers?: Record<string, string> };

const error = (status: number, code: string): Reply => ({
  status,
  body: { error: { code, message: code } },
});

export const INSTALL_URL = 'https://github.com/apps/liftoff-test/installations/new';

type Handler = (url: URL, init?: RequestInit) => Reply | Promise<Reply>;

/** 실제 fetch처럼 취소하면 기다리던 요청이 그 이유로 끝난다. */
function abortable<T>(signal: AbortSignal | null | undefined, work: Promise<T>): Promise<T> {
  if (!signal) return work;
  return new Promise<T>((resolve, reject) => {
    if (signal.aborted) return reject(signal.reason);
    signal.addEventListener('abort', () => reject(signal.reason), { once: true });
    work.then(resolve, reject);
  });
}

/** 저장한 환경 변수. `version`은 값이나 종류가 바뀔 때, Secret은 다시 넣을 때마다 바뀐다. */
interface StoredEnv {
  name: string;
  value: string;
  secret: boolean;
  version: string;
}

const versionOf = (vars: StoredEnv[]) =>
  vars.map((each) => `${each.name} ${each.version}`).join('\n');

/** API 계약대로 답하는 가짜 서버. `override`에 넣은 요청은 그 답을 먼저 쓴다. 쿼리까지 적으면 그 요청만이다. */
export class FakeServer {
  me: Me | null = null;
  users: User[] = [];
  installations: Installation[] = [];
  /** 설치 ID별 저장소. */
  repositories: Record<number, { repositories: Repository[] }> = {};
  /** `소유자/저장소`별 브랜치. */
  branches: Record<string, { branches: string[] }> = {};
  apps: App[] = [];
  /** 관리 화면의 모든 사용자 앱. */
  adminApps: AdminApp[] = [];
  appLimit = 3;
  /** 앱의 마지막 배포보다 앞선 배포들. 마지막 배포는 앱에 있다. */
  history: { app: App; deployment: Deployment }[] = [];
  /** 지금 서비스 중인 배포의 ID. */
  serving = new Set<number>();
  deployLatestEnabled = true;
  /** 배포 ID별 단계. 없으면 배포 기록에 맞춰 만든다. */
  stages = new Map<number, DeploymentStage[]>();
  /** 배포 ID별 로그 요약. 없으면 출력이 있을 때 `legacy`, 없으면 `none`이다. */
  logs = new Map<number, LogSummary>();
  /** 배포 ID별 저장한 로그. */
  buildLogs = new Map<number, { generation: number; chunks: LogChunk[]; complete: boolean }>();
  /** 로그 한 번에 담는 조각 수. */
  logPage = 100;
  usage: Usage = { used_minutes: 12, limit_minutes: 200, reset_at: RESET_AT };
  /** 앱 ID별로 저장한 환경 변수. 넣을 때는 `setEnv`를 쓴다. */
  env = new Map<number, StoredEnv[]>();
  /** 앱 ID별로 서비스 중인 버전이 쓰는 환경 변수의 버전. */
  private servedEnv = new Map<number, string>();
  /** 시작한 배포 ID별로 고정한 환경 변수의 버전. */
  private pinnedEnv = new Map<number, string>();
  /** 끝나지 않은 롤백이 있는 앱 ID. */
  rollingBack = new Set<number>();
  /** 보낸 앱 만들기 요청의 본문. */
  posted: NewApp[] = [];
  requests: string[] = [];
  /** 요청별로 보낸 본문. 같은 요청을 여러 번 보냈으면 마지막 것이다. */
  bodies = new Map<string, unknown>();
  override = new Map<string, Handler>();

  /** 서버 시계가 기기 시계보다 빠른 만큼(ms). */
  clockAhead = 0;

  constructor() {
    // 앞 시험에서 맞춘 시계를 0으로 되돌린다.
    syncClock(new Date(0).toUTCString(), 1000, 0);
    vi.stubGlobal('fetch', async (path: string, init?: RequestInit) => {
      const url = new URL(path, 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      this.requests.push(`${init?.method ?? 'GET'} ${path}`);
      const sent = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      if (key === 'POST /api/apps') this.posted.push(sent);
      if (sent !== undefined) this.bodies.set(`${init?.method ?? 'GET'} ${url.pathname}`, sent);
      const override =
        this.override.get(`${init?.method ?? 'GET'} ${path}`) ?? this.override.get(key);
      const { status, body, headers } = await abortable(
        init?.signal,
        Promise.resolve(override?.(url, init) ?? this.reply(key, url, sent)),
      );
      return new Response(body === undefined ? null : JSON.stringify(body), {
        status,
        headers: { Date: new Date(Date.now() + this.clockAhead).toUTCString(), ...headers },
      });
    });
  }

  /** 그 요청에 보낸 쿼리 매개변수들. 순서와 상관없이 비교할 수 있다. */
  queries(request: string): Record<string, string>[] {
    return this.requests
      .filter((each) => each === request || each.startsWith(`${request}?`))
      .map((each) =>
        Object.fromEntries(new URL(each.slice(request.length), 'http://x').searchParams),
      );
  }

  fail(key: string, status: number, code = 'test', headers?: Record<string, string>) {
    this.override.set(key, () => ({ ...error(status, code), headers }));
  }

  /** 그 조회의 답을 붙잡는다. 돌려준 함수를 부르면 그때의 값으로 답한다. */
  hold(key: string): () => void {
    let release = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    this.override.set(key, async (url) => {
      await gate;
      return this.reply(key, url, undefined);
    });
    return () => {
      this.override.delete(key);
      release();
    };
  }

  /** 그 앱의 지난 배포로 남긴다. */
  record(app: App, ...deployments: Deployment[]) {
    this.history.push(...deployments.map((each) => ({ app, deployment: each })));
  }

  /** 삭제하지 않은 내 앱의 배포를 최신순으로. */
  private entries() {
    const last = this.apps.flatMap((app) =>
      app.last_deployment ? [{ app, deployment: app.last_deployment }] : [],
    );
    return [...this.history.filter(({ app }) => this.apps.includes(app)), ...last].sort(
      (a, b) => b.deployment.id - a.deployment.id,
    );
  }

  private item({ app, deployment }: { app: App; deployment: Deployment }): HistoryDeployment {
    return {
      ...deployment,
      app: {
        id: app.id,
        name: app.name,
        branch: app.branch,
        repository_url: app.repository.html_url,
      },
      serving: this.serving.has(deployment.id),
    };
  }

  private historyReply(url: URL): Reply {
    if (!this.isOwner()) return error(403, 'approval_required');
    const status = url.searchParams.get('status');
    const statuses =
      status === 'in_progress' ? ['queued', 'running', 'verifying'] : status && [status];
    const app = Number(url.searchParams.get('app'));
    const before = Number(url.searchParams.get('before'));
    const limit = Number(url.searchParams.get('limit') ?? 20);
    const found = this.entries().filter(
      (each) =>
        (!app || each.app.id === app) &&
        (!before || each.deployment.id < before) &&
        (!statuses || statuses.includes(each.deployment.status)),
    );
    const deployments = found.slice(0, limit).map((each) => {
      const { reason, ...item } = this.item(each);
      if (!reason?.detail) return { ...item, reason };
      // 목록에는 빌드 출력을 담지 않는다.
      const { output: _, ...detail } = reason.detail;
      return { ...item, reason: { ...reason, detail } };
    });
    const next = found.length > limit ? (deployments.at(-1)?.id ?? null) : null;
    return { status: 200, body: { deployments, next_before: next } };
  }

  private deploymentReply(id: number): Reply {
    if (!this.isOwner()) return error(403, 'approval_required');
    const found = this.entries().find((each) => each.deployment.id === id);
    if (!found) return error(404, 'deployment_not_found');
    const body: DeploymentDetail = {
      ...this.item(found),
      latest: found.app.last_deployment?.id === id,
      serving_version: found.app.serving ? found.app.serving_version : null,
      stages: this.stages.get(id) ?? stagesOf(found.deployment),
      logs: this.logs.get(id) ?? {
        state: found.deployment.reason?.detail?.output ? 'legacy' : 'none',
        missing: false,
        trimmed_before_line: null,
      },
    };
    return { status: 200, body };
  }

  /** 저장한 로그를 만들거나 뒤에 잇고, 상세가 `stored`로 답하게 한다. */
  log(id: number, stage: LogChunk['stage'], lines: string[], more: { complete?: boolean } = {}) {
    const found = this.buildLogs.get(id) ?? { generation: 1, chunks: [], complete: false };
    const last = found.chunks.at(-1);
    if (lines.length) {
      found.chunks.push({
        seq: (last?.seq ?? 0) + 1,
        stage,
        first_line: last ? last.first_line + last.text.split('\n').length : 1,
        text: lines.join('\n'),
      });
    }
    found.complete = more.complete ?? found.complete;
    this.buildLogs.set(id, found);
    if (!this.logs.has(id)) {
      this.logs.set(id, { state: 'stored', missing: false, trimmed_before_line: null });
    }
  }

  private logReply(id: number, url: URL): Reply {
    if (this.deploymentReply(id).status !== 200) return this.deploymentReply(id);
    const found = this.buildLogs.get(id) ?? { generation: 1, chunks: [], complete: false };
    const after = Number(url.searchParams.get('after') ?? 0);
    const rest = found.chunks.filter((each) => each.seq > after);
    const chunks = rest.slice(0, this.logPage);
    const next = rest.length > chunks.length ? (chunks.at(-1)?.seq ?? null) : null;
    return {
      status: 200,
      body: { generation: found.generation, chunks, next, complete: found.complete && !next },
    };
  }

  /** 이미 저장돼 서비스 중인 버전에도 적용된 환경 변수로 둔다. */
  setEnv(target: App, set: EnvSet[]) {
    this.env.set(target.id, []);
    const refused = this.changeEnv(target.id, { set });
    if (refused) throw new Error(JSON.stringify(refused.body));
    this.servedEnv.set(target.id, this.envVersion(target.id));
  }

  /** 다른 화면에서 저장한 것처럼 바꾼다. */
  changeEnv(id: number, { set = [], unset = [] }: EnvChange): Reply | undefined {
    const vars = new Map((this.env.get(id) ?? []).map((each) => [each.name, each]));
    for (const name of unset) vars.delete(name);
    for (const { name, value, secret: wanted } of set) {
      const old = vars.get(name);
      const isPlain = name === 'PORT' || /^(VITE_|NEXT_PUBLIC_|REACT_APP_)/.test(name);
      const secret = wanted ?? old?.secret ?? !isPlain;
      const port = Number(value);
      const code = !/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)
        ? 'invalid_env_name'
        : name.startsWith('LIFTOFF_')
          ? 'reserved_env_name'
          : name === 'PORT' && secret
            ? 'secret_env_port'
            : old?.secret && !secret
              ? 'env_secret_to_plain'
              : value === undefined && !old
                ? 'env_value_required'
                : value?.includes('\0')
                  ? 'invalid_env_value'
                  : name === 'PORT' &&
                      value !== undefined &&
                      !(/^[0-9]{1,5}$/.test(value) && port >= 1 && port <= 65_535)
                    ? 'invalid_env_port'
                    : undefined;
      if (code) return { status: 400, body: { error: { code, message: code, name } } };
      const next = value ?? old?.value ?? '';
      const isKept = secret && old?.secret && value === undefined;
      const version = isKept ? old.version : secret ? `secret ${nextVersion++}` : `plain ${next}`;
      vars.set(name, { name, value: next, secret, version });
    }
    const all = [...vars.values()].sort((a, b) => (a.name < b.name ? -1 : 1));
    const bytes = new TextEncoder();
    const size = all.reduce((sum, { name, value }) => sum + bytes.encode(name + value).length, 0);
    if (size > 65_536) return error(400, 'env_too_large');
    this.env.set(id, all);
    return undefined;
  }

  private envVersion = (id: number) => versionOf(this.env.get(id) ?? []);

  /** 대기 중인 마지막 배포를 시작한다. 그때 저장된 환경 변수를 끝까지 쓴다. */
  start(target: App) {
    const last = target.last_deployment;
    if (!last) throw new Error('배포가 없다');
    this.pinnedEnv.set(last.id, this.envVersion(target.id));
    target.last_deployment = { ...last, status: 'running', started_at: NOW };
  }

  /** 시작한 마지막 배포를 끝낸다. */
  finish(target: App, status: 'succeeded' | 'failed') {
    const last = target.last_deployment;
    if (!last) throw new Error('배포가 없다');
    target.last_deployment = { ...last, status, finished_at: NOW };
    if (status === 'failed') return;
    target.serving = true;
    this.servedEnv.set(target.id, this.pinnedEnv.get(last.id) ?? '');
  }

  /** 주인의 앱 응답에 담는 환경 변수의 상태. */
  private envState({ id, serving, last_deployment: last }: App) {
    const saved = this.envVersion(id);
    const used = last?.status === 'queued' ? saved : last && (this.pinnedEnv.get(last.id) ?? '');
    const isMoving = ['queued', 'running', 'verifying'].includes(last?.status ?? '');
    return {
      env_unapplied: serving && saved !== (this.servedEnv.get(id) ?? ''),
      env_deploying: isMoving && used === saved,
      env_needs_build: this.needsBuild(id),
    };
  }

  /** 서비스 중인 버전과 일반 변수가 하나라도 다르면 새로 빌드한다. */
  private needsBuild(id: number) {
    const plain = (version = '') =>
      version
        .split('\n')
        .filter((each) => !each.includes(' secret '))
        .join('\n');
    return plain(this.envVersion(id)) !== plain(this.servedEnv.get(id));
  }

  private envReply(method: string, name: string, url: URL, change: EnvChange): Reply {
    if (!this.isOwner()) return error(403, 'approval_required');
    const found = this.apps.find((each) => each.name === name);
    if (!found) return error(404, 'app_not_found');
    if (method === 'PATCH') {
      if (this.me?.status !== 'approved' && !this.me?.admin) return error(403, 'approval_required');
      if (String(found.id) !== url.searchParams.get('id')) return error(404, 'app_not_found');
      if (found.state === 'deleting') return error(409, 'app_deleting');
      const refused = this.changeEnv(found.id, change);
      if (refused) return refused;
    }
    const variables = (this.env.get(found.id) ?? []).map(({ name, value, secret }) =>
      secret ? { name, secret } : { name, secret, value },
    );
    return { status: 200, body: { variables } };
  }

  private envDeployReply(name: string, url: URL, sent?: { rebuild?: boolean }): Reply {
    if (this.me?.status !== 'approved' && !this.me?.admin) return error(403, 'approval_required');
    const found = this.apps.find((each) => each.name === name);
    if (!found || String(found.id) !== url.searchParams.get('id'))
      return error(404, 'app_not_found');
    if (found.state === 'taking_down' || found.state === 'down')
      return error(409, 'app_taken_down');
    if (found.state === 'deleting') return error(409, 'app_deleting');
    if (this.rollingBack.has(found.id)) return error(409, 'rollback_unfinished');
    const last = found.last_deployment;
    if (last?.status === 'queued') return { status: 202, body: { deployment_id: last.id } };
    const builds = sent?.rebuild ?? this.needsBuild(found.id);
    if (builds && this.usage.used_minutes >= this.usage.limit_minutes) return this.exhausted();
    if (last) this.record(found, last);
    found.last_deployment = deployment({
      trigger: 'env_change',
      status: 'queued',
      commit_sha: found.serving_version?.commit_sha ?? '',
      started_at: null,
      finished_at: null,
      redeployable: false,
    });
    return { status: 202, body: { deployment_id: found.last_deployment.id } };
  }

  private reply(key: string, url: URL, sent: unknown): Reply {
    if (!this.me) return error(401, 'not_logged_in');
    if (key === 'GET /api/me') return { status: 200, body: this.me };
    if (key === 'POST /api/auth/logout') {
      this.me = null;
      return { status: 204 };
    }
    if (key.startsWith('GET /api/github/'))
      return this.github(url.pathname, Number(url.searchParams.get('page')));
    if (key === 'GET /api/deployments') return this.historyReply(url);
    const [, logged] = key.match(/^GET \/api\/deployments\/(\d+)\/logs$/) ?? [];
    if (logged) return this.logReply(Number(logged), url);
    if (key.startsWith('GET /api/deployments/')) {
      return this.deploymentReply(Number(url.pathname.split('/').pop()));
    }
    const [, envMethod, envApp, envRest] =
      key.match(/^(GET|PATCH|POST) \/api\/apps\/([^/]+)\/env(\/deployments)?$/) ?? [];
    if (envMethod === 'POST' && envRest) {
      return this.envDeployReply(
        decodeURIComponent(envApp ?? ''),
        url,
        sent as { rebuild?: boolean } | undefined,
      );
    }
    if (envMethod && envMethod !== 'POST' && !envRest) {
      return this.envReply(envMethod, decodeURIComponent(envApp ?? ''), url, sent as EnvChange);
    }
    if (key.startsWith('GET /api/apps/')) return this.appReply(url.pathname.split('/').pop() ?? '');
    const [, deployed, source] =
      key.match(/^POST \/api\/apps\/([^/]+)\/deployments(?:\/(\d+)\/redeploy)?$/) ?? [];
    if (deployed) return this.deployReply(decodeURIComponent(deployed), source, url);
    if (key.startsWith('DELETE /api/apps/')) {
      return this.deleteReply(decodeURIComponent(url.pathname.split('/').pop() ?? ''), url);
    }
    if (key.endsWith(' /api/apps')) return this.appsReply(sent as NewApp | undefined);
    if (!this.me.admin) return error(403, 'admin_required');
    if (key === 'GET /api/admin/apps') return this.adminAppsReply(url);
    const [, appId, change] =
      key.match(/^POST \/api\/admin\/apps\/(\d+)\/(takedown|restore)$/) ?? [];
    if (appId) return this.changeReply(Number(appId), change === 'takedown', sent);
    if (key === 'GET /api/admin/users') {
      const page = Number(url.searchParams.get('page') ?? 1);
      const limit = Number(url.searchParams.get('limit') ?? 10);
      const users = this.users
        .filter((u) => u.status === url.searchParams.get('status'))
        .sort((a, b) => b.id - a.id);
      const start = (page - 1) * limit;
      return {
        status: 200,
        body: { users: users.slice(start, start + limit), total: users.length },
      };
    }
    const [, id, action] = key.match(/^POST \/api\/admin\/users\/(\d+)\/(approve|revoke)$/) ?? [];
    const user = this.users.find((u) => u.id === Number(id));
    if (!user) return error(404, 'user_not_found');
    if (action === 'revoke' && user.admin) return error(409, 'user_is_admin');
    if (action === 'revoke' && user.status === 'pending') return error(409, 'user_not_approved');
    user.status = action === 'approve' ? 'approved' : 'revoked';
    return { status: 200, body: user };
  }

  /** 승인이 취소된 사용자도 자기 앱을 보고 삭제할 수 있다. */
  private isOwner() {
    return this.me?.status === 'approved' || this.me?.status === 'revoked';
  }

  /** 사용자의 배포 요청. 접수하면 대기 기록이 마지막 배포가 된다. */
  private deployReply(name: string, source: string | undefined, url: URL): Reply {
    if (this.me?.status !== 'approved' && !this.me?.admin) return error(403, 'approval_required');
    const found = this.apps.find((each) => each.name === name);
    if (!found || String(found.id) !== url.searchParams.get('id'))
      return error(404, 'app_not_found');
    if (!source && !this.deployLatestEnabled) return error(503, 'deploy_latest_disabled');
    if (found.state === 'taking_down' || found.state === 'down')
      return error(409, 'app_taken_down');
    if (found.state === 'deleting') return error(409, 'app_deleting');
    if (this.usage.used_minutes >= this.usage.limit_minutes) return this.exhausted();
    const last = found.last_deployment;
    if (source && !(last && String(last.id) === source && last.redeployable))
      return error(409, 'not_redeployable');
    if (last) this.record(found, last);
    found.last_deployment = deployment({
      trigger: source ? 'redeploy' : 'deploy_latest',
      status: 'queued',
      commit_sha: source ? (last?.commit_sha ?? '') : '',
      started_at: null,
      finished_at: null,
      redeployable: false,
    });
    return { status: 202, body: { deployment_id: found.last_deployment.id } };
  }

  private exhausted(): Reply {
    const seconds = Math.ceil((Date.parse(this.usage.reset_at) - Date.now()) / 1000);
    return {
      ...error(429, 'build_minutes_exhausted'),
      headers: { 'Retry-After': String(Math.max(1, seconds)) },
    };
  }

  /** 목록과 상세 응답에 앱과 함께 담는 값. */
  context() {
    return { deploy_latest_enabled: this.deployLatestEnabled, usage: this.usage };
  }

  private deleteReply(name: string, url: URL): Reply {
    if (!this.isOwner()) return error(403, 'approval_required');
    const found = this.apps.find((each) => each.name === name);
    if (!found || String(found.id) !== url.searchParams.get('id'))
      return error(404, 'app_not_found');
    if (found.state === 'taking_down' || found.state === 'down')
      return error(409, 'app_taken_down');
    found.state = 'deleting';
    return { status: 202, body: found };
  }

  private adminAppsReply(url: URL): Reply {
    const page = Number(url.searchParams.get('page') ?? 1);
    const limit = Number(url.searchParams.get('limit') ?? 10);
    const apps = this.adminApps.filter(
      (each) =>
        url.searchParams.get('filter') !== 'taken_down' ||
        each.state === 'taking_down' ||
        each.state === 'down',
    );
    const start = (page - 1) * limit;
    return { status: 200, body: { apps: apps.slice(start, start + limit), total: apps.length } };
  }

  private changeReply(id: number, takeDown: boolean, sent: unknown): Reply {
    const found = this.adminApps.find((each) => each.id === id);
    if (!found) return error(404, 'app_not_found');
    const { reason, version } = sent as { reason?: string; version: number };
    if (found.state === 'deleting') return error(409, 'app_deleting');
    if (found.version !== version) return error(409, 'app_changed');
    if (takeDown) {
      if (!reason?.trim()) return error(400, 'invalid_reason');
      // 접수만 한다. 처리가 끝난 `down`은 시험이 바꿔 보인다.
      found.state = 'taking_down';
      found.serving = false;
      found.takedown = { reason: reason.trim(), at: NOW, by_login: this.me?.login ?? '' };
    } else {
      // 다시 띄울 버전이 있으면 끝날 때까지 `restoring`이고, 없으면 서비스 없이 바로 재개된다.
      found.state = found.last_deployment ? 'restoring' : 'active';
      found.serving = false;
      found.takedown = null;
    }
    found.version += 1;
    return { status: 200, body: found };
  }

  private appReply(name: string): Reply {
    if (!this.isOwner()) return error(403, 'approval_required');
    const found = this.apps.find((each) => each.name === name);
    return found
      ? { status: 200, body: { ...found, ...this.envState(found), ...this.context() } }
      : error(404, 'app_not_found');
  }

  private appsReply(sent: NewApp | undefined): Reply {
    const { apps, appLimit: limit } = this;
    const owned = apps.map((each) => ({ ...each, ...this.envState(each) }));
    const list = { apps: owned, limit, count: apps.length, ...this.context() };
    if (!sent && this.isOwner()) return { status: 200, body: list };
    if (this.me?.status !== 'approved') return error(403, 'approval_required');
    if (!sent) return { status: 200, body: list };
    if (!/^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/.test(sent.name)) return error(400, 'invalid_name');
    if (apps.some(({ name }) => name === sent.name)) return error(409, 'name_taken');
    if (apps.length >= limit) return error(409, 'app_limit_reached');
    if (this.usage.used_minutes >= this.usage.limit_minutes) return this.exhausted();
    const created = app(sent.name, `${sent.owner}/${sent.repo}`, sent.branch, {
      serving: false,
      serving_version: null,
      service_state: 'none',
      last_deployment: deployment({
        trigger: 'app_create',
        status: 'queued',
        commit_sha: 'f00dbabe12',
        started_at: null,
        finished_at: null,
        redeployable: false,
      }),
    });
    const refused = sent.env && this.changeEnv(created.id, { set: sent.env });
    if (refused) return refused;
    apps.push(created);
    return { status: 201, body: created };
  }

  /** GitHub 목록 API의 답. */
  github(path: string, page: number): Reply {
    if (this.me?.status !== 'approved') return error(403, 'approval_required');
    if (path === '/api/github/installations') {
      const { items, last_page } = gitHubPage(this.installations, page);
      return { status: 200, body: { installations: items, install_url: INSTALL_URL, last_page } };
    }
    const [, id] = path.match(/^\/api\/github\/installations\/(\d+)\/repositories$/) ?? [];
    if (id) {
      const all = this.repositories[Number(id)]?.repositories;
      if (!all) return error(404, 'installation_not_found');
      const { items, last_page } = gitHubPage(all, page);
      return { status: 200, body: { repositories: items, total_count: all.length, last_page } };
    }
    const [, name] = path.match(/^\/api\/github\/repositories\/([^/]+\/[^/]+)\/branches$/) ?? [];
    const all = this.branches[decodeURIComponent(name ?? '')]?.branches;
    if (!all) return error(404, 'repository_not_found');
    const { items, last_page } = gitHubPage(all, page);
    return { status: 200, body: { branches: items, last_page } };
  }
}

/** GitHub 목록의 한 쪽. */
function gitHubPage<T>(all: T[], page: number) {
  const last_page = Math.max(page, Math.ceil(all.length / 100));
  return { items: all.slice((page - 1) * 100, page * 100), last_page };
}

/** 배포 기록만으로 정한 단계. 시험이 보려는 단계는 `stages`에 직접 둔다. */
function stagesOf({ status, reason, started_at, finished_at }: Deployment): DeploymentStage[] {
  const code = reason?.code ?? '';
  const at = [
    'build_failed',
    'build_timeout',
    'dockerfile_missing',
    'build_method_missing',
    'start_command_missing',
  ].includes(code)
    ? 1
    : ['start_failed', 'health_failed'].includes(code)
      ? 2
      : null;
  return (['source', 'build', 'deploy'] as const).map((name, index) => {
    const state =
      status === 'succeeded'
        ? 'succeeded'
        : status === 'queued'
          ? 'waiting'
          : status === 'running'
            ? (['succeeded', 'running', 'waiting'] as const)[index]
            : status === 'failed' && at !== null
              ? index < at
                ? 'succeeded'
                : index === at
                  ? 'failed'
                  : 'skipped'
              : 'skipped';
    const ran = state === 'succeeded' || state === 'failed';
    return {
      name,
      status: state ?? 'skipped',
      started_at: ran || state === 'running' ? (started_at ?? null) : null,
      finished_at: ran ? (finished_at ?? null) : null,
    };
  });
}

export function me(status: Status, admin = false): Me {
  return { login: 'haneul-dev', avatar_url: 'https://avatars.example/1', status, admin };
}

export function user(id: number, login: string, status: Status, admin = false): User {
  return { ...me(status, admin), id, login, created_at: '2026-12-01T03:00:00Z' };
}

export function installation(id: number, login: string): Installation {
  return {
    id,
    account: { login, avatar_url: 'https://avatars.example/2' },
  };
}

export function repository(id: number, fullName: string, isPrivate = false): Repository {
  const name = fullName.slice(fullName.indexOf('/') + 1);
  return {
    id,
    name,
    full_name: fullName,
    private: isPrivate,
    default_branch: 'main',
    pushed_at: NOW,
  };
}

const NOW = '2026-12-18T06:21:00Z';
// 2027년 1월 1일 0시(한국 시간).
export const RESET_AT = '2026-12-31T15:00:00Z';

let nextAppId = 1;
let nextDeploymentId = 1;
let nextVersion = 1;

/** 끝난 배포 기록. 시험이 보려는 값만 바꾼다. */
export function deployment(more: Partial<Deployment> = {}): Deployment {
  return {
    id: nextDeploymentId++,
    trigger: 'push',
    status: 'succeeded',
    commit_sha: '3f9c1ab2d4e',
    commit_message: '첫 화면 문구 수정',
    created_at: NOW,
    started_at: NOW,
    finished_at: NOW,
    reason: null,
    redeployable: true,
    ...more,
  };
}

export function app(name: string, fullName: string, branch = 'main', more: Partial<App> = {}): App {
  return {
    id: nextAppId++,
    state: 'active',
    takedown: null,
    name,
    url: `https://${name}.apps.example`,
    repository: { full_name: fullName, html_url: `https://github.com/${fullName}` },
    branch,
    port: 8080,
    health_path: '/',
    serving: true,
    serving_version: {
      commit_sha: '3f9c1ab2d4e',
      commit_message: '첫 화면 문구 수정',
      started_at: NOW,
    },
    service_state: 'serving',
    last_deployment: deployment(),
    access: { lost: false },
    ...more,
  };
}

/** 관리 화면의 앱. 주인은 `owner`다. */
export function adminApp(name: string, owner: string, more: Partial<AdminApp> = {}): AdminApp {
  return {
    ...app(name, `${owner}/${name}`),
    owner: { id: 100 + nextAppId, login: owner },
    version: 1,
    takedown: null,
    ...more,
  };
}
