import { vi } from 'vitest';
import type { Me, Status, User } from '../api';

type Reply = { status: number; body?: unknown };

const error = (status: number, code: string): Reply => ({
  status,
  body: { error: { code, message: code } },
});

type Handler = (url: URL) => Reply | Promise<Reply>;

/** API 계약대로 답하는 가짜 서버. `override`에 넣은 요청은 그 답을 먼저 쓴다. */
export class FakeServer {
  me: Me | null = null;
  users: User[] = [];
  requests: string[] = [];
  override = new Map<string, Handler>();

  constructor() {
    vi.stubGlobal('fetch', async (path: string, init?: RequestInit) => {
      const url = new URL(path, 'http://localhost');
      const key = `${init?.method ?? 'GET'} ${url.pathname}`;
      this.requests.push(`${init?.method ?? 'GET'} ${path}`);
      const { status, body } = await (this.override.get(key)?.(url) ?? this.reply(key, url));
      return new Response(body === undefined ? null : JSON.stringify(body), { status });
    });
  }

  fail(key: string, status: number) {
    this.override.set(key, () => error(status, 'test'));
  }

  private reply(key: string, url: URL): Reply {
    if (!this.me) return error(401, 'not_logged_in');
    if (key === 'GET /api/me') return { status: 200, body: this.me };
    if (key === 'POST /api/auth/logout') {
      this.me = null;
      return { status: 204 };
    }
    if (!this.me.admin) return error(403, 'admin_required');
    if (key === 'GET /api/admin/users') {
      const page = Number(url.searchParams.get('page') ?? 1);
      const limit = Number(url.searchParams.get('limit') ?? 20);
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
}

export function me(status: Status, admin = false): Me {
  return { login: 'haneul-dev', avatar_url: 'https://avatars.example/1', status, admin };
}

export function user(id: number, login: string, status: Status, admin = false): User {
  return { ...me(status, admin), id, login, created_at: '2026-12-01T03:00:00Z' };
}
