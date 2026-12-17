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
export const PAGE_SIZE = 50;

const TIMEOUT_MS = 15_000;

export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  const timeout = AbortSignal.timeout(TIMEOUT_MS);
  const res = await fetch(path, {
    ...init,
    headers: { Accept: 'application/json' },
    signal: init.signal ? AbortSignal.any([init.signal, timeout]) : timeout,
  });
  if (!res.ok) {
    throw new ApiError(res.status, `${init.method ?? 'GET'} ${path}: ${res.status}`);
  }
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
  /** 다음 쪽을 읽을 기준 ID. 더 없으면 null이다. */
  next: number | null;
}

export async function listUsers(
  status: Status,
  before: number | null,
  signal?: AbortSignal,
): Promise<UserPage> {
  const query = new URLSearchParams({ status, limit: String(PAGE_SIZE) });
  if (before !== null) query.set('before', String(before));
  const res = await request(`/api/admin/users?${query}`, { signal });
  const { users } = (await res.json()) as { users: User[] };
  const last = users.at(-1);
  return { users, next: last && users.length === PAGE_SIZE ? last.id : null };
}

export type StatusAction = 'approve' | 'revoke';

export async function changeStatus(id: number, action: StatusAction): Promise<User> {
  return (await request(`/api/admin/users/${id}/${action}`, { method: 'POST' })).json();
}
