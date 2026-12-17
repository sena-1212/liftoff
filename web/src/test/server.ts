import { vi } from 'vitest';
import type { Branches, Installation, Me, Repositories, Repository, Status, User } from '../api';

type Reply = { status: number; body?: unknown; headers?: Record<string, string> };

const error = (status: number, code: string): Reply => ({
  status,
  body: { error: { code, message: code } },
});

export const INSTALL_URL = 'https://github.com/apps/liftoff-test/installations/new';

type Handler = (url: URL) => Reply | Promise<Reply>;

/** API 계약대로 답하는 가짜 서버. `override`에 넣은 요청은 그 답을 먼저 쓴다. */
export class FakeServer {
  me: Me | null = null;
  users: User[] = [];
  installations: Installation[] = [];
  /** 설치 ID별 저장소. */
  repositories: Record<number, Repositories> = {};
  /** `소유자/저장소`별 브랜치. */
  branches: Record<string, Branches> = {};
  requests: string[] = [];
  override = new Map<string, Handler>();

  constructor() {
    vi.stubGlobal('fetch', async (path: string, init?: RequestInit) => {
      const url = new URL(path, 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      this.requests.push(`${init?.method ?? 'GET'} ${path}`);
      const { status, body, headers } = await (this.override.get(key)?.(url) ??
        this.reply(key, url));
      return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
    });
  }

  fail(key: string, status: number, code = 'test', headers?: Record<string, string>) {
    this.override.set(key, () => ({ ...error(status, code), headers }));
  }

  private reply(key: string, url: URL): Reply {
    if (!this.me) return error(401, 'not_logged_in');
    if (key === 'GET /api/me') return { status: 200, body: this.me };
    if (key === 'POST /api/auth/logout') {
      this.me = null;
      return { status: 204 };
    }
    if (key.startsWith('GET /api/github/')) return this.github(url.pathname);
    if (!this.me.admin) return error(403, 'admin_required');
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
    const body = this.branches[name ?? ''];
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
    manage_url: `https://github.com/settings/installations/${id}`,
  };
}

export function repository(id: number, fullName: string, isPrivate = false): Repository {
  const name = fullName.slice(fullName.indexOf('/') + 1);
  return { id, name, full_name: fullName, private: isPrivate, default_branch: 'main' };
}
