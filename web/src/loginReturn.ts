// 로그인 화면으로 보낼 때와 로그인한 뒤에 쓰는, 보던 화면의 주소.

interface Address {
  pathname: string;
  search: string;
}

/** 보던 주소를 `to`에 적은 로그인 화면의 주소. 로그인이 실패해 돌아온 이유는 `login_error`로 넘긴다. */
export function loginPath({ pathname, search }: Address): string {
  const params = new URLSearchParams(search);
  const error = params.get('login_error');
  params.delete('login_error');
  const login = new URLSearchParams({ to: params.size ? `${pathname}?${params}` : pathname });
  if (error !== null) login.set('login_error', error);
  return `/login?${login}`;
}

/** 로그인한 뒤 갈 화면의 주소. 다른 사이트나 API의 주소, 틀린 주소면 `/`다. 서버도 같은 것을 확인한다. */
export function returnPath(to: string | null): string {
  // 이전 버전의 화면이 쓰던 값이다.
  if (to === 'new-app') return '/apps/new';
  const { origin } = window.location;
  if (!to?.startsWith('/') || !URL.canParse(to, origin)) return '/';
  const url = new URL(to, origin);
  const isElsewhere = url.origin !== origin || url.pathname.startsWith('//');
  if (isElsewhere || /^\/api(\/|$)/.test(url.pathname)) return '/';
  return url.pathname + url.search;
}
