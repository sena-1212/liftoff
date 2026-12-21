import { vi } from 'vitest';
import type {
  AdminApp,
  App,
  Branches,
  Installation,
  Me,
  NewApp,
  Repositories,
  Repository,
  Status,
  User,
} from '../api';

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

/** API 계약대로 답하는 가짜 서버. `override`에 넣은 요청은 그 답을 먼저 쓴다. */
export class FakeServer {
  me: Me | null = null;
  users: User[] = [];
  installations: Installation[] = [];
  /** 설치 ID별 저장소. */
  repositories: Record<number, Repositories> = {};
  /** `소유자/저장소`별 브랜치. */
  branches: Record<string, Branches> = {};
  apps: App[] = [];
  /** 관리 화면의 모든 사용자 앱. */
  adminApps: AdminApp[] = [];
  appLimit = 3;
  /** 보낸 앱 만들기 요청의 본문. */
  posted: NewApp[] = [];
  requests: string[] = [];
  /** 요청별로 보낸 본문. 같은 요청을 여러 번 보냈으면 마지막 것이다. */
  bodies = new Map<string, unknown>();
  override = new Map<string, Handler>();

  constructor() {
    vi.stubGlobal('fetch', async (path: string, init?: RequestInit) => {
      const url = new URL(path, 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      this.requests.push(`${init?.method ?? 'GET'} ${path}`);
      const sent = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      if (key === 'POST /api/apps') this.posted.push(sent);
      if (sent !== undefined) this.bodies.set(`${init?.method ?? 'GET'} ${url.pathname}`, sent);
      const { status, body, headers } = await abortable(
        init?.signal,
        Promise.resolve(this.override.get(key)?.(url, init) ?? this.reply(key, url, sent)),
      );
      return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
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

  private reply(key: string, url: URL, sent: unknown): Reply {
    if (!this.me) return error(401, 'not_logged_in');
    if (key === 'GET /api/me') return { status: 200, body: this.me };
    if (key === 'POST /api/auth/logout') {
      this.me = null;
      return { status: 204 };
    }
    if (key.startsWith('GET /api/github/')) return this.github(url.pathname);
    if (key.startsWith('GET /api/apps/')) return this.appReply(url.pathname.split('/').pop() ?? '');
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
    return found ? { status: 200, body: found } : error(404, 'app_not_found');
  }

  private appsReply(sent: NewApp | undefined): Reply {
    const { apps, appLimit: limit } = this;
    if (!sent && this.isOwner()) return { status: 200, body: { apps, limit, count: apps.length } };
    if (this.me?.status !== 'approved') return error(403, 'approval_required');
    if (!sent) return { status: 200, body: { apps, limit, count: apps.length } };
    if (!/^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/.test(sent.name)) return error(400, 'invalid_name');
    if (apps.some(({ name }) => name === sent.name)) return error(409, 'name_taken');
    if (apps.length >= limit) return error(409, 'app_limit_reached');
    const created = app(sent.name, `${sent.owner}/${sent.repo}`, sent.branch, {
      serving: false,
      last_deployment: { status: 'queued', commit_sha: 'f00dbabe12', created_at: NOW },
    });
    apps.push(created);
    return { status: 201, body: created };
  }

  private github(path: string): Reply {
    if (this.me?.status !== 'approved') return error(403, 'approval_required');
    if (path === '/api/github/installations') {
      return { status: 200, body: { installations: this.installations, install_url: INSTALL_URL } };
    }
    const [, id] = path.match(/^\/api\/github\/installations\/(\d+)\/repositories$/) ?? [];
    if (id) {
      const body = this.repositories[Number(id)];
      return body ? { status: 200, body } : error(404, 'installation_not_found');
    }
    const [, name] = path.match(/^\/api\/github\/repositories\/([^/]+\/[^/]+)\/branches$/) ?? [];
    const body = this.branches[decodeURIComponent(name ?? '')];
    return body ? { status: 200, body } : error(404, 'repository_not_found');
  }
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
  return { id, name, full_name: fullName, private: isPrivate, default_branch: 'main' };
}

const NOW = '2026-12-18T06:21:00Z';

let nextAppId = 1;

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
    last_deployment: { status: 'succeeded', commit_sha: '3f9c1ab2d4e', created_at: NOW },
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
