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
/** 사용자 목록 한 페이지의 인원. */
export const PAGE_SIZE = 10;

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
  /** 같은 상태의 전체 인원. */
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
