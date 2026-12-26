import { onlineManager, useQuery } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { type ComponentType, useEffect, useState } from 'react';
import { createMemoryRouter, Outlet, type RouteObject } from 'react-router';
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from 'vitest';
import html from '../index.html?raw';
import themeScript from '../public/theme.js?raw';
import { App, routes } from './App';
import type { AppState, DeploymentStage, DeploymentStatus, Repository, StageStatus } from './api';
import { createQueryClient, meQuery, refetchOnWindowReturn } from './queries';
import {
  adminApp,
  app,
  deployment,
  FakeServer,
  INSTALL_URL,
  installation,
  me,
  RESET_AT,
  repository,
  user,
} from './test/server';

// 화면 파일을 처음 읽는 시간이 시험의 기다림이나 가짜 시계에 섞이지 않게 미리 읽는다.
beforeAll(async () => {
  await Promise.all(Object.values(import.meta.glob('./screens/*.tsx')).map((load) => load()));
});

let server: FakeServer;
beforeEach(() => {
  server = new FakeServer();
});

function open(path = '/', from = routes) {
  const router = createMemoryRouter(from, { initialEntries: [path] });
  const queryClient = createQueryClient();
  // 다시 시도하기 전의 기다림만 없앤다. 다시 시도하는 조건은 실제와 같다.
  const defaults = queryClient.getDefaultOptions();
  queryClient.setDefaultOptions({ ...defaults, queries: { ...defaults.queries, retryDelay: 0 } });
  render(<App router={router} queryClient={queryClient} />);
  return router;
}

/** 화면이 바뀌지 않을 때도 내 정보의 응답이 화면에 반영된 것을 알린다. */
function WithAnswer() {
  const { isSuccess } = useQuery(meQuery);
  return (
    <>
      {isSuccess && <output>응답을 읽음</output>}
      <Outlet />
    </>
  );
}

const heading = (name: string | RegExp) => screen.findByRole('heading', { level: 1, name });
const button = (name: string | RegExp) => screen.findByRole('button', { name });
const click = async (name: string | RegExp) => fireEvent.click(await button(name));
const currentStep = () => document.querySelector('[aria-current="step"]')?.textContent;
const tabs = () =>
  within(screen.getByRole('navigation'))
    .getAllByRole('link')
    .map((link) => [link.textContent, link.getAttribute('href')]);
const status = (name: string) =>
  waitFor(() =>
    expect(
      screen.getByRole('heading', { level: 1, name: '가입 상태', description: name }),
    ).toBeTruthy(),
  );
const landing = () => heading('GitHub에 푸시하면 배포까지 끝나요');
const loginLink = () => screen.findByRole('link', { name: 'GitHub로 로그인' });
const comeBack = () =>
  act(() => {
    window.dispatchEvent(new Event('focus'));
  });
const clickLogout = async () => {
  await click('계정 메뉴');
  fireEvent.click(await screen.findByRole('menuitem', { name: '로그아웃' }));
};

describe('상태별 화면', () => {
  test.each(['/', '/login'])(
    '%s: 내 정보를 확인하는 동안 불러오는 중이라고 알린다',
    async (path) => {
      server.override.set('GET /api/me', () => new Promise(() => undefined));
      open(path);
      await screen.findByText('불러오는 중');
      expect(screen.queryByRole('heading')).toBeNull();
    },
  );

  test('로그인 전에는 소개 화면이 보이고, Sign in을 누르면 로그인 화면으로 간다', async () => {
    const router = open();
    await landing();
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: 'Sign in' }));
    await heading('Liftoff에 로그인');
    expect(router.state.location.pathname).toBe('/login');
  });

  test('소개 화면의 버튼은 모두 로그인 화면으로 간다', async () => {
    open();
    await landing();
    expect(screen.queryByRole('button')).toBeNull();
    expect(
      screen.getAllByRole('link').map((link) => [link.textContent, link.getAttribute('href')]),
    ).toEqual([
      ['Liftoff', '/'],
      ['Sign in', '/login'],
      ['시작하기', '/login'],
      ['시작하기', '/login'],
    ]);
  });

  test('소개 화면의 그림은 모두 예시라고 스크린 리더에 알린다', async () => {
    open();
    await landing();
    const figures = screen.getAllByRole('figure');
    expect(figures).toHaveLength(6);
    expect(screen.getAllByRole('figure', { name: /^예시: / })).toEqual(figures);
    // 예시 값은 그림 밖에 나오지 않는다.
    for (const value of screen.getAllByText(/my-app|[0-9a-f]{7}$/)) {
      expect(value.closest('figure')).not.toBeNull();
    }
  });

  test('로그인 화면에는 GitHub로 로그인만 있고, 로고를 누르면 소개 화면으로 간다', async () => {
    open('/login');
    expect((await loginLink()).getAttribute('href')).toBe('/api/auth/github/login');
    expect(screen.queryByRole('navigation')).toBeNull();
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: 'Liftoff' }));
    await landing();
  });

  test.each([
    ['approved', '앱'],
    ['pending', '가입 상태'],
    ['revoked', '앱'],
  ] as const)('로그인한 사용자(%s)가 /login을 열면 /로 보낸다', async (state, title) => {
    server.me = me(state);
    const router = open('/login');
    await heading(title);
    expect(router.state.location.pathname).toBe('/');
  });

  test('대기 중이면 로그인한 계정과 승인을 기다린다는 안내가 보인다', async () => {
    server.me = me('pending');
    open();
    await status('승인 대기 관리자 승인 후 이용할 수 있습니다.');
    const main = within(screen.getByRole('main'));
    expect(main.getByText('haneul-dev')).toBeTruthy();
    expect(main.getByText('마지막 확인').nextSibling?.firstChild?.textContent).toMatch(
      /^\d{1,2}월 \d{1,2}일 (오전|오후) \d{1,2}:\d\d$/,
    );
    expect(currentStep()).toBe('승인');
    expect(screen.queryByRole('navigation')).toBeNull();
    await button('새로고침');
    await click('계정 메뉴');
    await screen.findByRole('menuitem', { name: '로그아웃' });
  });

  test('승인이 취소됐으면 앱 화면에서 취소됐다고 알리고, 앱을 만들 수는 없다', async () => {
    server.me = me('revoked');
    open();
    await heading('앱');
    await screen.findByText('승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다');
    expect(screen.getByText('서비스 중인 앱에는 계속 접속할 수 있습니다.')).toBeTruthy();
    expect(screen.queryByRole('heading', { name: '가입 상태' })).toBeNull();
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
    expect(tabs()).toEqual([
      ['Apps', '/'],
      ['Deployments', '/deployments'],
    ]);
    await click('계정 메뉴');
    await screen.findByRole('menuitem', { name: '로그아웃' });
  });

  test('승인됐으면 앱이 없다고 알리고, 저장소를 고르러 갈 수 있다', async () => {
    server.me = me('approved');
    const router = open();
    await heading('앱');
    await screen.findByText('아직 앱이 없습니다.');
    expect(tabs()).toEqual([
      ['Apps', '/'],
      ['Deployments', '/deployments'],
    ]);
    fireEvent.click(screen.getByRole('link', { name: '저장소 가져오기' }));
    await heading('저장소 가져오기');
    expect(router.state.location.pathname).toBe('/apps/new');
    expect(screen.getByRole('link', { name: 'Apps' }).ariaCurrent).toBe('true');
  });

  test('앱 그림은 예시라고 알리고, 로그인한 이름의 저장소를 보인다', async () => {
    server.me = me('approved');
    open();
    const example = within(await screen.findByRole('figure', { name: '예시' }));
    expect(example.getByText('haneul-dev/my-app')).toBeTruthy();
    expect(example.getByText('my-app.example.com')).toBeTruthy();
    expect(example.queryByRole('link')).toBeNull();
    expect(example.queryByRole('button')).toBeNull();
    // 예시 값은 그림 밖에 나오지 않는다.
    expect(screen.getAllByText(/my-app/)).toEqual(example.getAllByText(/my-app/));
  });

  test('관리자에게는 Users 탭이 보인다', async () => {
    server.me = me('approved', true);
    open();
    await heading('앱');
    expect(tabs()).toEqual([
      ['Apps', '/'],
      ['Deployments', '/deployments'],
      ['Users', '/admin/users'],
      ['User Apps', '/admin/apps'],
    ]);
  });

  describe.each([
    ['/', landing, false],
    ['/login', () => heading('서버에 연결할 수 없습니다'), true],
  ])('%s에서 서버에 연결하지 못하면', (path, shown, isTold) => {
    beforeEach(() => {
      server.me = me('approved');
      server.fail('GET /api/me', 500);
      refetchOnWindowReturn();
    });

    test('로그인 화면에서만 알리고, 창으로 돌아왔을 때 연결되면 맞는 화면으로 간다', async () => {
      open(path);
      await shown();
      const alerts = screen.queryAllByRole('alert').map(({ textContent }) => textContent);
      expect(alerts).toEqual(isTold ? [expect.stringContaining('서버에 연결할 수 없')] : []);
      expect(screen.queryAllByText(/연결할 수 없/).length > 0).toBe(isTold);
      server.override.clear();
      comeBack();
      await heading('앱');
    });

    test('다시 확인하는 동안 보던 화면을 그대로 둔다', async () => {
      open(path);
      await shown();
      const recheck = vi.fn(() => new Promise<never>(() => undefined));
      server.override.set('GET /api/me', recheck);
      comeBack();
      await waitFor(() => expect(recheck).toHaveBeenCalled());
      await shown();
      expect(screen.queryByText('불러오는 중')).toBeNull();
    });
  });

  test('로그인 화면에서 서버에 연결하지 못하면 다시 시도할 수 있다', async () => {
    server.me = me('approved');
    server.fail('GET /api/me', 500);
    open('/login');
    await button('다시 시도');
    server.override.clear();
    await click('다시 시도');
    await heading('앱');
  });

  test.each(['시작하기', 'Sign in'])(
    '연결하지 못한 소개 화면에서 %s 링크를 누르면 알리고 다시 시도할 수 있다',
    async (name) => {
      server.me = me('approved');
      server.fail('GET /api/me', 500);
      open();
      await landing();
      const [link] = screen.getAllByRole('link', { name });
      if (!link) throw new Error('no link');
      fireEvent.click(link);
      await heading('서버에 연결할 수 없습니다');
      expect(screen.getByRole('alert').textContent).toContain('서버에 연결할 수 없');
      await button('다시 시도');
      server.override.clear();
      await click('다시 시도');
      await heading('앱');
    },
  );

  test('소개 화면에서 로그인 전으로 다시 연결되어도 화면과 초점은 그대로다', async () => {
    server.fail('GET /api/me', 500);
    refetchOnWindowReturn();
    open('/', [{ element: <WithAnswer />, children: routes }]);
    await landing();
    expect(screen.queryByText('응답을 읽음')).toBeNull();
    const signIn = screen.getByRole('link', { name: 'Sign in' });
    signIn.focus();
    server.override.clear();
    comeBack();
    await screen.findByText('응답을 읽음');
    await landing();
    expect(document.activeElement).toBe(signIn);
  });
});

describe('테마', () => {
  const MODES = ['라이트', '다크', '시스템 설정'];
  const applied = () => [
    document.documentElement.dataset.theme,
    document.querySelector('meta[name="color-scheme"]')?.getAttribute('content'),
    ...[...document.querySelectorAll('meta[name="theme-color"]')].map((meta) =>
      meta.getAttribute('media'),
    ),
  ];
  const LIGHT = ['light', 'light', 'all', 'not all'];
  const DARK = ['dark', 'dark', 'not all', 'all'];
  const SYSTEM = [
    undefined,
    'light dark',
    '(prefers-color-scheme: light)',
    '(prefers-color-scheme: dark)',
  ];
  /** 메뉴를 열어 고른 항목을 읽는다. */
  const chosen = async () => {
    await click('테마');
    const items = await screen.findAllByRole('menuitemradio');
    expect(items.map((item) => item.textContent)).toEqual(MODES);
    return items.filter((item) => item.ariaChecked === 'true').map((item) => item.textContent);
  };
  const choose = async (name: string) => {
    await chosen();
    fireEvent.click(screen.getByRole('menuitemradio', { name }));
  };
  /** 브라우저처럼 HTML을 읽고 화면보다 먼저 theme.js를 실행한다. */
  const load = () => {
    cleanup();
    document.head.innerHTML = html.slice(html.indexOf('<head>') + 6, html.indexOf('</head>'));
    document.documentElement.removeAttribute('data-theme');
    // 나중에 실행되는 방식으로 바뀌면 다른 색이 먼저 보인다.
    const script = document.head.querySelector('script[src="/theme.js"]');
    expect(script?.matches(':not([type], [defer], [async])')).toBe(true);
    new Function(themeScript)();
  };

  beforeEach(() => {
    localStorage.clear();
    server.me = me('approved');
    load();
  });

  test('처음은 시스템 설정이다', async () => {
    expect(applied()).toEqual(SYSTEM);
    open();
    expect(await chosen()).toEqual(['시스템 설정']);
    expect(applied()).toEqual(SYSTEM);
  });

  test.each([
    ['라이트', LIGHT],
    ['다크', DARK],
  ])('%s를 고르면 적용되고, 다시 열면 화면을 그리기 전부터 적용된다', async (name, expected) => {
    open();
    await choose(name);
    expect(applied()).toEqual(expected);
    load();
    expect(applied()).toEqual(expected);
    open();
    expect(await chosen()).toEqual([name]);
    expect(applied()).toEqual(expected);
    fireEvent.click(screen.getByRole('menuitemradio', { name: '시스템 설정' }));
    expect(applied()).toEqual(SYSTEM);
  });

  test('로그인 화면에는 버튼이 없지만 고른 테마가 적용된다', async () => {
    localStorage.setItem('liftoff-theme', 'dark');
    server.me = null;
    open('/login');
    await loginLink();
    expect(screen.queryByRole('button', { name: '테마' })).toBeNull();
    expect(applied()).toEqual(DARK);
  });

  test('승인 대기 화면에서도 고를 수 있다', async () => {
    server.me = me('pending');
    open();
    await choose('다크');
    expect(applied()).toEqual(DARK);
  });

  test('저장된 값이 잘못됐으면 시스템 설정이다', async () => {
    localStorage.setItem('liftoff-theme', 'blue');
    load();
    open();
    expect(await chosen()).toEqual(['시스템 설정']);
    expect(applied()).toEqual(SYSTEM);
  });

  test('저장소를 쓸 수 없어도 시스템 설정으로 열리고, 고르면 이 페이지에 적용된다', async () => {
    vi.spyOn(window, 'localStorage', 'get').mockImplementation(() => {
      throw new DOMException('denied', 'SecurityError');
    });
    load();
    open();
    expect(await chosen()).toEqual(['시스템 설정']);
    fireEvent.click(screen.getByRole('menuitemradio', { name: '다크' }));
    expect(applied()).toEqual(DARK);
  });

  test('다른 탭에서 바꾸면 따라 바뀐다', async () => {
    open();
    await heading('앱');
    localStorage.setItem('liftoff-theme', 'dark');
    fireEvent(window, new StorageEvent('storage', { key: 'liftoff-theme' }));
    expect(applied()).toEqual(DARK);
    localStorage.clear();
    fireEvent(window, new StorageEvent('storage', { key: null }));
    expect(applied()).toEqual(SYSTEM);
  });
});

describe('로그인한 뒤 돌아갈 곳', () => {
  /** 로그인 버튼이 서버에 넘기는 돌아갈 주소. */
  const passed = async () => {
    const url = new URL((await loginLink()).getAttribute('href') ?? '', window.location.origin);
    expect(url.pathname).toBe('/api/auth/github/login');
    return url.searchParams.get('to');
  };

  test.each([
    '/apps/new',
    '/apps/new?setup_action=request',
    '/app/my-app',
    '/deployments',
    '/deployments?app=7&status=failed',
    '/deployments/42',
    '/admin/users?status=approved',
    '/admin/apps?filter=taken_down',
  ])('로그인하지 않고 %s를 열면 로그인 뒤 그 주소로 돌아온다', async (address) => {
    const router = open(address);
    expect(await passed()).toBe(address);
    expect(router.state.location.pathname).toBe('/login');
    expect(router.state.historyAction).toBe('REPLACE');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test.each(['/apps/new', '/app/my-app', '/deployments?app=7&status=failed'])(
    '%s로 돌아온 로그인이 실패했으면 이유를 알리고, 다시 해도 그 주소로 돌아온다',
    async (address) => {
      open(`${address}${address.includes('?') ? '&' : '?'}login_error=cancelled`);
      expect((await screen.findByRole('alert')).textContent).toContain('로그인을 취소했습니다.');
      expect(await passed()).toBe(address);
    },
  );

  test('이미 로그인했으면 보던 주소로 바로 보낸다', async () => {
    server.me = me('approved');
    const router = open(`/login?to=${encodeURIComponent('/deployments?status=failed')}`);
    await heading('배포 이력');
    expect(router.state.location).toMatchObject({
      pathname: '/deployments',
      search: '?status=failed',
    });
  });

  test('이전 화면이 쓰던 값(new-app)이면 저장소 고르기 화면으로 간다', async () => {
    open('/login?to=new-app');
    expect(await passed()).toBe('/apps/new');
    cleanup();
    server.me = me('approved');
    const router = open('/login?to=new-app');
    await heading('저장소 가져오기');
    expect(router.state.location.pathname).toBe('/apps/new');
  });

  test.each([
    'https://evil.example',
    '//evil.example',
    '///evil.example',
    '/\\evil.example',
    '\\\\evil.example',
    '/\t/evil.example',
    '/..//evil.example',
    'javascript:alert(1)',
    '/api/auth/github/login',
    '/app/../api/auth/github/login',
    'apps/new',
    '//',
    '',
  ])('다른 사이트나 API의 주소, 틀린 주소(%j)면 첫 화면으로 간다', async (address) => {
    const login = `/login?to=${encodeURIComponent(address)}`;
    open(login);
    expect(await passed()).toBeNull();
    cleanup();
    server.me = me('approved');
    const router = open(login);
    await heading('앱');
    expect(router.state.location).toMatchObject({ pathname: '/', search: '' });
  });
});

describe('로그인 오류', () => {
  test.each([
    ['cancelled', '로그인을 취소했습니다.'],
    ['expired', '로그인 요청이 만료되었습니다.'],
    ['github', 'GitHub에 연결할 수 없습니다. 잠시 후 다시 시도해 주세요.'],
    ['server', '로그인하지 못했습니다. 잠시 후 다시 시도해 주세요.'],
    ['constructor', '로그인하지 못했습니다. 잠시 후 다시 시도해 주세요.'],
  ])('%s: 이유를 알리고 다시 시도할 수 있다', async (code, text) => {
    const router = open(`/?login_error=${code}`);
    expect((await screen.findByRole('alert')).textContent).toContain(text);
    await loginLink();
    expect(router.state.location).toMatchObject({
      pathname: '/login',
      search: `?login_error=${code}`,
    });
    expect(router.state.historyAction).toBe('REPLACE');
  });

  test('누르면 이동 중이라고 알리고, 뒤로 가기로 돌아오면 다시 누를 수 있다', async () => {
    open('/login');
    const login = await loginLink();
    // jsdom은 페이지 이동을 하지 못한다.
    login.addEventListener('click', (event) => event.preventDefault());
    fireEvent.click(login);
    await screen.findByRole('link', { name: 'GitHub로 이동 중' });
    fireEvent(window, new Event('pageshow'));
    await loginLink();
  });
});

describe('새로고침', () => {
  beforeEach(() => {
    server.me = me('pending');
  });

  test('아직 승인 전이면 확인한 결과를 알린다', async () => {
    open();
    await click('새로고침');
    await screen.findByText('아직 승인되지 않았습니다.');
  });

  test('확인하는 동안 다시 눌러도 한 번만 확인하고, 초점은 버튼에 남는다', async () => {
    open();
    const refresh = await button('새로고침');
    const answers: ((reply: { status: number; body: ReturnType<typeof me> }) => void)[] = [];
    server.override.set('GET /api/me', () => new Promise((resolve) => answers.push(resolve)));
    const asked = () => server.requests.filter((request) => request === 'GET /api/me').length;
    const before = asked();
    refresh.focus();
    fireEvent.click(refresh);
    await waitFor(() => expect(refresh.ariaBusy).toBe('true'));
    fireEvent.click(refresh);
    expect(asked()).toBe(before + 1);
    answers[0]?.({ status: 200, body: me('pending') });
    await screen.findByText('아직 승인되지 않았습니다.');
    expect(document.activeElement).toBe(refresh);
  });

  test('승인됐으면 첫 화면으로 바뀌고 새 제목으로 초점이 간다', async () => {
    open();
    await button('새로고침');
    server.me = me('approved');
    await click('새로고침');
    const title = await heading('앱');
    await waitFor(() => expect(document.activeElement).toBe(title));
  });

  test('확인하지 못하면 보던 화면에서 알린다', async () => {
    open();
    await button('새로고침');
    server.fail('GET /api/me', 500);
    await click('새로고침');
    await screen.findByText(/상태를 확인하지 못했습니다/);
    await heading('가입 상태');
  });

  test('대기 중에 승인이 취소되면 앱 화면으로 바뀌고 제목으로 초점이 간다', async () => {
    server.me = me('pending');
    open();
    await button('새로고침');
    server.me = me('revoked');
    await click('새로고침');
    const title = await heading('앱');
    await waitFor(() => expect(document.activeElement).toBe(title));
    expect(screen.queryByText('아직 승인되지 않았습니다.')).toBeNull();
  });

  test('승인이 취소된 뒤 다시 대기 상태가 되면 가입 상태 화면으로 바뀐다', async () => {
    refetchOnWindowReturn();
    server.me = me('revoked');
    open();
    await heading('앱');
    server.me = me('pending');
    comeBack();
    const title = await heading('가입 상태');
    await waitFor(() => expect(document.activeElement).toBe(title));
    expect(screen.queryByText('승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다')).toBeNull();
  });

  test('창으로 돌아오면 자동으로 다시 확인한다', async () => {
    refetchOnWindowReturn();
    open();
    await button('새로고침');
    server.me = me('approved');
    act(() => {
      window.dispatchEvent(new Event('focus'));
    });
    await heading('앱');
  });
});

test('앱 화면을 보던 중에 로그인이 끝나면 소개 화면을 보인다', async () => {
  refetchOnWindowReturn();
  server.me = me('approved');
  const router = open();
  await heading('앱');
  server.me = null;
  comeBack();
  await landing();
  expect(router.state.location.pathname).toBe('/');
  expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1 }));
});

describe('로그아웃', () => {
  test.each(['/', '/admin/users'])('%s에서 로그아웃하면 소개 화면으로 간다', async (path) => {
    server.me = me('approved', true);
    const router = open(path);
    const visited: string[] = [];
    router.subscribe(({ location }) => visited.push(location.pathname));
    await clickLogout();
    await landing();
    expect(router.state.location.pathname).toBe('/');
    expect(visited).not.toContain('/login');
    expect(server.requests).toContain('POST /api/auth/logout');
  });

  test('실패하면 알리고 화면을 그대로 둔다', async () => {
    server.me = me('approved');
    server.fail('POST /api/auth/logout', 500);
    open();
    await clickLogout();
    await screen.findAllByText(/로그아웃하지 못했습니다/);
    await heading('앱');
  });
});

describe('내 정보 확인과 로그인한 사람', () => {
  const other = { ...me('approved'), login: 'moon-dev' };
  const appsReply = (...names: string[]) => ({
    status: 200,
    body: {
      apps: names.map((name) => app(name, `haneul-dev/${name}`)),
      limit: 3,
      count: 1,
      ...server.context(),
    },
  });
  const article = (name: string) => screen.findByRole('article', { name });
  /** 요청을 받은 순서대로 쌓아 두고, 하나씩 답한다. */
  const hold = () => {
    const signals: AbortSignal[] = [];
    const answers: ((reply: ReturnType<typeof appsReply>) => void)[] = [];
    server.override.set('GET /api/apps', (_, init) => {
      if (init?.signal) signals.push(init.signal);
      return new Promise((resolve) => answers.push(resolve));
    });
    return { signals, answers };
  };

  beforeEach(() => {
    refetchOnWindowReturn();
  });

  test('내 정보 확인이 403으로 막혀도 스스로 되풀이해 부르지 않는다', async () => {
    let checks = 0;
    server.override.set('GET /api/me', () => {
      checks += 1;
      // 되풀이하면 끝없이 이어지지 않게, 여섯 번째에 로그인 전으로 끝낸다.
      return checks < 6
        ? { status: 403, body: { error: { code: 'forbidden', message: 'forbidden' } } }
        : { status: 401, body: { error: { code: 'not_logged_in', message: 'x' } } };
    });
    vi.useFakeTimers();
    open();
    await landing();
    // 되풀이한다면 소개 화면을 보인 뒤에도 이어서 부른다.
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    expect(checks).toBe(1);
  });

  test('다른 사람으로 바뀌면 앞사람의 앱 목록은 새 응답이 오기 전에 보이지 않고, 읽던 요청은 취소한다', async () => {
    server.me = me('approved');
    server.apps = [app('a-app', 'haneul-dev/a-app')];
    open();
    await article('a-app');
    const { signals, answers } = hold();
    server.me = other;
    comeBack();
    await screen.findAllByText('moon-dev');
    await waitFor(() => expect(screen.queryByRole('article')).toBeNull());
    // 앞사람 때 읽던 요청은 취소되어, 늦게 답이 와도 쓰이지 않는다.
    expect(signals[0]?.aborted).toBe(true);
    answers[0]?.(appsReply('a-app'));
    await waitFor(() => expect(answers).toHaveLength(2));
    expect(screen.queryByRole('article')).toBeNull();
    answers[1]?.(appsReply('b-app'));
    await article('b-app');
    expect(screen.queryByRole('article', { name: 'a-app' })).toBeNull();
  });

  test('로그아웃된 뒤 다른 사람이 로그인해도 앞사람의 앱 목록은 보이지 않는다', async () => {
    server.me = me('approved');
    server.apps = [app('a-app', 'haneul-dev/a-app')];
    open();
    await article('a-app');
    server.me = null;
    comeBack();
    await landing();
    const { answers } = hold();
    server.me = other;
    comeBack();
    await heading('앱');
    await waitFor(() => expect(answers).toHaveLength(1));
    expect(screen.queryByRole('article')).toBeNull();
    answers[0]?.(appsReply('b-app'));
    await article('b-app');
  });

  test('다른 사람으로 바뀌면 앞사람이 고른 저장소와 입력은 남지 않는다', async () => {
    server.me = me('approved');
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories = {
      1: { repositories: [repository(12, 'haneul-dev/my-app')] },
    };
    server.branches = { 'haneul-dev/my-app': { branches: ['main'] } };
    open('/apps/new');
    fireEvent.click(await screen.findByRole('radio', { name: 'my-app' }));
    await screen.findByRole('textbox', { name: '앱 이름' });
    server.me = other;
    server.override.set('GET /api/github/installations', () => new Promise(() => undefined));
    comeBack();
    await screen.findAllByText('moon-dev');
    expect(screen.queryByText('haneul-dev/my-app')).toBeNull();
    expect(screen.queryByRole('textbox', { name: '앱 이름' })).toBeNull();
  });
});

const Received = () => <h1>받은 화면</h1>;
const Broken = () => {
  throw new Error('broken');
};

/** 알림을 받은 뒤에야 제목이 나오는 화면. */
function LateTitle() {
  const [isReady, setReady] = useState(false);
  useEffect(() => {
    const onReady = () => setReady(true);
    window.addEventListener('late-title', onReady);
    return () => window.removeEventListener('late-title', onReady);
  }, []);
  return isReady ? <h1 tabIndex={-1}>늦은 제목</h1> : <p>제목은 아직</p>;
}

/** 한 주소의 화면만 바꾼 라우트. */
function replaceScreen(path: string, screen: Pick<RouteObject, 'lazy' | 'Component'>) {
  const replace = (list: RouteObject[]): RouteObject[] =>
    list.map((route) => {
      if (route.path === path) return { path, ...screen } as RouteObject;
      return route.children
        ? ({ ...route, children: replace(route.children) } as RouteObject)
        : route;
    });
  return replace(routes);
}

describe('사용자 화면의 파일', () => {
  type Lazy = () => Promise<{ Component: ComponentType }>;
  /** 사용자 화면의 파일만 `lazy`로 받게 한다. */
  const withUsers = (lazy: Lazy) => replaceScreen('/admin/users', { lazy });
  const never: Lazy = () => new Promise(() => undefined);
  const missing: Lazy = () => Promise.reject(new TypeError('dynamic import failed'));

  beforeEach(() => {
    server.me = me('approved', true);
  });

  test('주소로 바로 열면 받는 동안 불러오는 중이라고 알린다', async () => {
    open('/admin/users', withUsers(never));
    await screen.findByText('불러오는 중');
    expect(screen.queryByRole('heading')).toBeNull();
  });

  test('탭으로 옮기면 받는 동안 보던 화면 위에 알리고, 받으면 바꾼다', async () => {
    let receive = () => {};
    open(
      '/',
      withUsers(
        () =>
          new Promise((resolve) => {
            receive = () => resolve({ Component: Received });
          }),
      ),
    );
    await screen.findByText('아직 앱이 없습니다.');
    expect(screen.queryByText('불러오는 중')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: 'Users' }));
    await screen.findByText('불러오는 중');
    await heading('앱');
    receive();
    await heading('받은 화면');
    expect(screen.queryByText('불러오는 중')).toBeNull();
  });

  test.each(['/', '/admin/users'])('%s에서 받지 못하면 새로고침하게 한다', async (path) => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const router = open(path, withUsers(missing));
    if (path === '/') fireEvent.click(await screen.findByRole('link', { name: 'Users' }));
    await heading('페이지를 표시할 수 없습니다');
    // 새로고침하면 열려던 화면을 다시 받는다.
    expect(router.state.location.pathname).toBe('/admin/users');
    expect(screen.queryByText('불러오는 중')).toBeNull();
    // jsdom은 페이지를 다시 읽지 못한다.
    const reload = vi.fn();
    vi.stubGlobal('location', { ...window.location, reload });
    await click('새로고침');
    expect(reload).toHaveBeenCalledOnce();
  });
});

describe('사용자', () => {
  beforeEach(() => {
    server.me = me('approved', true);
    server.users = [
      user(1, 'the-admin', 'approved', true),
      user(2, 'approved-user', 'approved'),
      user(3, 'revoked-user', 'revoked'),
      user(4, 'waiting-user', 'pending'),
    ];
  });

  test.each([
    ['승인된 사용자', me('approved'), '/', '앱'],
    ['대기 중인 사용자', me('pending'), '/', '가입 상태'],
    ['로그인하지 않은 사용자', null, '/login', 'Liftoff에 로그인'],
  ])('%s는 다른 화면으로 보내고 사용자 목록을 요청하지 않는다', async (_, who, path, title) => {
    server.me = who;
    const router = open('/admin/users');
    await heading(title);
    expect(router.state.location.pathname).toBe(path);
    expect(server.requests.some((r) => r.includes('/api/admin/'))).toBe(false);
  });

  test('관리자인지 알기 전에는 관리 화면의 틀을 보이지 않는다', async () => {
    server.override.set('GET /api/me', () => new Promise(() => undefined));
    open('/admin/users');
    await screen.findByText('불러오는 중');
    expect(screen.queryByRole('heading')).toBeNull();
    expect(screen.queryByRole('navigation')).toBeNull();
  });

  test('승인 대기 탭을 먼저 열고, 탭마다 그 상태만 조회한다', async () => {
    const asked = () => new Set(server.queries('GET /api/admin/users').map(({ status }) => status));
    open('/admin/users');
    await screen.findByText('waiting-user');
    expect(screen.getByRole('tab', { name: '승인 대기', selected: true })).toBe(
      screen.getAllByRole('tab')[0],
    );
    expect(screen.queryByText('approved-user')).toBeNull();
    expect(asked()).toEqual(new Set(['pending']));

    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await screen.findByText('approved-user');
    expect(screen.queryByText('waiting-user')).toBeNull();
    expect(asked()).toEqual(new Set(['pending', 'approved']));
  });

  test('승인하면 목록에서 사라지고 알린다', async () => {
    open('/admin/users');
    await click('waiting-user 승인');
    await screen.findByText('승인 대기 중인 사용자가 없습니다');
    expect(screen.getAllByText('waiting-user 사용자를 승인했습니다.').length).toBeGreaterThan(0);
    expect(server.requests).toContain('POST /api/admin/users/4/approve');
  });

  test('승인 취소는 한 번 더 확인한 뒤에 보낸다', async () => {
    open('/admin/users?status=approved');
    await click('approved-user 승인 취소');
    let dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '닫기' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(server.users[1]?.status).toBe('approved');

    await click('approved-user 승인 취소');
    dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '승인 취소' }));
    await waitFor(() => expect(screen.queryByText('approved-user')).toBeNull());
    expect(server.users[1]?.status).toBe('revoked');
  });

  test('취소한 사용자를 다시 승인할 수 있다', async () => {
    open('/admin/users?status=revoked');
    await click('revoked-user 승인');
    await screen.findByText('승인이 취소된 사용자가 없습니다');
    expect(server.users[2]?.status).toBe('approved');
  });

  test('표 머리글이 있고, 가입일은 머리글 없이도 무엇인지 읽힌다', async () => {
    open('/admin/users');
    await screen.findByText('waiting-user');
    expect(screen.getAllByRole('columnheader').map((each) => each.textContent)).toEqual([
      '사용자',
      '가입일',
      '작업',
    ]);
    expect(screen.getByRole('cell', { name: /^가입일\s*2026/ })).toBeTruthy();
  });

  test('관리자에게는 승인 취소 버튼이 없다', async () => {
    open('/admin/users?status=approved');
    const row = (await screen.findByText('the-admin')).closest('tr') as HTMLElement;
    expect(within(row).getByText('관리자')).toBeTruthy();
    expect(within(row).queryByRole('button')).toBeNull();
  });

  test('목록을 불러오지 못하면 다시 시도할 수 있다', async () => {
    server.fail('GET /api/admin/users', 500);
    open('/admin/users');
    await screen.findByText('사용자 목록을 불러오지 못했습니다');
    server.override.clear();
    await click('다시 시도');
    await screen.findByText('waiting-user');
  });

  test.each([
    [500, /waiting-user 사용자의 상태를 변경하지 못했습니다/],
    [404, /waiting-user 사용자의 상태가 이미 변경되어/],
    [409, /waiting-user 사용자의 상태가 이미 변경되어/],
  ])('승인이 %i로 실패하면 알리고 사용자를 목록에 둔다', async (status, text) => {
    server.fail('POST /api/admin/users/4/approve', status);
    open('/admin/users');
    await click('waiting-user 승인');
    expect((await screen.findAllByText(text)).length).toBeGreaterThan(0);
    expect(screen.getByText('waiting-user')).toBeTruthy();
  });

  test('오프라인에서 누른 승인은 미루지 않고 바로 보내 실패를 알리고, 다시 연결돼도 보내지 않는다', async () => {
    const posts = () => server.requests.filter((r) => r.startsWith('POST')).length;
    open('/admin/users');
    const approve = await button('waiting-user 승인');
    server.override.set('POST /api/admin/users/4/approve', () => {
      throw new TypeError('Failed to fetch');
    });
    onlineManager.setOnline(false);
    fireEvent.click(approve);
    expect(
      (await screen.findAllByText(/waiting-user 사용자의 상태를 변경하지 못했습니다/)).length,
    ).toBeGreaterThan(0);
    expect(posts()).toBe(1);
    server.override.clear();
    // 다시 연결되면 목록을 새로 읽는다. 미뤄 둔 승인이 있으면 그보다 먼저 나간다.
    server.users.push(user(5, 'late-user', 'pending'));
    onlineManager.setOnline(true);
    await screen.findByText('late-user');
    expect(posts()).toBe(1);
    expect(server.users[3]?.status).toBe('pending');
  });

  test('보던 중에 관리자가 아니게 되면 /로 보낸다', async () => {
    const router = open('/admin/users');
    await screen.findByText('waiting-user');
    server.me = me('pending');
    await click('waiting-user 승인');
    await heading('가입 상태');
    expect(router.state.location.pathname).toBe('/');
  });

  test('보던 중에 로그인이 끝나면 로그인 화면으로 보낸다', async () => {
    const router = open('/admin/users');
    await screen.findByText('waiting-user');
    server.me = null;
    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await loginLink();
    expect(router.state.location.pathname).toBe('/login');
  });
});

describe('사용자 페이지', () => {
  const list = 'GET /api/admin/users';
  const pending = (count: number) =>
    Array.from({ length: count }, (_, i) => user(i + 1, `user-${i + 1}`, 'pending'));
  const names = () => screen.queryAllByText(/^user-\d+$/).map((each) => each.textContent);
  const range = (from: number, to: number) =>
    Array.from({ length: from - to + 1 }, (_, i) => `user-${from - i}`);
  const pages = () => screen.queryByRole('navigation', { name: '페이지 매김' });
  const current = () => pages()?.querySelector('[aria-current="page"]')?.textContent;
  const goTo = (page: number) => click(`${page} 페이지로 이동`);
  const isOff = async (name: string) =>
    (await button(name)).getAttribute('aria-disabled') === 'true';

  beforeEach(() => {
    server.me = me('approved', true);
  });

  test('10명까지는 페이지 번호가 없다', async () => {
    server.users = pending(10);
    open('/admin/users');
    await screen.findByText('user-10');
    expect(names()).toEqual(range(10, 1));
    expect(pages()).toBeNull();
  });

  test('한 번에 10명씩 보이고, 첫 페이지와 마지막 페이지에서는 더 가지 못한다', async () => {
    server.users = pending(21);
    const router = open('/admin/users');
    await screen.findByText('user-21');
    expect(names()).toEqual(range(21, 12));
    expect(current()).toBe('1');
    expect(await isOff('이전 페이지로 이동')).toBe(true);

    await click('다음 페이지로 이동');
    await screen.findByText('user-11');
    expect(names()).toEqual(range(11, 2));
    expect(router.state.location.search).toBe('?page=2');
    expect(await isOff('이전 페이지로 이동')).toBe(false);

    await goTo(3);
    await screen.findByText('user-1');
    expect(names()).toEqual(['user-1']);
    expect(current()).toBe('3');
    expect(await isOff('다음 페이지로 이동')).toBe(true);

    await goTo(1);
    await screen.findByText('user-21');
    expect(router.state.location.search).toBe('');
  });

  test('주소의 페이지를 열고, 뒤로 가면 보던 페이지로 돌아간다', async () => {
    server.users = pending(21);
    const router = open('/admin/users?page=2');
    await screen.findByText('user-11');
    expect(server.queries(list).map(({ page }) => page)).not.toContain('1');
    await goTo(3);
    await screen.findByText('user-1');
    await act(() => router.navigate(-1));
    await screen.findByText('user-11');
    expect(current()).toBe('2');
  });

  test.each(['0', '-1', 'x', '1.5', ''])('주소의 페이지가 "%s"이면 1페이지다', async (value) => {
    server.users = pending(11);
    open(`/admin/users?page=${value}`);
    await screen.findByText('user-11');
    expect(current()).toBe('1');
  });

  test.each(['4', '99999999999999999999'])(
    '마지막보다 큰 %s이면 마지막 페이지로 간다',
    async (value) => {
      server.users = pending(21);
      const router = open(`/admin/users?page=${value}`);
      await screen.findByText('user-1');
      expect(current()).toBe('3');
      expect(router.state.location.search).toBe('?page=3');
      expect(router.state.historyAction).toBe('REPLACE');
    },
  );

  test('상태 탭을 바꾸면 1페이지부터 보이고, 이전 탭의 사용자는 남지 않는다', async () => {
    server.users = [...pending(21), user(100, 'approved-user', 'approved')];
    const router = open('/admin/users?page=2');
    await screen.findByText('user-11');
    server.override.set(list, () => new Promise(() => undefined));
    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await waitFor(() => expect(router.state.location.search).toBe('?status=approved'));
    await waitFor(() => expect(screen.queryByText(/^user-/)).toBeNull());
    expect(pages()).toBeNull();
    expect(server.queries(list).at(-1)).toEqual({ status: 'approved', page: '1', limit: '10' });
  });

  test('옮기는 동안 이전 내용을 두고, 다 읽으면 초점을 목록으로 옮긴다', async () => {
    server.users = pending(11);
    open('/admin/users');
    await screen.findByText('user-11');
    let respond = () => {};
    server.override.set(list, async () => {
      await new Promise<void>((resolve) => {
        respond = resolve;
      });
      return { status: 200, body: { users: [server.users[0]], total: 11 } };
    });
    await goTo(2);
    await waitFor(() => expect(screen.getByRole('table').getAttribute('aria-busy')).toBe('true'));
    expect(names()).toEqual(range(11, 2));
    respond();
    await screen.findByText('user-1');
    expect(names()).toEqual(['user-1']);
    expect(screen.getByRole('table').getAttribute('aria-busy')).toBe('false');
    expect(document.activeElement).toBe(screen.getByRole('tabpanel'));
    // 스크린 리더에 바뀐 페이지를 알린다.
    await screen.findByText('2 페이지 중 2 페이지');
  });

  test('옮기지 못하면 알리고, 다시 시도하거나 다른 페이지로 갈 수 있다', async () => {
    server.users = pending(21);
    open('/admin/users');
    await screen.findByText('user-21');
    server.fail(list, 500);
    await goTo(2);
    const main = within(screen.getByRole('main'));
    expect((await main.findByRole('alert')).textContent).toContain(
      '사용자 목록을 불러오지 못했습니다',
    );
    expect(current()).toBe('2');
    server.override.clear();
    await click('다시 시도');
    await screen.findByText('user-11');

    server.fail(list, 500);
    await goTo(3);
    await main.findByRole('alert');
    server.override.clear();
    await goTo(1);
    await screen.findByText('user-21');
  });

  test('승인하면 다음 페이지의 사용자로 채운다', async () => {
    server.users = pending(21);
    open('/admin/users');
    await click('user-21 승인');
    await screen.findByText('user-11');
    expect(names()).toEqual(range(20, 11));
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: '3 페이지로 이동' })).toBeNull(),
    );
  });

  test('처리한 사용자는 목록을 다시 읽을 때까지 다시 처리할 수 없다', async () => {
    server.users = pending(2);
    open('/admin/users');
    await button('user-2 승인');
    let respond = () => {};
    server.override.set(list, async () => {
      await new Promise<void>((resolve) => {
        respond = resolve;
      });
      return { status: 200, body: { users: [server.users[0]], total: 1 } };
    });
    await click('user-2 승인');
    await screen.findAllByText('user-2 사용자를 승인했습니다.');
    await click(/^user-2 승인/);
    expect(server.requests.filter((r) => r.startsWith('POST'))).toHaveLength(1);
    respond();
    await waitFor(() => expect(names()).toEqual(['user-1']));
  });

  test('처리한 뒤 목록을 다시 읽지 못하면 알리고, 처리한 사용자는 다시 읽을 때까지 누르지 못한다', async () => {
    server.users = pending(2);
    open('/admin/users');
    await button('user-2 승인');
    server.fail(list, 500);
    await click('user-2 승인');
    await screen.findByText('사용자 목록을 새로 불러오지 못했습니다');
    await waitFor(async () => expect((await button('user-2 승인')).ariaDisabled).toBe('true'));
    expect((await button('user-1 승인')).ariaDisabled).not.toBe('true');
    expect(server.requests.filter((r) => r.startsWith('POST'))).toHaveLength(1);

    server.override.clear();
    await click('다시 시도');
    await waitFor(() => expect(names()).toEqual(['user-1']));
    expect(screen.queryByText('사용자 목록을 새로 불러오지 못했습니다')).toBeNull();
  });

  test('마지막 페이지가 비면 이전 페이지로, 첫 페이지까지 비면 빈 화면으로 간다', async () => {
    server.users = pending(11);
    const router = open('/admin/users?page=2');
    await click('user-1 승인');
    await screen.findByText('user-11');
    expect(names()).toEqual(range(11, 2));
    expect(router.state.location.search).toBe('');
    await waitFor(() => expect(pages()).toBeNull());

    for (const each of server.users) if (each.id !== 2) each.status = 'approved';
    await click('user-2 승인');
    await screen.findByText('승인 대기 중인 사용자가 없습니다');
  });

  test('비어서 떠난 마지막 페이지가 다시 생기면 열 수 있다', async () => {
    refetchOnWindowReturn();
    server.users = pending(11);
    const router = open('/admin/users?page=2');
    await click('user-1 승인');
    await screen.findByText('user-11');
    await waitFor(() => expect(pages()).toBeNull());

    server.users.push(user(12, 'user-12', 'pending'));
    act(() => {
      window.dispatchEvent(new Event('focus'));
    });
    await goTo(2);
    await waitFor(() => expect(names()).toEqual(['user-2']));
    expect(current()).toBe('2');
    expect(router.state.location.search).toBe('?page=2');
  });

  test('마지막 페이지의 사용자를 취소해도 이전 페이지로 간다', async () => {
    server.users = pending(11).map((each) => ({ ...each, status: 'approved' }));
    open('/admin/users?status=approved&page=2');
    await click('user-1 승인 취소');
    const dialog = await screen.findByRole('alertdialog');
    // 브라우저는 확인창이 열려 있으면 바깥에 초점을 주지 않지만 jsdom은 준다. 닫힌 뒤에 옮기는지 직접 본다.
    const openDialogs: number[] = [];
    screen.getByRole('tabpanel').addEventListener('focus', () => {
      openDialogs.push(screen.queryAllByRole('alertdialog').length);
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '승인 취소' }));
    await screen.findByText('user-11');
    expect(names()).toEqual(range(11, 2));
    expect(document.activeElement).toBe(screen.getByRole('tabpanel'));
    expect(openDialogs).toEqual([0]);
  });
});

describe('저장소 선택', () => {
  const INSTALLATIONS = 'GET /api/github/installations?page=1';
  const REPOSITORIES = 'GET /api/github/installations/1/repositories?page=1';
  const BRANCHES = 'GET /api/github/repositories/haneul-dev/my-app/branches?page=1';
  const RECONNECT = '/api/auth/github/login?to=new-app';

  const count = (request: string) => server.requests.filter((each) => each === request).length;
  /** 저장소 목록의 줄. 하나를 고르면 목록이 접혀 없다. */
  const rows = () => screen.queryAllByRole<HTMLInputElement>('radio');
  const repo = (name: string | RegExp) => screen.findByRole<HTMLInputElement>('radio', { name });
  const pick = async (name: string | RegExp) => fireEvent.click(await repo(name));
  const reopen = () => click('저장소 변경');
  /** 앱을 만들면 가는, 첫 배포의 상세. */
  const firstDeployment = async (router?: ReturnType<typeof open>) => {
    await screen.findByRole('heading', { name: '진행 단계' });
    const made = server.apps.at(-1)?.last_deployment;
    expect(made?.trigger).toBe('app_create');
    if (router) expect(router.state.location.pathname).toBe(`/deployments/${made?.id}`);
  };
  const search = async (word: string) =>
    fireEvent.change(await screen.findByRole('searchbox', { name: '저장소 검색' }), {
      target: { value: word },
    });
  const link = (name: string) => screen.findByRole('link', { name });
  const alert = async (text: string | RegExp) => (await screen.findByText(text)).closest('[role]');
  /** 브랜치 칸. 고른 브랜치가 그 글자다. */
  const branch = () => screen.findByRole('button', { name: /^브랜치/ });
  const account = () => screen.findByRole('combobox', { name: /^GitHub 계정/ });
  const chooseAccount = async (login: string) => {
    fireEvent.click(await account());
    // jsdom은 배치를 계산하지 못해, 자리를 잡기 전의 목록이 숨은 것으로 남는다.
    fireEvent.click(await screen.findByRole('option', { name: login, hidden: true }));
  };

  beforeEach(() => {
    sessionStorage.clear();
    refetchOnWindowReturn();
    server.me = me('approved');
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories = {
      1: {
        repositories: [
          repository(11, 'haneul-dev/blog'),
          repository(12, 'haneul-dev/my-app'),
          repository(13, 'haneul-dev/secret', true),
        ],
      },
    };
    server.branches = {
      'haneul-dev/blog': { branches: ['main'] },
      'haneul-dev/my-app': { branches: ['develop', 'feat/login', 'main'] },
      'haneul-dev/secret': { branches: ['develop', 'main'] },
    };
  });

  test.each([
    ['승인 대기', me('pending'), '/', '가입 상태'],
    ['승인 취소', me('revoked'), '/', '앱'],
    ['로그인 전', null, '/login', 'Liftoff에 로그인'],
  ])('%s이면 다른 화면으로 보내고 GitHub 목록을 요청하지 않는다', async (_, who, path, title) => {
    server.me = who;
    const router = open('/apps/new?installation_id=1&setup_action=install');
    await heading(title);
    expect(router.state.location.pathname).toBe(path);
    expect(server.requests.some((each) => each.includes('/api/github/'))).toBe(false);
  });

  test('저장소 가져오기 버튼에 마우스를 올리면 계정과 저장소 목록을 한 번만 미리 읽는다', async () => {
    open();
    const start = await screen.findByRole('link', { name: '저장소 가져오기' });
    fireEvent.mouseEnter(start);
    await waitFor(() => expect(count(REPOSITORIES)).toBe(1));
    fireEvent.mouseLeave(start);
    fireEvent.mouseEnter(start);
    fireEvent.focus(start);
    expect([count(INSTALLATIONS), count(REPOSITORIES)]).toEqual([1, 1]);
    fireEvent.click(start);
    await heading('저장소 가져오기');
    await repo('my-app');
    // 미리 읽은 목록은 화면이 그대로 쓴다.
    expect([count(INSTALLATIONS), count(REPOSITORIES)]).toEqual([1, 1]);
  });

  test('미리 읽은 지 30초가 지나면 들어갈 때 다시 읽는다', async () => {
    let now = Date.now();
    vi.spyOn(Date, 'now').mockImplementation(() => now);
    open();
    fireEvent.focus(await screen.findByRole('link', { name: '저장소 가져오기' }));
    await waitFor(() => expect(count(REPOSITORIES)).toBe(1));
    now += 31_000;
    fireEvent.click(screen.getByRole('link', { name: '저장소 가져오기' }));
    await repo('my-app');
    await waitFor(() => expect([count(INSTALLATIONS), count(REPOSITORIES)]).toEqual([2, 2]));
  });

  test('연결한 계정이 없으면 계정 목록만 미리 읽는다', async () => {
    server.installations = [];
    open();
    fireEvent.touchStart(await screen.findByRole('link', { name: '저장소 가져오기' }));
    await waitFor(() => expect(count(INSTALLATIONS)).toBe(1));
    expect(server.requests.some((each) => each.includes('/repositories'))).toBe(false);
  });

  test('마우스가 버튼을 스치기만 하면 미리 읽지 않고, 머물러야 읽는다', async () => {
    vi.useFakeTimers();
    open();
    const start = await screen.findByRole('link', { name: '저장소 가져오기' });
    fireEvent.mouseEnter(start);
    fireEvent.mouseLeave(start);
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(count(INSTALLATIONS)).toBe(0);
    // 같은 시계에서 머물면 읽으므로, 위의 0은 시계가 멈춰 있어서가 아니다.
    fireEvent.mouseEnter(start);
    await act(() => vi.advanceTimersByTimeAsync(100));
    await waitFor(() => expect(count(INSTALLATIONS)).toBe(1));
  });

  test('키보드로 버튼에 가면 바로 미리 읽는다', async () => {
    open();
    fireEvent.focus(await screen.findByRole('link', { name: '저장소 가져오기' }));
    await waitFor(() => expect(count(REPOSITORIES)).toBe(1));
  });

  test('앱 목록 위의 버튼도 미리 읽는다', async () => {
    server.apps = [app('blog', 'haneul-dev/blog')];
    open();
    await screen.findByText('1 / 3개 사용 중');
    fireEvent.focus(screen.getByRole('link', { name: '저장소 가져오기' }));
    await waitFor(() => expect(count(REPOSITORIES)).toBe(1));
  });

  test('가져오기 화면에서 보던 계정의 저장소를 미리 읽는다', async () => {
    server.installations = [installation(1, 'haneul-dev'), installation(2, 'moon-labs')];
    server.repositories[2] = { repositories: [repository(21, 'moon-labs/site')] };
    // 가져오기 화면에서 계정을 고른 뒤, 처음부터 다시 열어 첫 화면에서 미리 읽는다.
    open('/apps/new');
    await chooseAccount('moon-labs');
    await repo('site');
    cleanup();
    server.requests = [];
    open();
    fireEvent.focus(await screen.findByRole('link', { name: '저장소 가져오기' }));
    await waitFor(() =>
      expect(count('GET /api/github/installations/2/repositories?page=1')).toBe(1),
    );
    expect(count(REPOSITORIES)).toBe(0);
  });

  test('GitHub가 실패하면 30초 동안 다시 미리 읽지 않는다', async () => {
    let now = Date.now();
    vi.spyOn(Date, 'now').mockImplementation(() => now);
    server.fail(INSTALLATIONS, 503, 'github_unavailable');
    open();
    const start = await screen.findByRole('link', { name: '저장소 가져오기' });
    fireEvent.focus(start);
    await waitFor(() => expect(count(INSTALLATIONS)).toBe(1));
    now += 29_000;
    fireEvent.blur(start);
    fireEvent.focus(start);
    fireEvent.touchStart(start);
    await act(async () => {});
    expect(count(INSTALLATIONS)).toBe(1);
    now += 2_000;
    fireEvent.focus(start);
    await waitFor(() => expect(count(INSTALLATIONS)).toBe(2));
  });

  test.each([
    ['cancelled', 'GitHub 연결을 취소했습니다.'],
    ['expired', '연결 요청이 만료되었습니다. 다시 시도해 주세요.'],
    ['github', 'GitHub에 연결할 수 없습니다. 잠시 후 다시 시도해 주세요.'],
    ['constructor', 'GitHub에 연결하지 못했습니다. 잠시 후 다시 시도해 주세요.'],
  ])('로그인한 채 온 오류(%s)는 이유를 보이고 주소에서 지운다', async (code, text) => {
    const router = open(`/apps/new?login_error=${code}`);
    expect((await alert(text))?.role).toBe('alert');
    await waitFor(() => expect(router.state.location.search).toBe(''));
    await repo('blog');
    expect(screen.getByText(text)).toBeTruthy();
  });

  test('연결한 저장소가 없으면 연결하러 가는 버튼과 조직 승인 안내를 보인다', async () => {
    server.installations = [];
    open('/apps/new');
    await screen.findByRole('heading', { name: '연결한 저장소가 없습니다' });
    expect((await link('GitHub 저장소 연결')).getAttribute('href')).toBe(INSTALL_URL);
    expect(screen.getByText('조직 저장소는 조직 관리자의 승인이 필요할 수 있습니다.')).toBeTruthy();
  });

  test('GitHub에서 돌아온 주소의 설치 ID는 쓰지 않고 지운다', async () => {
    const router = open('/apps/new?installation_id=999&setup_action=install');
    await repo('blog');
    expect(router.state.location).toMatchObject({ pathname: '/apps/new', search: '' });
    expect(router.state.historyAction).toBe('REPLACE');
    expect(server.requests.some((each) => each.includes('999'))).toBe(false);
    expect(screen.queryByText('조직 관리자에게 승인을 요청했습니다')).toBeNull();
  });

  describe('조직 관리자에게 승인을 요청하고 돌아오면', () => {
    const REQUESTED = '조직 관리자에게 승인을 요청했습니다';
    const WAITING = '조직 관리자의 승인을 기다리고 있습니다';
    const requested = async () => {
      const router = open('/apps/new?setup_action=request');
      await repo('blog');
      return router;
    };

    test('승인 뒤에 보인다고 알리고, 목록이 그대로거나 계정만 바꾸면 남아 있다', async () => {
      server.installations.push(installation(2, 'moon-labs'));
      server.repositories[2] = {
        repositories: [repository(21, 'moon-labs/site')],
      };
      const router = await requested();
      expect((await alert(REQUESTED))?.textContent).toContain(
        '승인되면 여기에 저장소가 표시됩니다.',
      );
      await waitFor(() => expect(router.state.location.search).toBe(''));
      const before = count(REPOSITORIES);
      comeBack();
      await waitFor(() => expect(count(REPOSITORIES)).toBe(before + 1));
      await repo('blog');
      expect(screen.getByText(REQUESTED)).toBeTruthy();
      await chooseAccount('moon-labs');
      await repo('site');
      expect(screen.getByText(REQUESTED)).toBeTruthy();
    });

    test('새 계정이 나타나면 사라진다', async () => {
      await requested();
      server.installations = [...server.installations, installation(9, 'new-org')];
      comeBack();
      await waitFor(() => expect(screen.queryByText(REQUESTED)).toBeNull());
    });

    test('보던 계정에 새 저장소가 나타나면 사라진다', async () => {
      await requested();
      server.repositories[1]?.repositories.push(repository(99, 'haneul-dev/approved'));
      comeBack();
      await repo('approved');
      expect(screen.queryByText(REQUESTED)).toBeNull();
    });

    test('닫으면 목록을 다시 불러와도 나오지 않는다', async () => {
      await requested();
      await click('닫기');
      expect(screen.queryByText(REQUESTED)).toBeNull();
      const before = count(REPOSITORIES);
      comeBack();
      await waitFor(() => expect(count(REPOSITORIES)).toBe(before + 1));
      await repo('blog');
      expect(screen.queryByText(REQUESTED)).toBeNull();
    });

    test('연결한 계정이 없으면 안내 하나만 보이고, 계정이 나타나면 저장소를 보인다', async () => {
      const all = server.installations;
      server.installations = [];
      open('/apps/new?setup_action=request');
      await screen.findByRole('heading', { name: WAITING });
      expect(screen.queryByText(REQUESTED)).toBeNull();
      expect(screen.queryByText('연결한 저장소가 없습니다')).toBeNull();
      expect((await link('다른 저장소 연결')).getAttribute('href')).toBe(INSTALL_URL);
      server.installations = all;
      comeBack();
      await repo('blog');
      expect(screen.queryByText(WAITING)).toBeNull();
      expect(screen.queryByText(REQUESTED)).toBeNull();
    });

    test('연결한 계정이 없는 채로 다시 불러오지 못해도 안내는 하나만 보인다', async () => {
      server.installations = [];
      open('/apps/new?setup_action=request');
      await screen.findByRole('heading', { name: WAITING });
      server.fail(INSTALLATIONS, 503, 'github_unavailable');
      comeBack();
      await screen.findByText('GitHub에 연결할 수 없습니다');
      expect(screen.getByRole('heading', { name: WAITING })).toBeTruthy();
      expect(screen.queryByText(REQUESTED)).toBeNull();
    });
  });

  test('저장소를 보이고, 비공개는 표시하고, 저장소와 계정을 바꾸러 갈 수 있다', async () => {
    open('/apps/new');
    await repo('blog');
    expect(rows()).toHaveLength(3);
    await repo(/^secret\s*비공개$/);
    expect((await link('GitHub에서 권한 설정')).getAttribute('href')).toBe(INSTALL_URL);
  });

  test('저장소를 고르면 기본 브랜치가 골라져 있고, 다른 브랜치를 찾아 고를 수 있다', async () => {
    open('/apps/new');
    await pick('my-app');
    await waitFor(async () => expect((await branch()).textContent).toContain('main'));
    await waitFor(() => expect(count(BRANCHES)).toBe(1));
    fireEvent.click(await branch());
    await screen.findByRole('option', { name: 'develop' });
    fireEvent.change(await screen.findByPlaceholderText('브랜치 검색'), {
      target: { value: 'login' },
    });
    expect(screen.getAllByRole('option').map((each) => each.textContent)).toEqual(['feat/login']);
    fireEvent.click(screen.getByRole('option', { name: 'feat/login' }));
    await waitFor(async () => expect((await branch()).textContent).toContain('feat/login'));

    // 다른 저장소를 고르면 그 저장소의 기본 브랜치부터 시작한다.
    await reopen();
    await pick('blog');
    await waitFor(async () => expect((await branch()).textContent).toContain('main'));
  });

  test('101번째 저장소와 브랜치를 찾아 고를 수 있다', async () => {
    const numbers = Array.from({ length: 101 }, (_, i) => i + 1);
    server.repositories[1] = {
      repositories: numbers.map((n) => repository(n, `haneul-dev/repo-${n}`)),
    };
    server.branches['haneul-dev/repo-101'] = {
      branches: ['main', ...numbers.map((n) => `branch-${n}`)],
    };
    open('/apps/new');
    await search(' REPO-101 ');
    await waitFor(() => expect(rows()).toHaveLength(1));
    await pick('repo-101');
    fireEvent.click(await branch());
    fireEvent.click(await screen.findByRole('option', { name: 'branch-101' }));
    await waitFor(async () => expect((await branch()).textContent).toContain('branch-101'));
  });

  test('찾는 이름이 없으면 알리고, 지우면 다시 모두 보인다', async () => {
    open('/apps/new');
    await search('없는-이름');
    await screen.findByRole('heading', { name: '검색 결과가 없습니다' });
    await search('');
    await repo('blog');
    expect(rows()).toHaveLength(3);
  });

  test('저장소를 고르면 목록이 접히고, 무엇을 배포하는지 비공개 표시와 함께 보이고, 그대로 배포한다', async () => {
    open('/apps/new');
    await pick(/^secret/);
    const chosen = (await screen.findByText('haneul-dev/secret')).parentElement as HTMLElement;
    expect(within(chosen).getByText('비공개')).toBeTruthy();
    expect(rows()).toEqual([]);
    expect(screen.queryByRole('searchbox', { name: '저장소 검색' })).toBeNull();
    // 누른 줄이 사라졌으므로 새로 나온 설정으로 간다.
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: '앱 설정' }));
    await click('배포하기');
    await firstDeployment();
    expect(server.posted.map(({ owner, repo }) => `${owner}/${repo}`)).toEqual([
      'haneul-dev/secret',
    ]);
  });

  describe('저장소 변경을 누르면', () => {
    const listed = () => rows().map((each) => each.value);
    const text = (name: string) => screen.getByRole<HTMLInputElement>('textbox', { name });

    test('검색어·정렬·쪽이 그대로인 목록이 나오고, 고른 줄로 초점이 간다', async () => {
      server.repositories[1] = {
        repositories: Array.from({ length: 25 }, (_, i) => ({
          ...repository(i + 1, `haneul-dev/repo-${i + 1}`),
          pushed_at: new Date(Date.UTC(2026, 0, 1) + i * 60_000).toISOString(),
        })),
      };
      server.branches['haneul-dev/repo-3'] = { branches: ['main'] };
      open('/apps/new');
      await search('repo');
      fireEvent.click(await screen.findByRole('combobox', { name: /^정렬/ }));
      fireEvent.click(await screen.findByRole('option', { name: '최근 업데이트순', hidden: true }));
      await click('3 페이지로 이동');
      const before = ['5', '4', '3', '2', '1'];
      await waitFor(() => expect(listed()).toEqual(before));
      await pick('repo-3');
      await screen.findByText('haneul-dev/repo-3');
      await reopen();
      await waitFor(() => expect(listed()).toEqual(before));
      expect(screen.getByRole<HTMLInputElement>('searchbox').value).toBe('repo');
      expect(screen.getByRole('combobox', { name: /^정렬/ }).textContent).toContain(
        '최근 업데이트순',
      );
      expect(document.activeElement).toBe(await repo('repo-3'));
      expect(rows().filter((each) => each.checked)).toEqual([await repo('repo-3')]);
      // 목록을 보는 동안에는 보이지 않는 설정으로 배포할 수 없다.
      expect(screen.queryByRole('button', { name: '배포하기' })).toBeNull();
    });

    test('같은 저장소를 다시 고르면 적던 설정이 남고, 다른 저장소면 새로 시작한다', async () => {
      open('/apps/new');
      await pick('my-app');
      fireEvent.click(await branch());
      fireEvent.click(await screen.findByRole('option', { name: 'develop' }));
      await click(/^고급 설정/);
      fireEvent.change(text('앱 이름'), { target: { value: 'my-site' } });
      fireEvent.change(text('포트'), { target: { value: '3000' } });
      await reopen();
      await pick('my-app');
      expect(text('앱 이름').value).toBe('my-site');
      expect(text('포트').value).toBe('3000');
      expect((await branch()).textContent).toContain('develop');

      await reopen();
      await pick('blog');
      expect(text('앱 이름').value).toBe('blog');
      await click(/^고급 설정/);
      expect(text('포트').value).toBe('8080');
      await waitFor(async () => expect((await branch()).textContent).toContain('main'));
    });
  });

  describe('키보드로 저장소를 고를 때', () => {
    const press = (key: string) =>
      fireEvent.keyDown(document.activeElement as HTMLElement, { key });
    const isFolded = () => screen.queryByRole('button', { name: '저장소 변경' }) !== null;

    test('화살표는 끝에서 처음으로 이어지며 초점만 옮기고, 골라지거나 접히지 않는다', async () => {
      open('/apps/new');
      (await repo('blog')).focus();
      const visited = [];
      for (const key of ['ArrowDown', 'ArrowDown', 'ArrowDown', 'ArrowUp', 'ArrowLeft']) {
        // 브라우저가 라디오를 바로 고르는 기본 동작도 막아야 한다.
        expect(press(key)).toBe(false);
        visited.push(rows().indexOf(document.activeElement as HTMLInputElement));
      }
      expect(visited).toEqual([1, 2, 0, 2, 1]);
      expect(rows().some((each) => each.checked)).toBe(false);
      expect(isFolded()).toBe(false);
      expect(server.requests.some((each) => each.includes('/branches'))).toBe(false);
    });

    test.each([
      ['Enter', 'Enter'],
      ['Space', ' '],
    ])(
      '%s를 누르면 옮긴 줄의 저장소를 고르고 접으며, 고른 줄에서 다시 눌러도 접힌다',
      async (_, key) => {
        open('/apps/new');
        (await repo('blog')).focus();
        press('ArrowDown');
        press(key);
        await button('저장소 변경');
        expect(screen.getByText('haneul-dev/my-app')).toBeTruthy();
        expect(rows()).toEqual([]);
        await reopen();
        press(key);
        await button('저장소 변경');
        expect(rows()).toEqual([]);
      },
    );

    test('저장소 변경에서 누른 Enter를 떼지 않고 있어도, 편 목록이 바로 접히지 않는다', async () => {
      open('/apps/new');
      await pick('my-app');
      await reopen();
      // 누르고 있으면 초점이 옮겨 간 줄에 같은 키가 반복해서 온다.
      const held = { key: 'Enter', repeat: true };
      expect(fireEvent.keyDown(document.activeElement as HTMLElement, held)).toBe(false);
      expect(isFolded()).toBe(false);
      press('Enter');
      expect(isFolded()).toBe(true);
    });

    test('다시 폈을 때 화살표로 둘러봐도 고른 저장소의 표시는 그대로다', async () => {
      open('/apps/new');
      await pick('my-app');
      await reopen();
      press('ArrowDown');
      expect((await repo(/^secret/)) === document.activeElement).toBe(true);
      expect((await repo('my-app')).checked).toBe(true);
      expect(isFolded()).toBe(false);
    });
  });

  test('고른 뒤 저장소를 다시 읽지 못하면 접힌 채로도 알리고, 고른 것과 적던 이름은 남는다', async () => {
    open('/apps/new');
    await pick(/^secret/);
    fireEvent.change(await screen.findByRole('textbox', { name: '앱 이름' }), {
      target: { value: 'my-secret' },
    });
    server.fail(REPOSITORIES, 503, 'github_unavailable');
    comeBack();
    expect((await alert('GitHub에 연결할 수 없습니다'))?.role).toBe('alert');
    expect(screen.getByText('haneul-dev/secret')).toBeTruthy();
    expect(screen.getByText('비공개')).toBeTruthy();
    server.override.clear();
    await click('다시 시도');
    await waitFor(() => expect(screen.queryByText('GitHub에 연결할 수 없습니다')).toBeNull());
    expect(screen.getByRole<HTMLInputElement>('textbox', { name: '앱 이름' }).value).toBe(
      'my-secret',
    );
  });

  test('볼 수 있는 저장소가 없는 계정이면 없다고 알린다', async () => {
    server.repositories[1] = { repositories: [] };
    open('/apps/new');
    await screen.findByRole('heading', { name: '표시할 저장소가 없습니다' });
    await link('GitHub에서 권한 설정');
  });

  describe('긴 목록', () => {
    const TOTAL = 1500;
    const name = (n: number) => `repo-${String(n).padStart(4, '0')}`;
    /** 번호가 클수록 이름은 뒤이고, 최근에 푸시한 순서는 앞이다. */
    const many = (total = TOTAL) =>
      Array.from({ length: total }, (_, i) => ({
        ...repository(i + 1, `haneul-dev/${name(i + 1)}`),
        pushed_at: new Date(Date.UTC(2026, 0, 1) + i * 60_000).toISOString(),
      }));
    const at = (page: number) => REPOSITORIES.replace('page=1', `page=${page}`);
    const listed = () => rows().map((each) => each.value);
    const goTo = (page: number) => click(`${page} 페이지로 이동`);
    const loaded = (count: string) =>
      screen.findByText(`저장소 1,500개 중 ${count}개를 불러왔습니다.`);
    const isDone = async () => {
      await waitFor(() => expect(rows()).not.toEqual([]));
      await waitFor(() => expect(screen.queryByText(/개를 불러왔습니다/)).toBeNull());
    };
    const chooseOrder = async (label: string) => {
      fireEvent.click(await screen.findByRole('combobox', { name: /^정렬/ }));
      fireEvent.click(await screen.findByRole('option', { name: label, hidden: true }));
    };
    /** `pages`의 답을 `release`를 부를 때까지 붙잡는다. */
    const hold = (...pages: number[]) => {
      let release = () => {};
      const gate = new Promise<void>((resolve) => {
        release = resolve;
      });
      for (const page of pages) {
        server.override.set(at(page), async (url) => {
          await gate;
          return server.github(url.pathname, page);
        });
      }
      return () => release();
    };

    beforeEach(() => {
      // GitHub의 순서는 정해져 있지 않다.
      server.repositories[1] = { repositories: many().reverse() };
    });

    test('마지막 저장소를 페이지로도 검색으로도 찾아 고르고, 다시 열어 페이지를 옮겨도 고른 것이 남는다', async () => {
      server.branches[`haneul-dev/${name(TOTAL)}`] = { branches: ['main'] };
      open('/apps/new');
      await isDone();
      expect(listed()).toEqual(['1', '2', '3', '4', '5', '6', '7', '8', '9', '10']);
      await goTo(150);
      await pick(name(TOTAL));
      await screen.findByText('haneul-dev/repo-1500');
      await waitFor(async () => expect((await branch()).textContent).toContain('main'));
      await reopen();
      expect(listed()).toHaveLength(10);
      await goTo(1);
      await repo(name(1));
      await search('REPO-1500');
      await waitFor(() => expect(listed()).toEqual(['1500']));
      expect(rows()[0]?.checked).toBe(true);
    });

    test('최근 업데이트순은 전체에서 정렬하고, 검색과 정렬을 바꾸면 1페이지로 간다', async () => {
      open('/apps/new');
      await isDone();
      await goTo(150);
      await repo(name(TOTAL));
      await chooseOrder('최근 업데이트순');
      await waitFor(() => expect(listed().slice(0, 2)).toEqual(['1500', '1499']));
      await goTo(150);
      await repo(name(1));
      await search('repo-00');
      await waitFor(() => expect(listed().slice(0, 2)).toEqual(['99', '98']));
    });

    test('읽는 동안에도 읽은 것은 찾아 고르고, 없다는 안내는 다 읽은 뒤에만 보인다', async () => {
      const release = hold(...Array.from({ length: 14 }, (_, i) => i + 2));
      open('/apps/new');
      await loaded('100');
      await search(name(1450));
      await pick(name(1450));
      await screen.findByText(`haneul-dev/${name(1450)}`);
      await reopen();
      await search(name(1));
      await screen.findByText('불러오는 중');
      expect(screen.queryByText('검색 결과가 없습니다')).toBeNull();
      release();
      await waitFor(() => expect(listed()).toEqual(['1']));
      await search('없는-이름');
      await screen.findByRole('heading', { name: '검색 결과가 없습니다' });
    });

    test.each([
      ['실패', 503, 'github_unavailable'],
      ['한도 초과', 429, 'github_rate_limited'],
    ])(
      '%s로 멈추면 읽은 것을 남기고, 다시 시도하면 읽지 못한 쪽부터 읽는다',
      async (_, code, reason) => {
        server.fail(at(3), code, reason, { 'Retry-After': '60' });
        open('/apps/new');
        await button('다시 시도');
        expect(listed()).toHaveLength(10);
        expect(screen.getByText(/^저장소 1,500개 중 .*개를 불러왔습니다/)).toBeTruthy();
        server.override.clear();
        await click('다시 시도');
        await isDone();
        expect([count(at(1)), count(at(2)), count(at(3)), count(at(15))]).toEqual([1, 1, 2, 1]);
        expect(screen.queryByRole('button', { name: '다시 시도' })).toBeNull();
      },
    );

    test('한도가 풀리기 전에 다시 시도해 또 실패해도, 그다음에 이어 읽는다', async () => {
      let now = Date.now();
      vi.spyOn(Date, 'now').mockImplementation(() => now);
      server.repositories[1] = { repositories: many(300) };
      server.fail(at(3), 429, 'github_rate_limited', { 'Retry-After': '60' });
      open('/apps/new');
      await button('다시 시도');
      now += 40_000;
      await click('다시 시도');
      await waitFor(() => expect(count(at(3))).toBe(2));
      await waitFor(async () => expect((await button('다시 시도')).ariaBusy).not.toBe('true'));
      now += 40_000;
      server.override.clear();
      await click('다시 시도');
      await isDone();
      expect([count(at(1)), count(at(2)), count(at(3))]).toEqual([1, 1, 3]);
    });

    test('개수가 바뀌어 다시 읽다가 실패해도 보던 것을 남기고, 다시 시도하면 이어 읽는다', async () => {
      const release = hold(...Array.from({ length: 12 }, (_, i) => i + 4));
      open('/apps/new');
      await loaded('300');
      server.override.clear();
      server.repositories[1]?.repositories.unshift(repository(9001, 'haneul-dev/zz-new'));
      server.fail(at(16), 503, 'github_unavailable');
      release();
      await button('다시 시도');
      expect(listed()).toHaveLength(10);
      const before = [count(at(1)), count(at(2)), count(at(16))];
      server.override.clear();
      await click('다시 시도');
      await isDone();
      expect([count(at(1)), count(at(2)), count(at(16))]).toEqual([before[0], before[1], 2]);
      await search('zz-new');
      await waitFor(() => expect(listed()).toEqual(['9001']));
    });

    test('개수가 바뀌어 다시 읽다가 실패하면 새로 읽은 것만 불러온 개수로 센다', async () => {
      const all: Repository[] = many(300);
      server.repositories[1] = { repositories: all };
      const release = hold(3);
      open('/apps/new');
      await screen.findByText('저장소 300개 중 200개를 불러왔습니다.');
      server.override.clear();
      all.shift();
      server.fail(at(2), 503, 'github_unavailable');
      release();
      await button('다시 시도');
      expect(screen.getByText('저장소 299개 중 199개를 불러왔습니다.')).toBeTruthy();
    });

    test.each(['늦게 와도', '실패해도'])(
      '개수가 바뀌어 다시 읽는 중에 고른 저장소의 쪽이 %s 적던 값이 남는다',
      async (how) => {
        const all: Repository[] = many();
        server.repositories[1] = { repositories: all };
        server.branches[`haneul-dev/${name(150)}`] = { branches: ['main'] };
        const release = hold(...Array.from({ length: 12 }, (_, i) => i + 4));
        open('/apps/new');
        await loaded('300');
        await search(name(150));
        await pick(name(150));
        const typed = () =>
          screen.getByRole<HTMLInputElement>('textbox', { name: '앱 이름' }).value;
        fireEvent.change(await screen.findByRole('textbox', { name: '앱 이름' }), {
          target: { value: 'my-typed' },
        });
        server.override.clear();
        all.push(repository(9001, 'haneul-dev/zz-new'));
        let answer = () => {};
        if (how === '실패해도') server.fail(at(2), 503, 'github_unavailable');
        else {
          server.override.set(
            at(2),
            (url) =>
              new Promise((resolve) => {
                answer = () => resolve(server.github(url.pathname, 2));
              }),
          );
        }
        release();
        await waitFor(() => expect(count(at(2))).toBe(2));
        if (how === '실패해도') {
          await button('다시 시도');
          expect(typed()).toBe('my-typed');
          server.override.clear();
          await click('다시 시도');
        } else {
          await waitFor(() => expect(count(at(16))).toBe(1));
          expect(typed()).toBe('my-typed');
          answer();
        }
        await reopen();
        await isDone();
        await pick(name(150));
        expect(typed()).toBe('my-typed');
      },
    );

    test('저장소가 100개면 한 번만 요청한다', async () => {
      server.repositories[1] = { repositories: many(100) };
      open('/apps/new');
      await repo(name(1));
      expect(server.requests.filter((each) => each.includes('/repositories?'))).toEqual([at(1)]);
    });

    test('계정을 바꾸면 앞 계정의 남은 쪽을 요청하지 않고 1페이지부터 보인다', async () => {
      server.installations.push(installation(2, 'moon-labs'));
      server.repositories[2] = {
        repositories: many(30).map((each) => ({ ...each, id: each.id + 5000 })),
      };
      const release = hold(2, 3, 4, 5, 6);
      open('/apps/new');
      await loaded('100');
      await goTo(5);
      await chooseAccount('moon-labs');
      await waitFor(() => expect(listed()[0]).toBe('5001'));
      release();
      await act(async () => {});
      expect(server.requests.some((each) => each === at(7))).toBe(false);
      // 돌아오면 이어서 끝까지 읽는다.
      await chooseAccount('haneul-dev');
      await isDone();
      expect(count(at(1))).toBe(1);
      expect(count(at(15))).toBe(1);
    });

    test.each([
      ['늘어도', (all: Repository[]) => all.unshift(repository(9001, 'haneul-dev/zz-new')), 1501],
      ['줄어도', (all: Repository[]) => all.splice(0, 1), 1499],
    ])('읽는 중에 저장소가 하나 %s 빠지거나 겹치지 않는다', async (_, change, total) => {
      const release = hold(...Array.from({ length: 12 }, (_, i) => i + 4));
      open('/apps/new');
      await loaded('300');
      server.override.clear();
      change(server.repositories[1]?.repositories ?? []);
      release();
      await isDone();
      await search('e');
      await search('');
      const last = Math.ceil(total / 10);
      await goTo(last);
      await waitFor(() => expect(listed()).toHaveLength(total % 10 || 10));
      const expected = [...(server.repositories[1]?.repositories ?? [])]
        .sort((a, b) => (a.name < b.name ? -1 : 1))
        .slice((last - 1) * 10)
        .map(({ id }) => String(id));
      expect(listed()).toEqual(expected);
    });

    test('승인 요청 안내는 그대로면 남고, 하나가 빠지고 하나가 들어와도 사라진다', async () => {
      const asked = '조직 관리자에게 승인을 요청했습니다';
      const release = hold(9, 15);
      open('/apps/new?setup_action=request');
      await loaded('1,300');
      release();
      await isDone();
      expect(screen.getByText(asked)).toBeTruthy();
      comeBack();
      await waitFor(() => expect(count(at(15))).toBe(2));
      expect(screen.getByText(asked)).toBeTruthy();
      server.repositories[1]?.repositories.splice(1400, 1, repository(9001, 'haneul-dev/approved'));
      comeBack();
      await waitFor(() => expect(screen.queryByText(asked)).toBeNull());
    });

    test('읽는 동안 기본 브랜치가 골라져 있고, 마지막 브랜치도 고를 수 있다', async () => {
      server.repositories[1] = { repositories: [repository(12, 'haneul-dev/my-app')] };
      const names = Array.from({ length: 1499 }, (_, i) => `branch-${i + 1}`);
      server.branches['haneul-dev/my-app'] = { branches: [...names, 'main'] };
      let release = () => {};
      server.override.set(
        BRANCHES.replace('page=1', 'page=15'),
        (url) =>
          new Promise((resolve) => {
            release = () => resolve(server.github(url.pathname, 15));
          }),
      );
      open('/apps/new');
      await pick('my-app');
      await waitFor(() =>
        expect(server.requests.some((each) => each.endsWith('page=15'))).toBe(true),
      );
      expect((await branch()).textContent).toContain('main');
      release();
      fireEvent.click(await branch());
      // 역할과 이름으로 찾으면 선택지 1,500개의 이름을 모두 계산해 몇 초가 걸린다.
      const last = (await screen.findByText('branch-1499')).closest('[role="option"]');
      fireEvent.click(last as HTMLElement);
      await waitFor(async () => expect((await branch()).textContent).toContain('branch-1499'));
    });

    test.each([
      ['', 0],
      [' 첫 쪽부터 실패했다가 다시 시도해도 같다.', 1],
      [' 둘째 쪽에서 실패했다가 다시 시도해도 같다.', 2],
    ])('읽다가 떠난 지 30초가 지난 브랜치 목록은 처음부터 다시 읽는다.%s', async (_, failed) => {
      let now = Date.now();
      vi.spyOn(Date, 'now').mockImplementation(() => now);
      server.repositories[1] = {
        repositories: [repository(11, 'haneul-dev/blog'), repository(12, 'haneul-dev/my-app')],
      };
      const names = Array.from({ length: 150 }, (_, i) => `branch-${i + 1}`);
      server.branches['haneul-dev/my-app'] = { branches: ['main', ...names] };
      const second = BRANCHES.replace('page=1', 'page=2');
      server.override.set(second, () => new Promise(() => undefined));
      open('/apps/new');
      await pick('my-app');
      await waitFor(() => expect(count(second)).toBe(1));
      await reopen();
      await pick('blog');
      server.override.clear();
      server.branches['haneul-dev/my-app'] = { branches: ['a-new', 'main', ...names] };
      now += 31_000;
      if (failed) server.fail(failed === 1 ? BRANCHES : second, 503, 'github_unavailable');
      await reopen();
      await pick('my-app');
      if (failed) {
        await button('다시 시도');
        server.override.clear();
        await click('다시 시도');
      }
      fireEvent.click(await branch());
      await screen.findByRole('option', { name: 'branch-150' });
      expect(screen.getByRole('option', { name: 'a-new' })).toBeTruthy();
    });

    test('1,001번째 계정의 저장소도 고를 수 있다', async () => {
      server.installations = [
        ...Array.from({ length: 1000 }, (_, i) => installation(i + 100, `org-${i + 1}`)),
        installation(1, 'haneul-dev'),
      ];
      sessionStorage.setItem(
        'liftoff-github-accounts',
        JSON.stringify({
          account: 100,
          all: server.installations.slice(0, 1000).map(({ id }) => id),
        }),
      );
      open('/apps/new');
      await repo(name(1));
      expect((await account()).textContent).toContain('haneul-dev');
    });
  });

  test('브랜치가 없는 저장소면 할 일을 알리고, 푸시하고 돌아오면 브랜치가 보인다', async () => {
    server.branches['haneul-dev/my-app'] = { branches: [] };
    open('/apps/new');
    await pick('my-app');
    await screen.findByText('브랜치가 없습니다');
    expect(screen.queryByRole('button', { name: /^브랜치/ })).toBeNull();
    server.branches['haneul-dev/my-app'] = { branches: ['main'] };
    comeBack();
    expect((await branch()).textContent).toContain('main');
  });

  describe('앱 만들기', () => {
    const nameInput = () => screen.findByRole('textbox', { name: '앱 이름' });
    const type = async (name: string, value: string) =>
      fireEvent.change(await screen.findByRole('textbox', { name }), { target: { value } });
    const create = () => click('배포하기');
    /** 서버가 막 만든 앱. */
    const created = () =>
      app('my-app', 'haneul-dev/my-app', 'main', {
        serving: false,
        serving_version: null,
        service_state: 'none',
        last_deployment: deployment({
          trigger: 'app_create',
          status: 'queued',
          started_at: null,
          finished_at: null,
        }),
      });
    const posted = (more = {}) => ({
      name: 'my-app',
      owner: 'haneul-dev',
      repo: 'my-app',
      branch: 'main',
      port: 8080,
      health_path: '/',
      ...more,
    });

    test('저장소 이름으로 채운 앱 이름을 고쳐 만들면 첫 배포의 상세로 가고, 뒤로 가면 앱 목록이다', async () => {
      const router = open('/');
      fireEvent.click(await link('저장소 가져오기'));
      await pick('my-app');
      expect(((await nameInput()) as HTMLInputElement).value).toBe('my-app');
      await waitFor(async () => expect((await branch()).textContent).toContain('main'));
      await type('앱 이름', 'my-site');
      await create();
      await firstDeployment(router);
      expect(server.posted).toEqual([posted({ name: 'my-site' })]);
      expect(screen.getAllByText('대기 중').length).toBeGreaterThan(0);
      expect(screen.getAllByText('my-site').length).toBeGreaterThan(0);

      // 만들기 화면으로 돌아가 앱을 또 만들지 않게 한다.
      await act(() => router.navigate(-1));
      await screen.findByRole('heading', { level: 2, name: 'my-site' });
      expect(router.state.location.pathname).toBe('/');
    });

    test('응답에 첫 배포가 없으면 만든 앱이 있는 첫 화면으로 간다', async () => {
      server.override.set('POST /api/apps', () => {
        const made = app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: null });
        server.apps.push(made);
        return { status: 201, body: made };
      });
      const router = open('/apps/new');
      await pick('my-app');
      await create();
      await screen.findByRole('heading', { level: 2, name: 'my-app' });
      expect(router.state.location.pathname).toBe('/');
    });

    test.each([
      ['My_Blog.v2', 'my-blog-v2'],
      ['--Hello--World--', 'hello-world'],
      ['한글', ''],
      [`${'a'.repeat(31)}-b`, 'a'.repeat(31)],
    ])('저장소 이름 %s는 앱 이름 %s로 채운다', async (name, expected) => {
      server.repositories[1] = {
        repositories: [repository(30, `haneul-dev/${name}`)],
      };
      server.branches[`haneul-dev/${name}`] = { branches: ['main'] };
      open('/apps/new');
      await pick(name);
      expect(((await nameInput()) as HTMLInputElement).value).toBe(expected);
    });

    test('고른 브랜치와 고급 설정의 포트·경로로 만든다', async () => {
      open('/apps/new');
      await pick('my-app');
      fireEvent.click(await branch());
      fireEvent.click(await screen.findByRole('option', { name: 'develop' }));
      await waitFor(async () => expect((await branch()).textContent).toContain('develop'));
      expect(screen.getByRole('button', { name: /^고급 설정/ }).ariaExpanded).toBe('false');
      await click(/^고급 설정/);
      expect(
        ((await screen.findByRole('textbox', { name: '포트' })) as HTMLInputElement).value,
      ).toBe('8080');
      await type('포트', '3000');
      await type('준비 확인 경로', '/healthz');
      await create();
      await firstDeployment();
      expect(server.posted).toEqual([
        posted({ branch: 'develop', port: 3000, health_path: '/healthz' }),
      ]);
    });

    describe('고급 설정', () => {
      const advanced = () => screen.getByRole('button', { name: /^고급 설정/ });
      const field = (name: string) => screen.getByRole('textbox', { name });
      const describedBy = (element: HTMLElement) =>
        (element.getAttribute('aria-describedby') ?? '')
          .split(' ')
          .filter(Boolean)
          .map((id) => document.getElementById(id)?.textContent ?? '');

      test('접혀 있으면 지금 값을, 펼치면 이름만 읽고, 바꾸고 접으면 바꾼 값을 보인다', async () => {
        open('/apps/new');
        await pick('my-app');
        await button('고급 설정 포트 8080 준비 확인 경로 /');
        fireEvent.click(advanced());
        await button('고급 설정');
        await type('포트', '3000');
        await type('준비 확인 경로', '/healthz');
        await button('고급 설정');
        fireEvent.click(advanced());
        await button('고급 설정 포트 3000 준비 확인 경로 /healthz');
        // 긴 경로는 줄여 보일 수 있어 마우스를 올리면 전체가 나온다.
        expect(within(advanced()).getByText('/healthz').title).toBe('/healthz');
      });

      test('비운 값은 없음으로 보인다', async () => {
        open('/apps/new');
        await pick('my-app');
        fireEvent.click(advanced());
        await type('포트', '');
        await type('준비 확인 경로', ' ');
        fireEvent.click(advanced());
        await button('고급 설정 포트 없음 준비 확인 경로 없음');
      });

      test.each([
        ['포트', /이 포트에서 요청을 받아야 합니다/],
        ['준비 확인 경로', /정상 응답하면 주소를 새 버전으로 바꿉니다/],
      ])('%s 칸의 설명은 이름 옆의 버튼으로 열고 닫는다', async (name, text) => {
        open('/apps/new');
        await pick('my-app');
        fireEvent.click(advanced());
        const help = await button(`${name} 정보`);
        // 열기 전에도 스크린 리더가 읽을 수 있다.
        expect(describedBy(help).join()).toMatch(text);
        fireEvent.click(help);
        await waitFor(() => expect(screen.getByRole('tooltip').textContent).toMatch(text));
        // 여는 버튼이 폼을 보내지 않는다.
        expect(server.posted).toEqual([]);
      });

      test.each([
        ['포트', 'invalid_port', '1~65535 사이의 숫자를 입력해 주세요.', '준비 확인 경로'],
        ['준비 확인 경로', 'invalid_health_path', '/로 시작하는 경로를 입력해 주세요.', '포트'],
      ])(
        '접은 채 만들다 %s 오류가 나면 펼쳐지고, 그 칸만 오류를 함께 읽는다',
        async (name, code, text, other) => {
          server.fail('POST /api/apps', 400, code);
          open('/apps/new');
          await pick('my-app');
          expect(advanced().ariaExpanded).toBe('false');
          await create();
          await screen.findByText(text);
          expect(advanced().ariaExpanded).toBe('true');
          expect(describedBy(field(name))).toEqual([expect.stringContaining(text)]);
          expect(describedBy(field(other))).toEqual([]);
        },
      );

      test('잘못된 포트를 적고 접은 채 만들어도 펼쳐서 알린다', async () => {
        open('/apps/new');
        await pick('my-app');
        fireEvent.click(advanced());
        await type('포트', '80a');
        fireEvent.click(advanced());
        await create();
        await screen.findByText('1~65535 사이의 숫자를 입력해 주세요.');
        expect(advanced().ariaExpanded).toBe('true');
        expect(server.posted).toEqual([]);
      });
    });

    test('비공개 저장소도 공개 저장소처럼 브랜치를 고르고 앱을 만든다', async () => {
      open('/apps/new');
      await pick(/^secret/);
      fireEvent.click(await branch());
      fireEvent.click(await screen.findByRole('option', { name: 'develop' }));
      await waitFor(async () => expect((await branch()).textContent).toContain('develop'));
      await create();
      await firstDeployment();
      expect(server.posted).toHaveLength(1);
      expect(server.posted[0]).toMatchObject({ branch: 'develop', name: 'secret' });
    });

    test.each([
      [400, 'invalid_name', '앱 이름', /하이픈으로 시작하거나 끝날 수 없습니다/],
      [409, 'name_taken', '앱 이름', '이미 사용 중인 이름입니다.'],
      [400, 'invalid_port', '포트', '1~65535 사이의 숫자를 입력해 주세요.'],
      [400, 'invalid_health_path', '준비 확인 경로', '/로 시작하는 경로를 입력해 주세요.'],
    ])('%i %s: 그 칸에 이유를 보이고, 고치면 지운다', async (status, code, field, text) => {
      server.fail('POST /api/apps', status, code);
      open('/apps/new');
      await pick('my-app');
      await create();
      await screen.findByText(text);
      const input = screen.getByRole('textbox', { name: field });
      expect(input.ariaInvalid).toBe('true');
      expect(screen.queryByText('앱을 만들지 못했습니다')).toBeNull();
      await type(field, 'x');
      expect(input.ariaInvalid).not.toBe('true');
    });

    describe('칸이 틀렸으면 그 칸으로 초점을 옮긴다', () => {
      const isFocused = (name: string) =>
        waitFor(() => expect(document.activeElement).toBe(screen.getByRole('textbox', { name })));

      test.each([
        [400, 'invalid_name', '앱 이름'],
        [409, 'name_taken', '앱 이름'],
        [400, 'invalid_port', '포트'],
        [400, 'invalid_health_path', '준비 확인 경로'],
      ])('%i %s: 고급 설정이 접혀 있어도 %s 칸으로 간다', async (status, code, field) => {
        server.fail('POST /api/apps', status, code);
        open('/apps/new');
        await pick('my-app');
        await create();
        await isFocused(field);
      });

      test('보내기 전에 막은 포트도, 다시 누를 때마다 포트 칸으로 간다', async () => {
        open('/apps/new');
        await pick('my-app');
        await click(/^고급 설정/);
        await type('포트', '80a');
        await click(/^고급 설정/);
        for (let i = 0; i < 2; i++) {
          (await button('배포하기')).focus();
          await create();
          await isFocused('포트');
        }
        expect(server.posted).toEqual([]);
      });

      test('"확인하기" 뒤에 이름이 다른 앱의 것이면 앱 이름 칸으로 간다', async () => {
        server.apps.push(app('my-app', 'haneul-dev/blog'));
        server.override.set('POST /api/apps', () => {
          throw new TypeError('Failed to fetch');
        });
        open('/apps/new');
        await pick('my-app');
        await create();
        await click('확인하기');
        await screen.findByText('이미 사용 중인 이름입니다.');
        await isFocused('앱 이름');
      });
    });

    test.each(['80a', '0', '65536', '99999999999999999999', ''])(
      '포트가 1~65535 정수가 아니면(%s) 보내지 않고 포트 칸에 이유를 보인다',
      async (value) => {
        open('/apps/new');
        await pick('my-app');
        await click(/^고급 설정/);
        await type('포트', value);
        await create();
        await screen.findByText('1~65535 사이의 숫자를 입력해 주세요.');
        expect(screen.getByRole('textbox', { name: '포트' }).ariaInvalid).toBe('true');
        expect(server.posted).toEqual([]);
      },
    );

    test('만드는 동안에는 칸과 버튼을 막아, 이름을 고쳐 다시 보내지 못한다', async () => {
      let finish = () => {};
      server.override.set(
        'POST /api/apps',
        () =>
          new Promise((resolve) => {
            finish = () => {
              const made = created();
              server.apps.push(made);
              resolve({ status: 201, body: made });
            };
          }),
      );
      const router = open('/apps/new');
      await pick('my-app');
      await create();
      await waitFor(() => expect(server.posted).toHaveLength(1));
      const disabled = (element: HTMLElement) =>
        element.ariaDisabled === 'true' || (element as HTMLInputElement).disabled;
      const nameField = await nameInput();
      expect(disabled(nameField)).toBe(true);
      expect(disabled(await branch())).toBe(true);
      fireEvent.change(nameField, { target: { value: 'my-app-2' } });
      expect((nameField as HTMLInputElement).value).toBe('my-app');
      fireEvent.click(screen.getByRole('button', { name: /배포하기/ }));
      finish();
      await firstDeployment(router);
      expect(server.posted).toHaveLength(1);
    });

    test('만드는 동안에는 저장소 변경도 막아 다른 저장소의 폼이 열리지 않는다', async () => {
      let finish = () => {};
      server.override.set(
        'POST /api/apps',
        () =>
          new Promise((resolve) => {
            finish = () => {
              const made = created();
              server.apps.push(made);
              resolve({ status: 201, body: made });
            };
          }),
      );
      open('/apps/new');
      await pick('my-app');
      await create();
      await waitFor(() => expect(server.posted).toHaveLength(1));
      const disabled = (element: HTMLElement) =>
        element.ariaDisabled === 'true' || (element as HTMLInputElement).disabled;
      expect(disabled(await button('저장소 변경'))).toBe(true);
      await reopen();
      expect(rows()).toEqual([]);
      expect(screen.getByText('haneul-dev/my-app')).toBeTruthy();
      expect(((await nameInput()) as HTMLInputElement).value).toBe('my-app');
      finish();
      await firstDeployment();
      expect(server.posted).toHaveLength(1);
      expect(server.requests).not.toContain(
        'GET /api/github/repositories/haneul-dev/blog/branches?page=1',
      );
    });

    test('고른 브랜치가 다시 읽은 뒤 없어지면 기본 브랜치로 바꾸지 않고 다시 고르게 한다', async () => {
      open('/apps/new');
      await pick('my-app');
      fireEvent.click(await branch());
      fireEvent.click(await screen.findByRole('option', { name: 'develop' }));
      await waitFor(async () => expect((await branch()).textContent).toContain('develop'));
      server.branches['haneul-dev/my-app'] = { branches: ['feat/login', 'main'] };
      comeBack();
      await screen.findByText('선택한 브랜치를 찾을 수 없습니다. 다른 브랜치를 선택해 주세요.');
      expect((await branch()).textContent).not.toMatch(/develop|main/);
      await create();
      expect(server.posted).toEqual([]);

      fireEvent.click(await branch());
      fireEvent.click(await screen.findByRole('option', { name: 'feat/login' }));
      await waitFor(async () => expect((await branch()).textContent).toContain('feat/login'));
      await create();
      await firstDeployment();
      expect(server.posted).toEqual([posted({ branch: 'feat/login' })]);
    });

    test.each([
      [404, 'branch_not_found', '브랜치를 찾을 수 없습니다', '다른 브랜치를 선택해 주세요.'],
      [503, 'github_unavailable', 'GitHub에 연결할 수 없습니다', '잠시 후 다시 시도해 주세요.'],
      [500, 'internal', '앱을 만들지 못했습니다', '잠시 후 다시 시도해 주세요.'],
    ])('%i %s: 이유를 알리고, 다시 만들 수 있다', async (status, code, title, body) => {
      server.fail('POST /api/apps', status, code);
      open('/apps/new');
      await pick('my-app');
      await create();
      expect((await alert(title))?.textContent).toContain(body);
      server.override.clear();
      await create();
      await firstDeployment();
      expect(server.posted).toHaveLength(2);
    });

    test('GitHub 요청 한도를 넘었으면 다시 할 수 있는 시각을 알린다', async () => {
      const now = new Date(2026, 11, 18, 15, 0, 30).getTime();
      vi.spyOn(Date, 'now').mockReturnValue(now);
      server.fail('POST /api/apps', 429, 'github_rate_limited', { 'Retry-After': '60' });
      open('/apps/new');
      await pick('my-app');
      await create();
      expect((await alert('GitHub 요청 한도를 초과했습니다'))?.textContent).toContain(
        '오후 3:02 이후에 다시 시도해 주세요.',
      );
    });

    test('다시 연결해야 하면 연결 버튼을 보인다', async () => {
      server.fail('POST /api/apps', 409, 'github_reconnect_required');
      open('/apps/new');
      await pick('my-app');
      await create();
      await alert('GitHub에 다시 연결해 주세요');
      expect((await link('GitHub에 다시 연결')).getAttribute('href')).toBe(RECONNECT);
    });

    test('상한을 넘으면 몇 개까지 만들 수 있는지 알린다', async () => {
      server.appLimit = 1;
      open('/apps/new');
      await pick('my-app');
      server.apps.push(app('blog', 'haneul-dev/blog'));
      await create();
      await alert('앱은 1개까지 만들 수 있습니다');
      expect(screen.getByText('더 만들려면 관리자에게 문의해 주세요.')).toBeTruthy();
    });

    describe('응답을 받지 못하면', () => {
      /** 서버는 받았지만 응답이 닿지 않는다. */
      const lose = (stored: boolean, how: 'network' | 'proxy') =>
        server.override.set('POST /api/apps', () => {
          if (stored) server.apps.push(created());
          if (how === 'network') throw new TypeError('Failed to fetch');
          return { status: 502 };
        });
      const isOff = (element: HTMLElement) =>
        element.ariaDisabled === 'true' || (element as HTMLInputElement).disabled;
      const unsure = () => alert('앱이 만들어졌는지 알 수 없습니다');

      test.each(['network', 'proxy'] as const)(
        '%s: 만들어졌는지 알 수 없다고 알리고, 확인하면 만들어진 앱의 첫 배포로 간다',
        async (how) => {
          lose(true, how);
          const router = open('/apps/new');
          await pick('my-app');
          await create();
          await unsure();
          expect(screen.queryByText('앱을 만들지 못했습니다')).toBeNull();
          // 확인하기 전에는 고치거나 다시 보내지 못한다.
          expect(isOff(await nameInput())).toBe(true);
          expect(isOff(await button('배포하기'))).toBe(true);
          await click('확인하기');
          await firstDeployment(router);
          expect(server.requests).toContain('GET /api/apps/my-app');
          expect(server.posted).toHaveLength(1);
        },
      );

      test('아직 찾지 못하면 만들어지지 않았다고 단정하지 않고, 다시 확인하거나 다시 만들 수 있다', async () => {
        lose(false, 'network');
        open('/apps/new');
        await pick('my-app');
        await create();
        await unsure();
        await click('확인하기');
        await screen.findByText(/^아직 찾지 못했습니다/);
        expect(screen.queryByText('앱이 만들어지지 않았습니다')).toBeNull();
        // 서버가 뒤늦게 저장해, 다시 확인하면 만들어진 앱이 보인다.
        server.apps.push(created());
        await click('확인하기');
        await firstDeployment();
        expect(server.posted).toHaveLength(1);
      });

      test('아직 찾지 못해 다시 만들 때 뒤늦게 저장돼 있었다면, 새 앱을 만들지 않고 그 앱의 첫 배포로 간다', async () => {
        lose(false, 'network');
        const router = open('/apps/new');
        await pick('my-app');
        await create();
        await unsure();
        await click('확인하기');
        await screen.findByText(/^아직 찾지 못했습니다/);
        // 확인한 뒤 서버가 저장을 끝낸다.
        server.apps.push(created());
        server.override.clear();
        await click('다시 만들기');
        expect(isOff(await nameInput())).toBe(false);
        await create();
        await firstDeployment(router);
        expect(server.posted).toHaveLength(2);
        expect(server.apps).toHaveLength(1);
      });

      test('저장되지 않았으면 다시 만든 요청이 그대로 만들어진다', async () => {
        lose(false, 'network');
        open('/apps/new');
        await pick('my-app');
        await create();
        await unsure();
        await click('확인하기');
        await screen.findByText(/^아직 찾지 못했습니다/);
        server.override.clear();
        await click('다시 만들기');
        await create();
        await firstDeployment();
        expect(server.apps).toHaveLength(1);
      });

      test('같은 이름의 다른 저장소 앱이 있으면 이름이 이미 쓰인다고 알린다', async () => {
        server.apps.push(app('my-app', 'haneul-dev/blog'));
        lose(false, 'network');
        open('/apps/new');
        await pick('my-app');
        await create();
        await click('확인하기');
        await screen.findByText('이미 사용 중인 이름입니다.');
        expect(screen.getByRole('textbox', { name: '앱 이름' }).ariaInvalid).toBe('true');
      });

      test('이름이 이미 쓰이는데 저장소·브랜치·포트·경로가 모두 같은 앱이면 만들어진 것으로 보고, 첫 배포가 지난 앱이면 첫 화면으로 간다', async () => {
        server.apps.push(app('my-app', 'haneul-dev/my-app'));
        const router = open('/apps/new');
        await pick('my-app');
        await create();
        await heading('앱');
        expect(router.state.location.pathname).toBe('/');
        expect(server.posted).toHaveLength(1);
      });

      test('응답을 놓친 적 없이 예전에 만든 같은 앱과 이름이 겹치면, 예전 첫 배포를 새 결과처럼 보이지 않고 첫 화면으로 간다', async () => {
        server.apps.push(created());
        const router = open('/apps/new');
        await pick('my-app');
        await create();
        await heading('앱');
        expect(router.state.location.pathname).toBe('/');
        expect(server.apps).toHaveLength(1);
      });

      test.each([
        ['포트', { port: 3000 }],
        ['준비 확인 경로', { health_path: '/healthz' }],
      ])(
        '이름이 이미 쓰이는데 %s가 다른 앱이면 이름 오류를 보이고 첫 화면으로 가지 않는다',
        async (_, other) => {
          vi.useFakeTimers();
          server.apps.push({ ...app('my-app', 'haneul-dev/my-app'), ...other });
          const router = open('/apps/new');
          await pick('my-app');
          await create();
          await screen.findByText('이미 사용 중인 이름입니다.');
          await act(() => vi.advanceTimersByTimeAsync(5_000));
          expect(server.requests).toContain('GET /api/apps/my-app');
          expect(router.state.location.pathname).toBe('/apps/new');
          expect(screen.getByText('이미 사용 중인 이름입니다.')).toBeTruthy();
        },
      );

      test('이름이 이미 쓰이는데 다른 브랜치의 앱이면 이름 오류를 보인다', async () => {
        vi.useFakeTimers();
        server.apps.push(app('my-app', 'haneul-dev/my-app', 'develop'));
        const router = open('/apps/new');
        await pick('my-app');
        await create();
        await screen.findByText('이미 사용 중인 이름입니다.');
        // 확인이 끝나도록 시계를 흘려 보낸 뒤에도 화면은 그대로다.
        await act(() => vi.advanceTimersByTimeAsync(5_000));
        expect(server.requests).toContain('GET /api/apps/my-app');
        expect(router.state.location.pathname).toBe('/apps/new');
        expect(screen.getByText('이미 사용 중인 이름입니다.')).toBeTruthy();
      });

      test('확인하지 못하면 모르는 채로 두고, 다시 확인할 수 있다', async () => {
        lose(true, 'network');
        open('/apps/new');
        await pick('my-app');
        await create();
        await unsure();
        server.fail('GET /api/apps/my-app', 500, 'internal');
        await click('확인하기');
        await screen.findByText('확인하지 못했습니다. 잠시 후 다시 확인해 주세요.');
        expect(isOff(await nameInput())).toBe(true);
        server.override.delete('GET /api/apps/my-app');
        await click('확인하기');
        await firstDeployment();
        expect(server.posted).toHaveLength(1);
      });
    });

    test('만들 때 승인이 취소돼 있으면 앱 화면으로 보내고 취소를 알린다', async () => {
      open('/apps/new');
      await pick('my-app');
      server.me = me('revoked');
      await create();
      await heading('앱');
      await screen.findByText('승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다');
    });
  });

  describe('계정이 여럿이면', () => {
    beforeEach(() => {
      server.installations.push(installation(2, 'moonlight-labs'));
      server.repositories[2] = {
        repositories: [repository(21, 'moonlight-labs/site')],
      };
      server.branches['moonlight-labs/site'] = { branches: ['main'] };
    });

    test('계정을 바꾸면 그 계정의 저장소만 보이고, 고른 것과 찾던 말은 지워진다', async () => {
      open('/apps/new');
      await pick('my-app');
      await branch();
      await reopen();
      await search('my');
      await waitFor(() => expect(rows()).toHaveLength(1));
      await chooseAccount('moonlight-labs');
      await repo('site');
      expect(rows()).toHaveLength(1);
      expect(rows()[0]?.checked).toBe(false);
      expect(screen.queryByRole('button', { name: /^브랜치/ })).toBeNull();
      expect(screen.queryByText('선택한 저장소에 접근할 수 없습니다')).toBeNull();
    });

    test('GitHub에 다녀오면 보던 계정이 보인다', async () => {
      open('/apps/new');
      await chooseAccount('moonlight-labs');
      await repo('site');
      cleanup();
      open('/apps/new?setup_action=update');
      await repo('site');
    });

    test('GitHub에서 새로 연결한 계정이 있으면 그 계정이 보인다', async () => {
      const added = server.installations.pop();
      open('/apps/new');
      await repo('blog');
      cleanup();
      if (added) server.installations.push(added);
      open('/apps/new?installation_id=2&setup_action=install');
      await repo('site');
    });

    test('보던 계정의 연결이 끊기면 남은 계정을 보인다', async () => {
      open('/apps/new');
      await repo('blog');
      server.installations.shift();
      delete server.repositories[1];
      comeBack();
      await repo('site');
      expect(screen.queryByRole('radio', { name: 'blog' })).toBeNull();
    });
  });

  test('창으로 돌아오면 다시 읽고, 고른 저장소가 없어졌으면 알린다', async () => {
    open('/apps/new');
    await pick('my-app');
    await branch();
    server.repositories[1]?.repositories.splice(1, 1, repository(14, 'haneul-dev/new-one'));
    comeBack();
    await repo('new-one');
    await screen.findByText('선택한 저장소에 접근할 수 없습니다');
    expect(screen.queryByRole('button', { name: /^브랜치/ })).toBeNull();
    await pick('new-one');
    expect(screen.queryByText('선택한 저장소에 접근할 수 없습니다')).toBeNull();
  });

  test('저장소를 고르는 사이 접근이 끊기면 목록을 다시 읽는다', async () => {
    open('/apps/new');
    await repo('my-app');
    server.repositories[1]?.repositories.splice(1, 1);
    delete server.branches['haneul-dev/my-app'];
    await pick('my-app');
    await screen.findByText('선택한 저장소에 접근할 수 없습니다');
    expect(count(REPOSITORIES)).toBe(2);
  });

  test('설치가 없어졌는데 목록에 계속 있어도 되풀이해 부르지 않는다', async () => {
    vi.useFakeTimers();
    delete server.repositories[1];
    open('/apps/new');
    await screen.findByText('저장소를 불러오지 못했습니다');
    await waitFor(() => expect(count(INSTALLATIONS)).toBe(2));
    // 되풀이한다면 이 사이에 나타난다.
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect([count(INSTALLATIONS), count(REPOSITORIES)]).toEqual([2, 1]);
  });

  test.each([INSTALLATIONS, REPOSITORIES, BRANCHES])(
    '%s: 다시 연결해야 하면 로그인은 둔 채 연결 버튼만 보인다',
    async (request) => {
      server.fail(request, 409, 'github_reconnect_required');
      open('/apps/new');
      if (request === BRANCHES) await pick('my-app');
      await screen.findByRole('heading', { name: 'GitHub에 다시 연결해 주세요' });
      expect((await link('GitHub에 다시 연결')).getAttribute('href')).toBe(RECONNECT);
      expect(screen.queryByRole('button', { name: '다시 시도' })).toBeNull();
      expect(rows()).toEqual([]);
      await heading('저장소 가져오기');
    },
  );

  describe.each([
    [INSTALLATIONS, '저장소를 불러오지 못했습니다'],
    [REPOSITORIES, '저장소를 불러오지 못했습니다'],
    [BRANCHES, '브랜치를 불러오지 못했습니다'],
  ])('%s가 실패하면', (request, other) => {
    const show = async () => {
      open('/apps/new');
      if (request === BRANCHES) await pick('my-app');
    };
    const shown = async () => {
      if (request === BRANCHES) await branch();
      else await repo('blog');
    };

    test.each([
      [503, 'github_unavailable', 'GitHub에 연결할 수 없습니다'],
      [500, 'internal', other],
    ])('%i: 이유를 알리고, 누를 때만 다시 부른다', async (status, code, text) => {
      server.fail(request, status, code);
      await show();
      expect((await alert(text))?.textContent).toContain('잠시 후 다시 시도해 주세요.');
      // 목록 자리는 빈 화면 안내로 채우고, 폼 안의 브랜치만 띠로 알린다.
      const isHeading = screen.queryByRole('heading', { name: text }) !== null;
      expect(isHeading).toBe(request !== BRANCHES);
      comeBack();
      expect(count(request)).toBe(1);

      server.override.clear();
      await click('다시 시도');
      await shown();
      expect(count(request)).toBe(2);
      expect(screen.queryByText(text)).toBeNull();
    });

    test('다시 시도하는 동안 이유와 버튼을 그대로 둔다', async () => {
      server.fail(request, 503, 'github_unavailable');
      await show();
      await button('다시 시도');
      server.override.set(request, () => new Promise(() => undefined));
      await click('다시 시도');
      await waitFor(() => expect(count(request)).toBe(2));
      expect(screen.getByText('GitHub에 연결할 수 없습니다')).toBeTruthy();
      expect(screen.getByRole('button', { name: /다시 시도/ })).toBeTruthy();
    });

    test('한도를 넘었으면 다시 할 수 있는 시각을 분 단위로 올려 알린다', async () => {
      const now = new Date(2026, 11, 18, 15, 0, 30).getTime();
      vi.spyOn(Date, 'now').mockReturnValue(now);
      server.fail(request, 429, 'github_rate_limited', { 'Retry-After': '1200' });
      await show();
      expect((await alert('GitHub 요청 한도를 초과했습니다'))?.textContent).toContain(
        '오후 3:21 이후에 다시 시도해 주세요.',
      );
      await button('다시 시도');
    });
  });

  test('다시 읽다가 실패하면 보던 목록을 두고 알린다', async () => {
    open('/apps/new');
    await repo('blog');
    server.fail(REPOSITORIES, 503, 'github_unavailable');
    comeBack();
    await screen.findByText('GitHub에 연결할 수 없습니다');
    expect(rows()).toHaveLength(3);
  });

  test.each([
    ['로그인이 끝나면', null, '/login', 'Liftoff에 로그인'],
    ['승인이 취소되면', me('revoked'), '/', '앱'],
  ])('보던 중에 %s 맞는 화면으로 보낸다', async (_, who, path, title) => {
    const router = open('/apps/new');
    await repo('my-app');
    server.me = who;
    await pick('my-app');
    await heading(title);
    expect(router.state.location.pathname).toBe(path);
  });

  test('로그아웃하면 소개 화면으로 가고, 읽은 저장소는 남지 않는다', async () => {
    const router = open('/apps/new');
    await repo('blog');
    await clickLogout();
    await landing();
    expect(router.state.location.pathname).toBe('/');
    server.me = me('approved');
    server.override.set(INSTALLATIONS, () => new Promise(() => undefined));
    comeBack();
    await heading('앱');
    await act(() => router.navigate('/apps/new'));
    await heading('저장소 가져오기');
    expect(rows()).toEqual([]);
  });
});

describe('앱 목록', () => {
  const card = async (name: string) => within(await screen.findByRole('article', { name }));
  const count = () => server.requests.filter((each) => each === 'GET /api/apps').length;

  beforeEach(() => {
    server.me = me('approved');
    server.apps = [
      app('my-app', 'haneul-dev/my-app'),
      app('blog', 'haneul-dev/blog', 'develop', {
        serving: false,
        serving_version: null,
        service_state: 'none',
        last_deployment: deployment({ status: 'failed', commit_sha: '9d1e0c7aa1' }),
      }),
    ];
  });

  test('주소·저장소·브랜치와 서비스 여부, 마지막 배포를 따로 보인다', async () => {
    open();
    const live = await card('my-app');
    expect(live.getByRole('link', { name: /^my-app\.apps\.example/ }).getAttribute('href')).toBe(
      'https://my-app.apps.example',
    );
    expect(live.getByRole('link', { name: /^haneul-dev\/my-app/ }).getAttribute('href')).toBe(
      'https://github.com/haneul-dev/my-app',
    );
    expect(live.getByText('main')).toBeTruthy();
    expect(live.getByText('서비스 중')).toBeTruthy();
    expect(live.getByText('성공')).toBeTruthy();
    expect(live.getByText('3f9c1ab')).toBeTruthy();

    const failed = await card('blog');
    expect(failed.getByText('develop')).toBeTruthy();
    expect(failed.getByText('서비스 전')).toBeTruthy();
    expect(failed.getByText('실패')).toBeTruthy();
    expect(failed.getByText('Liftoff 서버 문제로 배포하지 못했습니다')).toBeTruthy();

    expect(screen.getByText('2 / 3개 사용 중')).toBeTruthy();
    expect(
      (await screen.findByRole('link', { name: '저장소 가져오기' })).getAttribute('href'),
    ).toBe('/apps/new');
    expect(screen.queryByRole('figure')).toBeNull();
  });

  test.each([
    ['성공했으면 커밋 번호를', {}, '성공9d1e0c73분 전'],
    [
      '실패했으면 커밋 번호 뒤에 이유를',
      { status: 'failed', reason: { code: 'build_failed' } },
      '실패9d1e0c7빌드에 실패했습니다3분 전',
    ],
    [
      '진행 중이면 지난 시간 없이 커밋 번호를',
      { status: 'running', finished_at: null },
      '배포 중9d1e0c73분 전',
    ],
    [
      '커밋이 정해지기 전이면 번호 없이 상태를',
      { status: 'queued', commit_message: '', commit_sha: '', started_at: null },
      '대기 중3분 전',
    ],
  ] as const)('마지막 배포에 %s 보인다', async (_, more, shown) => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', {
        last_deployment: deployment({
          commit_sha: '9d1e0c7aa1',
          commit_message: '타임아웃 늘리기',
          created_at: ago(200),
          started_at: ago(190),
          ...more,
        }),
      }),
    ];
    open();
    const last = (await card('my-app')).getByRole('link', { name: /^최근 배포/ });
    expect(last.textContent).toBe(`최근 배포${shown}`);
  });

  test('이유는 줄여 보일 수 있어 마우스를 올리면 전체가 나온다', async () => {
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: failed('start_failed') }),
    ];
    open();
    await card('my-app');
    const reason = screen.getByText('앱을 시작하지 못했습니다');
    expect(reason.title).toBe('앱을 시작하지 못했습니다');
  });

  test('마지막 배포의 시각은 얼마나 지났는지로 보이고, 화면을 열어 두면 따라 바뀐다', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    const at = ago(20);
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', {
        last_deployment: deployment({ created_at: at }),
      }),
    ];
    open();
    const last = within((await card('my-app')).getByRole('link', { name: /^최근 배포/ }));
    expect(last.getByText('방금').title).toBe(shownTime(at));
    await act(() => vi.advanceTimersByTimeAsync(3 * 60_000));
    expect(last.getByText('3분 전')).toBeTruthy();
    // 끝난 배포뿐이면 시간이 지나도 목록을 다시 읽지 않는다.
    expect(count()).toBe(1);
  });

  test('상한까지 만들었으면 상한을 알리고 새 앱을 막는다', async () => {
    server.appLimit = 2;
    open();
    await screen.findByText('앱은 2개까지 만들 수 있습니다.');
    const full = await button('저장소 가져오기');
    expect(full.ariaDisabled === 'true' || (full as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
  });

  test('접근이 끊긴 앱에만 안내와 다시 연결 링크를 보인다', async () => {
    const reconnect = 'https://github.com/settings/installations/7';
    server.apps[1] = {
      ...app('blog', 'haneul-dev/blog'),
      access: { lost: true, reason: 'installation_suspended', reconnect_url: reconnect },
    };
    open();
    const lost = await card('blog');
    expect(lost.getByText('저장소 연결이 끊겨 배포가 중지되었습니다')).toBeTruthy();
    expect(lost.getByRole('link', { name: '다시 연결' }).getAttribute('href')).toBe(reconnect);
    expect((await card('my-app')).queryByRole('link', { name: '다시 연결' })).toBeNull();
  });

  test.each([
    ['승인이 취소된 주인', 'revoked', {}],
    ['삭제 중', 'approved', { state: 'deleting' }],
  ] as const)(
    '%s의 앱은 접근이 끊긴 사실만 알리고 배포 재개 안내와 다시 연결 링크는 두지 않는다',
    async (_, status, more) => {
      server.me = me(status);
      server.apps[1] = {
        ...app('blog', 'haneul-dev/blog', 'main', more),
        access: {
          lost: true,
          reason: 'installation_suspended',
          reconnect_url: 'https://github.com/settings/installations/7',
        },
      };
      open();
      const lost = await card('blog');
      expect(lost.getByText('저장소 연결이 끊겼습니다')).toBeTruthy();
      expect(lost.queryByText(/배포가 중지/)).toBeNull();
      expect(lost.queryByRole('link', { name: '다시 연결' })).toBeNull();
    },
  );

  describe('진행 중인 배포를 지켜볼 때', () => {
    const deploying = () =>
      app('my-app', 'haneul-dev/my-app', 'main', {
        last_deployment: deployment({ status: 'running', commit_sha: 'abcdef1234' }),
      });
    /** 시계를 직접 흘려 보낸다. */
    const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

    test('진행 중인 배포가 있을 때만 5초마다 다시 읽는다', async () => {
      vi.useFakeTimers();
      const running = deploying();
      server.apps = [running];
      open();
      await (await card('my-app')).findByText('배포 중');
      expect(count()).toBe(1);
      running.last_deployment = deployment({ commit_sha: 'abcdef1234' });
      await advance(5_000);
      await (await card('my-app')).findByText('성공');
      expect(count()).toBe(2);
      await advance(20_000);
      expect(count()).toBe(2);
    });

    test('읽지 못하는 일이 이어지면 간격을 늘리고, 읽으면 5초로 돌아간다', async () => {
      vi.useFakeTimers();
      server.apps = [deploying()];
      open();
      await (await card('my-app')).findByText('배포 중');
      expect(count()).toBe(1);
      // 읽지 못하면 한 번 더 시도하므로 폴링 한 번이 요청 둘이다.
      server.fail('GET /api/apps', 503);
      await advance(5_000);
      expect(count()).toBe(3);
      await advance(8_000);
      expect(count()).toBe(3);
      await advance(4_000);
      expect(count()).toBe(5);
      await advance(15_000);
      expect(count()).toBe(5);
      server.override.clear();
      await advance(6_000);
      expect(count()).toBe(6);
      await advance(5_000);
      expect(count()).toBe(7);
    });

    test('서버가 기다리라고 한 동안은 폴링도 창 복귀도 부르지 않는다', async () => {
      refetchOnWindowReturn();
      vi.useFakeTimers();
      server.apps = [deploying()];
      open();
      await (await card('my-app')).findByText('배포 중');
      server.fail('GET /api/apps', 429, 'rate_limited', { 'Retry-After': '120' });
      await advance(5_000);
      expect(count()).toBe(2);
      await advance(100_000);
      comeBack();
      await advance(0);
      expect(count()).toBe(2);
      await advance(15_000);
      expect(count()).toBe(2);
      server.override.clear();
      await advance(6_000);
      expect(count()).toBe(3);
    });
  });

  test('다시 읽지 못하면 보던 목록을 두고 알리며, 다시 시도하면 안내가 사라진다', async () => {
    refetchOnWindowReturn();
    open();
    await card('my-app');
    server.fail('GET /api/apps', 500);
    comeBack();
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    expect(screen.getAllByRole('article')).toHaveLength(2);
    server.override.clear();
    await click('다시 시도');
    await waitFor(() =>
      expect(screen.queryByText('앱 목록을 새로 불러오지 못했습니다')).toBeNull(),
    );
    expect(screen.getAllByRole('article')).toHaveLength(2);
  });

  test('목록을 불러오는 동안에는 앱이 없다고 하지 않는다', async () => {
    let answer = () => {};
    server.override.set(
      'GET /api/apps',
      () =>
        new Promise((resolve) => {
          answer = () => resolve({ status: 200, body: { apps: [], count: 0, limit: 1 } });
        }),
    );
    open();
    await screen.findByText('불러오는 중');
    await heading('앱');
    expect(screen.queryByText('아직 앱이 없습니다.')).toBeNull();
    await act(async () => answer());
    await screen.findByText('아직 앱이 없습니다.');
  });

  test('목록을 불러오지 못하면 다시 시도할 수 있다', async () => {
    server.fail('GET /api/apps', 500);
    server.apps = [];
    open();
    await screen.findByRole('heading', { name: '앱 목록을 불러오지 못했습니다' });
    expect(screen.queryByText('아직 앱이 없습니다.')).toBeNull();
    server.override.clear();
    await click('다시 시도');
    await screen.findByText('아직 앱이 없습니다.');
  });

  test('로그아웃하면 읽은 앱 목록이 남지 않는다', async () => {
    const router = open();
    await card('my-app');
    await clickLogout();
    await landing();
    server.me = me('approved');
    server.override.set('GET /api/apps', () => new Promise(() => undefined));
    await act(() => router.navigate('/login'));
    await act(() => router.navigate('/'));
    await heading('앱');
    expect(screen.queryByRole('article')).toBeNull();
  });
});

const isOff = (element: HTMLElement) =>
  element.ariaDisabled === 'true' || (element as HTMLButtonElement).disabled;

describe('사용자 앱 관리', () => {
  const row = async (name: string) => {
    const cell = (await screen.findAllByText(name)).find((each) => each.closest('tr'));
    return within(cell?.closest('tr') as HTMLElement);
  };
  beforeEach(() => {
    server.me = me('approved', true);
    server.adminApps = [
      adminApp('blog', 'minji-kim'),
      adminApp('shop', 'jun-park', {
        state: 'down',
        serving: false,
        version: 4,
        takedown: {
          reason: '스팸 사이트로 신고됨',
          at: '2026-12-19T01:00:00Z',
          by_login: 'the-admin',
        },
      }),
    ];
  });

  test('관리자가 아니면 /로, 로그인하지 않았으면 /login으로 보낸다', async () => {
    server.me = me('approved');
    const router = open('/admin/apps');
    await heading('앱');
    expect(router.state.location.pathname).toBe('/');
    cleanup();
    server.me = null;
    const loggedOut = open('/admin/apps');
    await heading('Liftoff에 로그인');
    expect(loggedOut.state.location.pathname).toBe('/login');
    expect(server.requests.some((each) => each.includes('/api/admin/apps'))).toBe(false);
  });

  test('모든 사용자의 앱을 소유자, 주소, 저장소·브랜치, 상태와 함께 보인다', async () => {
    open('/admin/apps');
    await heading('사용자 앱');
    expect(screen.getAllByRole('columnheader').map((each) => each.textContent)).toEqual([
      '앱',
      '소유자',
      '저장소',
      '상태',
      '작업',
    ]);
    const blog = await row('blog');
    expect(blog.getByText('minji-kim')).toBeTruthy();
    expect(blog.getByRole('link', { name: /^blog\.apps\.example/ }).getAttribute('href')).toBe(
      'https://blog.apps.example',
    );
    expect(blog.getByRole('link', { name: /^minji-kim\/blog/ })).toBeTruthy();
    expect(blog.getByText('main')).toBeTruthy();
    expect(blog.getByText('서비스 중')).toBeTruthy();
    const shop = await row('shop');
    expect(shop.getByText('일시 중지됨')).toBeTruthy();
    expect(shop.getByText('스팸 사이트로 신고됨')).toBeTruthy();
  });

  test('전체 탭을 먼저 열고, 일시 중지됨 탭은 일시 중지된 앱만 조회한다', async () => {
    const asked = () =>
      new Set(server.queries('GET /api/admin/apps').map(({ filter }) => filter ?? 'all'));
    open('/admin/apps');
    await row('blog');
    expect(screen.getByRole('tab', { name: '전체', selected: true })).toBe(
      screen.getAllByRole('tab')[0],
    );
    expect(asked()).toEqual(new Set(['all']));
    fireEvent.click(screen.getByRole('tab', { name: '일시 중지됨' }));
    await screen.findByText('shop');
    expect(screen.queryByText('blog')).toBeNull();
    expect(asked()).toEqual(new Set(['all', 'taken_down']));
  });

  test('일시 중지된 앱이 없으면 없다고 알린다', async () => {
    server.adminApps = [adminApp('blog', 'minji-kim')];
    open('/admin/apps?filter=taken_down');
    await screen.findByText('일시 중지된 앱이 없습니다');
  });

  test('일시 중지는 이유를 적어야 보낼 수 있고, 이유와 목록의 버전을 함께 보낸다', async () => {
    open('/admin/apps');
    fireEvent.click(await button('blog 일시 중지'));
    const dialog = await screen.findByRole('dialog', { name: 'blog 앱을 일시 중지할까요?' });
    expect(within(dialog).getByText(/재개할 때까지 앱에 접속할 수 없습니다\./)).toBeTruthy();
    expect(within(dialog).getByText(/이유는 앱 소유자에게 그대로 보입니다\./)).toBeTruthy();
    const help = within(dialog).getByRole('button', { name: '이유 정보' });
    expect(document.getElementById(help.getAttribute('aria-describedby') ?? '')?.textContent).toBe(
      '512자까지 쓸 수 있습니다.',
    );
    const submit = within(dialog).getByRole('button', { name: '일시 중지' });
    expect(isOff(submit)).toBe(true);
    const reason = within(dialog).getByRole('textbox', { name: /이유/ });
    fireEvent.change(reason, { target: { value: '   ' } });
    expect(isOff(submit)).toBe(true);
    // 꺼진 버튼을 눌러도, 양식을 제출해도 보내지 않는다.
    fireEvent.click(submit);
    fireEvent.submit(reason.closest('form') as HTMLFormElement);
    await act(async () => {});
    expect(server.requests.some((each) => each.startsWith('POST'))).toBe(false);
    expect(screen.getByRole('dialog')).toBe(dialog);

    fireEvent.change(reason, { target: { value: ' 저작권 신고가 들어왔습니다 ' } });
    expect(isOff(submit)).toBe(false);
    fireEvent.click(submit);
    await screen.findAllByText('blog 앱을 일시 중지했습니다.');
    expect(server.bodies.get(`POST /api/admin/apps/${server.adminApps[0]?.id}/takedown`)).toEqual({
      reason: '저작권 신고가 들어왔습니다',
      version: 1,
    });
    const blog = await row('blog');
    expect(blog.getByText('일시 중지하는 중')).toBeTruthy();
    expect(blog.getByText('저작권 신고가 들어왔습니다')).toBeTruthy();
    expect(blog.getByRole('button', { name: 'blog 재개' })).toBeTruthy();
  });

  test('서버가 이유를 거절하면 입력칸에 알리고 대화상자를 닫지 않는다', async () => {
    server.fail(`POST /api/admin/apps/${server.adminApps[0]?.id}/takedown`, 400, 'invalid_reason');
    open('/admin/apps');
    fireEvent.click(await button('blog 일시 중지'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByRole('textbox', { name: /이유/ }), {
      target: { value: '너무 긴 이유' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '일시 중지' }));
    await within(dialog).findByText('이유를 512자 이내로 입력해 주세요.');
    expect(screen.getByRole('dialog')).toBeTruthy();
  });

  test('닫고 다시 열면 적던 이유는 지워져 있다', async () => {
    open('/admin/apps');
    fireEvent.click(await button('blog 일시 중지'));
    let dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByRole('textbox', { name: /이유/ }), {
      target: { value: '적다 만 이유' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '취소' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    fireEvent.click(await button('blog 일시 중지'));
    dialog = await screen.findByRole('dialog');
    expect(
      (within(dialog).getByRole('textbox', { name: /이유/ }) as HTMLTextAreaElement).value,
    ).toBe('');
  });

  test('재개는 한 번 더 확인한 뒤에 보낸다', async () => {
    open('/admin/apps');
    fireEvent.click(await button('shop 재개'));
    let dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '취소' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(server.adminApps[1]?.state).toBe('down');

    fireEvent.click(await button('shop 재개'));
    dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '재개' }));
    await screen.findAllByText('shop 앱을 재개했습니다.');
    expect(server.bodies.get(`POST /api/admin/apps/${server.adminApps[1]?.id}/restore`)).toEqual({
      version: 4,
    });
    const shop = await row('shop');
    expect(shop.getByText('재개하는 중')).toBeTruthy();
    expect(shop.queryByText('서비스 중')).toBeNull();
  });

  test('재개 창을 연 사이 목록이 바뀌면 연 순간의 버전으로 보내 다른 관리자의 변경을 덮지 않는다', async () => {
    refetchOnWindowReturn();
    const blog = adminApp('blog', 'minji-kim', { state: 'down', version: 3 });
    server.adminApps = [blog];
    open('/admin/apps');
    fireEvent.click(await button('blog 재개'));
    const dialog = await screen.findByRole('alertdialog');
    // 그사이 다른 관리자가 재개했다가 새 이유로 다시 일시 중지했다.
    blog.version = 5;
    blog.takedown = { reason: '다른 신고', at: '2026-12-20T02:00:00Z', by_login: 'other-admin' };
    comeBack();
    // 새 목록이 화면에 반영된 뒤에 누른다.
    await screen.findByText('다른 신고');
    fireEvent.click(within(dialog).getByRole('button', { name: '재개' }));
    await waitFor(() =>
      expect(server.bodies.get(`POST /api/admin/apps/${blog.id}/restore`)).toEqual({ version: 3 }),
    );
  });

  test.each([
    [409, 'app_changed'],
    [409, 'app_deleting'],
    [404, 'app_not_found'],
  ])(
    '일시 중지가 %i %s로 거절되면 이미 바뀌었다고 알리고 목록을 다시 읽는다',
    async (status, code) => {
      server.fail(`POST /api/admin/apps/${server.adminApps[0]?.id}/takedown`, status, code);
      open('/admin/apps');
      fireEvent.click(await button('blog 일시 중지'));
      const dialog = await screen.findByRole('dialog');
      fireEvent.change(within(dialog).getByRole('textbox', { name: /이유/ }), {
        target: { value: '사유' },
      });
      // 목록을 다시 읽어야만 보인다.
      server.adminApps.push(adminApp('cafe', 'jun-park'));
      fireEvent.click(within(dialog).getByRole('button', { name: '일시 중지' }));
      expect((await screen.findAllByText('blog 앱이 이미 변경되었습니다.')).length).toBeGreaterThan(
        0,
      );
      await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
      await row('cafe');
    },
  );

  test('거절된 뒤 목록을 다시 읽지 못하면 목록을 새로고침했다고 알리지 않는다', async () => {
    server.fail(`POST /api/admin/apps/${server.adminApps[0]?.id}/takedown`, 409, 'app_changed');
    open('/admin/apps');
    fireEvent.click(await button('blog 일시 중지'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByRole('textbox', { name: /이유/ }), {
      target: { value: '사유' },
    });
    server.fail('GET /api/admin/apps', 500);
    fireEvent.click(within(dialog).getByRole('button', { name: '일시 중지' }));
    expect((await screen.findAllByText('blog 앱이 이미 변경되었습니다.')).length).toBeGreaterThan(
      0,
    );
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    expect(screen.queryByText(/새로고침했습니다/)).toBeNull();
  });

  test('일시 중지가 접수된 뒤 목록을 읽지 못해도 바뀐 상태를 보인다', async () => {
    open('/admin/apps');
    fireEvent.click(await button('blog 일시 중지'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByRole('textbox', { name: /이유/ }), {
      target: { value: '신고 접수' },
    });
    server.fail('GET /api/admin/apps', 500);
    fireEvent.click(within(dialog).getByRole('button', { name: '일시 중지' }));
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    const blog = await row('blog');
    expect(blog.getByText('일시 중지하는 중')).toBeTruthy();
    expect(blog.getByText('신고 접수')).toBeTruthy();
  });

  test('재개가 접수된 뒤 목록을 읽지 못해도 바뀐 상태를 보인다', async () => {
    open('/admin/apps');
    fireEvent.click(await button('shop 재개'));
    const dialog = await screen.findByRole('alertdialog');
    server.fail('GET /api/admin/apps', 500);
    fireEvent.click(within(dialog).getByRole('button', { name: '재개' }));
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    const shop = await row('shop');
    expect(shop.getByText('재개하는 중')).toBeTruthy();
    expect(shop.queryByText('스팸 사이트로 신고됨')).toBeNull();
  });

  test('그 밖의 오류는 다시 시도하라고 알린다', async () => {
    server.fail(`POST /api/admin/apps/${server.adminApps[1]?.id}/restore`, 500);
    open('/admin/apps');
    fireEvent.click(await button('shop 재개'));
    fireEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', { name: '재개' }),
    );
    expect(
      (await screen.findAllByText('shop 앱을 재개하지 못했습니다. 다시 시도해 주세요.')).length,
    ).toBeGreaterThan(0);
  });

  test('일시 중지하는 앱은 재개할 수 있고, 삭제 중인 앱에는 누를 버튼이 없다', async () => {
    server.adminApps = [
      adminApp('blog', 'minji-kim', { state: 'taking_down' }),
      adminApp('shop', 'jun-park', { state: 'deleting' }),
      adminApp('cafe', 'jun-park', { state: 'restoring' }),
    ];
    open('/admin/apps');
    const blog = await row('blog');
    expect(blog.getByText('일시 중지하는 중')).toBeTruthy();
    expect(blog.getByRole('button', { name: 'blog 재개' })).toBeTruthy();
    const shop = await row('shop');
    expect(shop.getByText('삭제 중')).toBeTruthy();
    expect(shop.queryByRole('button')).toBeNull();
    const cafe = await row('cafe');
    expect(cafe.getByText('재개하는 중')).toBeTruthy();
    expect(cafe.getByRole('button', { name: 'cafe 일시 중지' })).toBeTruthy();
  });

  test.each([
    ['taking_down', 'down', false, '일시 중지됨'],
    ['restoring', 'active', true, '서비스 중'],
  ] as const)(
    '%s인 앱이 있는 동안만 5초마다 다시 읽고, %s가 되면 결과를 보인다',
    async (state, done, serving, label) => {
      vi.useFakeTimers();
      const blog = adminApp('blog', 'minji-kim', { state, serving: false });
      server.adminApps = [blog];
      open('/admin/apps');
      await row('blog');
      const reads = () =>
        server.requests.filter((each) => each.startsWith('GET /api/admin/apps')).length;
      expect(reads()).toBe(1);
      blog.state = done;
      blog.serving = serving;
      await act(() => vi.advanceTimersByTimeAsync(5_000));
      expect((await row('blog')).getByText(label)).toBeTruthy();
      expect(reads()).toBe(2);
      await act(() => vi.advanceTimersByTimeAsync(20_000));
      expect(reads()).toBe(2);
    },
  );

  test('한 페이지를 넘으면 쪽 번호가 보이고 둘째 페이지를 읽는다', async () => {
    server.adminApps = Array.from({ length: 12 }, (_, i) => adminApp(`app-${i}`, 'minji-kim'));
    open('/admin/apps');
    await row('app-0');
    expect(screen.queryByText('app-10')).toBeNull();
    fireEvent.click(await button('2 페이지로 이동'));
    await screen.findByText('app-10');
    expect(server.queries('GET /api/admin/apps').at(-1)).toMatchObject({ page: '2' });
  });

  test('목록을 불러오지 못하면 다시 시도할 수 있다', async () => {
    server.fail('GET /api/admin/apps', 500);
    open('/admin/apps');
    await screen.findByText('앱 목록을 불러오지 못했습니다');
    server.override.clear();
    await click('다시 시도');
    await row('blog');
  });
});

describe('내 앱의 일시 중지와 삭제', () => {
  const card = async (name: string) => within(await screen.findByRole('article', { name }));
  const openMenu = async (name: string) => {
    fireEvent.click(await button(`${name} 메뉴`));
    fireEvent.click(await screen.findByRole('menuitem', { name: '앱 삭제' }));
    return screen.findByRole('dialog', { name: `${name} 앱을 삭제할까요?` });
  };

  beforeEach(() => {
    server.me = me('approved');
    server.apps = [app('my-app', 'haneul-dev/my-app'), app('blog', 'haneul-dev/blog')];
  });

  test('일시 중지된 앱은 서비스 중으로 보이지 않고, 이유와 삭제 안내를 보이며, 삭제 메뉴가 없다', async () => {
    server.apps[0] = app('my-app', 'haneul-dev/my-app', 'main', {
      state: 'down',
      serving: false,
      takedown: { reason: '약관 위반\n신고 3건', at: '2026-12-19T01:00:00Z' },
    });
    open();
    const down = await card('my-app');
    expect(down.getByText('일시 중지됨')).toBeTruthy();
    expect(down.queryByText('서비스 중')).toBeNull();
    expect(down.getByText('관리자가 일시 중지했습니다')).toBeTruthy();
    expect(down.getByText(/약관 위반/).textContent).toBe('약관 위반\n신고 3건');
    expect(down.getByText('관리자가 재개해야 삭제할 수 있습니다.')).toBeTruthy();
    expect(down.queryByRole('button', { name: 'my-app 메뉴' })).toBeNull();

    const other = await card('blog');
    expect(other.queryByText('관리자가 재개해야 삭제할 수 있습니다.')).toBeNull();
    expect(other.getByRole('button', { name: 'blog 메뉴' })).toBeTruthy();
  });

  test('일시 중지된 앱은 접근도 끊겼어도 일시 중지만 알린다', async () => {
    server.apps[0] = app('my-app', 'haneul-dev/my-app', 'main', {
      state: 'down',
      serving: false,
      takedown: { reason: '약관 위반', at: '2026-12-19T01:00:00Z' },
      access: {
        lost: true,
        reason: 'installation_suspended',
        reconnect_url: 'https://github.com/settings/installations/7',
      },
    });
    open();
    const down = await card('my-app');
    expect(down.getByText('관리자가 일시 중지했습니다')).toBeTruthy();
    expect(down.queryByText(/저장소 연결이 끊/)).toBeNull();
    expect(down.queryByRole('link', { name: '다시 연결' })).toBeNull();
  });

  test.each([
    ['taking_down', '일시 중지하는 중', false],
    ['restoring', '재개하는 중', true],
    ['deleting', '삭제 중', false],
  ] as const)('%s 상태를 %s로 보이고, 삭제 메뉴는 있는지: %s', async (state, label, hasMenu) => {
    server.apps[0] = app('my-app', 'haneul-dev/my-app', 'main', {
      state,
      takedown:
        state === 'taking_down' ? { reason: '신고 접수', at: '2026-12-19T01:00:00Z' } : null,
    });
    open();
    const mine = await card('my-app');
    expect(mine.getByText(label)).toBeTruthy();
    expect(mine.queryByRole('button', { name: 'my-app 메뉴' }) !== null).toBe(hasMenu);
  });

  test('앱 이름을 그대로 입력하기 전에는 삭제 버튼이 꺼져 있고 보내지 않는다', async () => {
    open();
    const dialog = await openMenu('my-app');
    expect(
      within(dialog).getByText('삭제하면 앱에 더 이상 접속할 수 없고, 되돌릴 수 없습니다.'),
    ).toBeTruthy();
    const input = within(dialog).getByLabelText('삭제하려면 앱 이름을 입력해 주세요.');
    const remove = within(dialog).getByRole('button', { name: '삭제' });
    expect(isOff(remove)).toBe(true);
    for (const wrong of ['my-ap', 'My-App', 'my-app ', 'blog']) {
      fireEvent.change(input, { target: { value: wrong } });
      expect(isOff(remove)).toBe(true);
      // 꺼진 버튼을 누르는 것과, 입력칸에서 Enter를 누르는 것과 같은 양식 제출.
      fireEvent.click(remove);
      fireEvent.submit(input.closest('form') as HTMLFormElement);
    }
    await act(async () => {});
    expect(server.requests.some((each) => each.startsWith('DELETE'))).toBe(false);
    expect(screen.getByRole('dialog')).toBe(dialog);
    fireEvent.change(input, { target: { value: 'my-app' } });
    expect(isOff(remove)).toBe(false);
  });

  test('삭제창을 연 사이 같은 이름의 앱이 새로 만들어지면 창이 닫히고 새 앱을 지우지 않는다', async () => {
    refetchOnWindowReturn();
    open();
    const dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    const old = server.apps[0]?.id ?? 0;
    server.apps[0] = app('my-app', 'haneul-dev/my-app', 'main', { id: old + 100 });
    comeBack();
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(server.requests.some((each) => each.startsWith('DELETE'))).toBe(false);
  });

  test('삭제하면 이름과 ID로 요청하고 삭제 중으로 바뀐다', async () => {
    open();
    const dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    const id = server.apps[0]?.id;
    expect(server.requests).toContain(`DELETE /api/apps/my-app?id=${id}`);
    const mine = await card('my-app');
    await mine.findByText('삭제 중');
    expect(mine.queryByRole('button', { name: 'my-app 메뉴' })).toBeNull();
    expect((await card('blog')).getByText('서비스 중')).toBeTruthy();
  });

  test('삭제가 접수된 뒤 목록을 읽지 못해도 삭제 중으로 보이고 삭제 메뉴는 없다', async () => {
    open();
    const dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    server.fail('GET /api/apps', 500);
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    const mine = await card('my-app');
    expect(mine.getByText('삭제 중')).toBeTruthy();
    expect(mine.queryByRole('button', { name: 'my-app 메뉴' })).toBeNull();
    expect((await card('blog')).getByText('서비스 중')).toBeTruthy();
  });

  test('삭제 요청이 거절된 뒤 목록을 읽지 못하면 목록을 새로고침했다고 알리지 않는다', async () => {
    open();
    const dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    server.fail('DELETE /api/apps/my-app', 409, 'app_taken_down');
    server.fail('GET /api/apps', 500);
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await screen.findAllByText('관리자가 앱을 일시 중지해 삭제할 수 없습니다.');
    await screen.findByText('앱 목록을 새로 불러오지 못했습니다');
    expect(screen.queryByText(/새로고침했습니다/)).toBeNull();
  });

  test('삭제가 접수되면 사라지는 메뉴 대신 화면 제목으로 초점을 옮긴다', async () => {
    open();
    const dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await (await card('my-app')).findByText('삭제 중');
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    const title = await heading('앱');
    await waitFor(() => expect(document.activeElement).toBe(title));
    await screen.findAllByText('my-app 앱을 삭제하고 있습니다.');
  });

  test('닫고 다시 열면 입력했던 이름은 지워져 있다', async () => {
    open();
    let dialog = await openMenu('my-app');
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '취소' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    dialog = await openMenu('my-app');
    expect((within(dialog).getByLabelText(/삭제하려면 앱 이름/) as HTMLInputElement).value).toBe(
      '',
    );
  });

  test.each([
    [409, 'app_taken_down', '관리자가 앱을 일시 중지해 삭제할 수 없습니다.'],
    [404, 'app_not_found', '앱을 찾을 수 없습니다.'],
    [500, 'test', 'my-app 앱을 삭제하지 못했습니다. 다시 시도해 주세요.'],
  ])('삭제가 %i %s로 실패하면 알리고 목록을 다시 읽는다', async (status, code, message) => {
    open();
    const dialog = await openMenu('my-app');
    server.fail(`DELETE /api/apps/my-app`, status, code);
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    // 목록을 다시 읽어야만 보인다.
    server.apps.push(app('cafe', 'haneul-dev/cafe'));
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    expect((await screen.findAllByText(message)).length).toBeGreaterThan(0);
    await card('cafe');
  });

  test('앱 수와 상한은 상한에 드는 앱 수를 따른다', async () => {
    // 삭제 중이어도 주소가 응답하는 앱은 목록에 없어도 센다.
    server.override.set('GET /api/apps', () => ({
      status: 200,
      body: { apps: [server.apps[0]], limit: 3, count: 3, ...server.context() },
    }));
    open();
    await screen.findByText('앱은 3개까지 만들 수 있습니다.');
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
  });

  test.each([
    ['taking_down', '일시 중지하는 중', { state: 'down' }, '일시 중지됨'],
    ['restoring', '재개하는 중', { state: 'active', serving: true }, '서비스 중'],
    ['deleting', '삭제 중', null, null],
  ] as const)(
    '%s인 앱이 있는 동안만 5초마다 다시 읽고, 끝난 결과를 보인다',
    async (state, label, done, doneLabel) => {
      vi.useFakeTimers();
      const mine = app('my-app', 'haneul-dev/my-app', 'main', { state, serving: false });
      server.apps = [mine];
      open();
      await (await card('my-app')).findByText(label);
      const reads = () => server.requests.filter((each) => each === 'GET /api/apps').length;
      expect(reads()).toBe(1);
      // 삭제가 끝난 앱은 목록에서 빠진다.
      server.apps = done ? [{ ...mine, ...done }] : [];
      await act(() => vi.advanceTimersByTimeAsync(5_000));
      if (doneLabel) await (await card('my-app')).findByText(doneLabel);
      else await waitFor(() => expect(screen.queryByRole('article')).toBeNull());
      expect(reads()).toBe(2);
      await act(() => vi.advanceTimersByTimeAsync(20_000));
      expect(reads()).toBe(2);
    },
  );
});

describe('승인이 취소된 사용자의 앱', () => {
  const card = async (name: string) => within(await screen.findByRole('article', { name }));

  beforeEach(() => {
    server.me = me('revoked');
    server.apps = [
      app('my-app', 'haneul-dev/my-app'),
      app('blog', 'haneul-dev/blog', 'main', {
        state: 'down',
        serving: false,
        takedown: { reason: '신고 접수', at: '2026-12-19T01:00:00Z' },
      }),
    ];
  });

  test('앱 목록과 일시 중지 이유를 보이고, 앱을 만드는 버튼은 없다', async () => {
    open();
    await heading('앱');
    expect((await card('my-app')).getByText('서비스 중')).toBeTruthy();
    const blog = await card('blog');
    expect(blog.getByText('신고 접수')).toBeTruthy();
    expect(screen.getByText('승인이 취소되어 새 앱을 만들거나 배포할 수 없습니다')).toBeTruthy();
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
    expect(screen.queryByRole('button', { name: '저장소 가져오기' })).toBeNull();
    expect(tabs()).toEqual([
      ['Apps', '/'],
      ['Deployments', '/deployments'],
    ]);
  });

  test('일시 중지하지 않은 앱은 삭제할 수 있고, 일시 중지된 앱은 삭제할 수 없다', async () => {
    open();
    fireEvent.click(await button('my-app 메뉴'));
    fireEvent.click(await screen.findByRole('menuitem', { name: '앱 삭제' }));
    const dialog = await screen.findByRole('dialog', { name: 'my-app 앱을 삭제할까요?' });
    fireEvent.change(within(dialog).getByLabelText(/삭제하려면 앱 이름/), {
      target: { value: 'my-app' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await (await card('my-app')).findByText('삭제 중');
    const blog = await card('blog');
    expect(blog.getByText('관리자가 재개해야 삭제할 수 있습니다.')).toBeTruthy();
    expect(blog.queryByRole('button', { name: 'blog 메뉴' })).toBeNull();
  });

  test('앱이 없으면 없다고만 알리고 시작 안내와 예시는 보이지 않는다', async () => {
    server.apps = [];
    open();
    await screen.findByText('앱이 없습니다.');
    expect(screen.queryByRole('figure')).toBeNull();
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
  });

  test('앱을 만들거나 GitHub 목록을 읽는 요청은 보내지 않는다', async () => {
    open('/apps/new');
    await heading('앱');
    expect(server.requests.some((each) => each.includes('/api/github/'))).toBe(false);
    expect(server.requests.some((each) => each.startsWith('POST /api/apps'))).toBe(false);
  });
});

/** 화면에 보이는 시각 표기. */
const shownTime = (iso: string) =>
  new Date(iso).toLocaleString('ko-KR', {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  });
/** 화면에 보이는 날짜 표기. */
const shownDay = (iso: string) =>
  new Date(iso).toLocaleString('ko-KR', { month: 'short', day: 'numeric' });
/** 화면에 보이는 초기화 시각 표기. 24시간제다. */
const shownResetTime = (iso: string) =>
  new Date(iso).toLocaleString('ko-KR', {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  });
/** 시계를 직접 흘려 보낸다. */
/** 시험 배포가 끝난 시각. */
const NOW_AT = '2026-12-18T06:21:00Z';
const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const section = async (name: string) => within(await screen.findByRole('region', { name }));
const recentSection = () => section('최근 배포');
const recentRows = async () =>
  (await recentSection())
    .queryAllByRole('link', { name: /^(?!배포 이력 전체 보기)/ })
    .filter((each) => each.closest('li'));
/** "최근 배포"의 첫 줄인 마지막 배포. */
const lastRow = async () => {
  const [last] = await recentRows();
  return within(last as HTMLElement);
};
/** "최근 배포" 위에 따로 보이는 서비스 중인 버전. */
const servingLine = async () =>
  within((await screen.findByText('서비스 중인 버전')).parentElement as HTMLElement);
const latestButton = () => screen.queryByRole('button', { name: '최신 커밋 배포' });
const redeployMenu = () => screen.queryByRole('button', { name: '최근 배포 메뉴' });
const clickRedeploy = async () => {
  await click('최근 배포 메뉴');
  fireEvent.click(await screen.findByRole('menuitem', { name: '다시 배포' }));
};
const exhaust = () => {
  server.usage = { used_minutes: 200, limit_minutes: 200, reset_at: RESET_AT };
};
const failed = (code: string, detail?: object) =>
  deployment({ status: 'failed', reason: { code, detail } });
/** `my-app` 하나를 두고 그 앱 화면을 연다. */
const openApp = (more: Parameters<typeof app>[3] = {}) => {
  const target = app('my-app', 'haneul-dev/my-app', 'main', more);
  server.apps = [target];
  open('/app/my-app');
  return target;
};

/** 상세 화면이 다 읽혔는지. 배포의 시각이 보이면 안다. */
const shownDetail = () => screen.findByText(/^(시작|요청) 시각$/, { selector: 'dt' });
/** 제목 줄에 보이는 배포의 상태. 단계의 상태와 말이 같을 수 있다. */
const titleLine = () =>
  within(screen.getByRole('heading', { level: 1 }).parentElement as HTMLElement);
/** 화면 본문. 앞 시험의 알림이 남긴 스크린 리더용 안내는 본문 밖에 있다. */
const page = () => within(screen.getByRole('main'));
/** `my-app`의 마지막 배포의 상세 화면을 연다. */
const openDetail = async (more: Parameters<typeof app>[3] = {}) => {
  const target = app('my-app', 'haneul-dev/my-app', 'main', more);
  server.apps = [target];
  const router = open(`/deployments/${target.last_deployment?.id}`);
  await shownDetail();
  return { target, router };
};

describe('앱 화면', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  test('목록에서 앱 이름을 누르면 그 앱의 화면이 열린다', async () => {
    server.apps = [app('my-app', 'haneul-dev/my-app')];
    const router = open();
    fireEvent.click(await screen.findByRole('link', { name: 'my-app' }));
    await heading('my-app');
    expect(router.state.location.pathname).toBe('/app/my-app');
    await recentSection();
    expect(screen.getByRole('link', { name: 'Apps' }).ariaCurrent).toBe('true');
    expect(screen.getByRole('link', { name: /^my-app\.apps\.example/ })).toBeTruthy();
    expect(screen.getByRole('link', { name: /^haneul-dev\/my-app/ })).toBeTruthy();
    expect(screen.getByText('main')).toBeTruthy();
  });

  test('이름이 new인 앱도 주소로 바로 열린다', async () => {
    server.apps = [app('new', 'haneul-dev/new')];
    open('/app/new');
    await heading('new');
    await recentSection();
    expect(screen.queryByText('저장소 가져오기')).toBeNull();
  });

  test('없는 앱이나 남의 앱은 없는 앱이라고 알리고, 목록으로 갈 수 있다', async () => {
    const router = open('/app/someone-else');
    await screen.findByText('앱을 찾을 수 없습니다');
    expect(screen.queryByRole('region')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: '앱 목록으로' }));
    await heading('앱');
    expect(router.state.location.pathname).toBe('/');
  });

  test.each([
    [null, '/login'],
    ['pending', '/'],
  ] as const)('로그인 상태가 %s이면 %s로 보낸다', async (state, path) => {
    server.me = state && me(state);
    const router = open('/app/my-app');
    await waitFor(() => expect(router.state.location.pathname).toBe(path));
  });

  test('앱을 읽는 동안 연 계정 메뉴는 앱을 받은 뒤에도 열려 있고 초점도 그대로다', async () => {
    const target = app('my-app', 'haneul-dev/my-app');
    server.apps = [target];
    let reply = () => {};
    server.override.set(
      'GET /api/apps/my-app',
      () =>
        new Promise((resolve) => {
          reply = () => resolve({ status: 200, body: { ...target, deploy_latest_enabled: true } });
        }),
    );
    open('/app/my-app');
    await click('계정 메뉴');
    const logout = await screen.findByRole('menuitem', { name: '로그아웃' });
    logout.focus();
    reply();
    await recentSection();
    expect(screen.getByRole('menuitem', { name: '로그아웃' })).toBe(logout);
    expect(document.activeElement).toBe(logout);
  });

  test('서비스 중인 배포가 최근 배포에 없으면 그 버전의 커밋 링크와 메시지 첫 줄을 따로 보인다', async () => {
    openApp({
      serving_version: {
        commit_sha: 'abcdef1234567',
        commit_message: '로그인 오류 수정\n\n자세한 설명',
      },
    });
    const serving = await servingLine();
    expect(serving.getByRole('link', { name: /^abcdef1/ }).getAttribute('href')).toBe(
      'https://github.com/haneul-dev/my-app/commit/abcdef1234567',
    );
    expect(serving.getByText('로그인 오류 수정')).toBeTruthy();
    expect(serving.queryByText(/자세한 설명/)).toBeNull();
    expect((await recentSection()).queryByText('서비스 중')).toBeNull();
  });

  test.each([
    ['72자는 그대로', '가'.repeat(72), '가'.repeat(72)],
    ['73자는 72자에서 자르고 …', '가'.repeat(73), `${'가'.repeat(72)}…`],
  ])('커밋 메시지 첫 줄이 %s 보인다', async (_, message, shown) => {
    openApp({ serving_version: { commit_sha: 'abcdef1234', commit_message: message } });
    expect((await servingLine()).getByText(shown)).toBeTruthy();
  });

  test('메시지가 없는 기록은 SHA와 링크만 보인다', async () => {
    openApp({ serving_version: { commit_sha: 'abcdef1234', commit_message: '' } });
    const link = (await servingLine()).getByRole('link', { name: /^abcdef1/ });
    expect(link.parentElement?.textContent).toMatch(/^abcdef1\(새 탭에서 열림\)$|^abcdef1$/);
  });

  describe('최근 배포', () => {
    /** 오래된 순서로 준 배포를 남기고 앱 화면을 연다. 마지막 것이 앱의 마지막 배포다. */
    const openRecent = (
      made: ReturnType<typeof deployment>[],
      serving: ReturnType<typeof deployment> | null,
      more: Parameters<typeof app>[3] = {},
    ) => {
      const target = app('my-app', 'haneul-dev/my-app', 'main', {
        last_deployment: made.at(-1) ?? null,
        serving: serving !== null,
        service_state: serving ? 'serving' : 'none',
        serving_version: serving && {
          commit_sha: serving.commit_sha,
          commit_message: serving.commit_message,
        },
        ...more,
      });
      server.apps = [target];
      server.record(target, ...made.slice(0, -1));
      if (serving) server.serving.add(serving.id);
      open('/app/my-app');
      return target;
    };
    const version = (n: number, more: Parameters<typeof deployment>[0] = {}) =>
      deployment({ commit_sha: `${n}`.repeat(10), commit_message: `변경 ${n}`, ...more });
    /** 줄마다 배포의 커밋 메시지와 "서비스 중" 표시. */
    const shown = async () =>
      (await recentRows()).map((each) => [
        within(each).getByText(/^변경 \d$/).textContent,
        within(each).queryByText('서비스 중') !== null,
      ]);
    const recentReads = () =>
      server.queries('GET /api/deployments').filter((query) => query.limit !== undefined);

    test('최신순으로 다섯 건만 읽어 보이고, 지금 서비스 중인 것에만 표시한다', async () => {
      const made = [1, 2, 3, 4, 5, 6].map((n) => version(n));
      const target = openRecent(made, made[5] ?? null);
      await waitFor(async () =>
        expect(await shown()).toEqual([
          ['변경 6', true],
          ['변경 5', false],
          ['변경 4', false],
          ['변경 3', false],
          ['변경 2', false],
        ]),
      );
      expect(screen.queryByText('서비스 중인 버전')).toBeNull();
      expect(server.queries('GET /api/deployments')).toEqual([
        { app: String(target.id), limit: '5' },
      ]);
    });

    test.each(['failed', 'running'] as const)(
      '마지막 배포가 %s여도 서비스 중 표시는 전환 전 배포에 있다',
      async (state) => {
        const before = version(1);
        openRecent([before, version(2, { status: state })], before);
        await waitFor(async () =>
          expect(await shown()).toEqual([
            ['변경 2', false],
            ['변경 1', true],
          ]),
        );
        expect(screen.queryByText('서비스 중인 버전')).toBeNull();
      },
    );

    test('롤백했으면 같은 커밋의 예전 배포가 아니라 롤백한 배포에 표시한다', async () => {
      const before = [version(1), version(2)];
      const back = version(1, { trigger: 'rollback' });
      openRecent([...before, back], back);
      await waitFor(async () =>
        expect(await shown()).toEqual([
          ['변경 1', true],
          ['변경 2', false],
          ['변경 1', false],
        ]),
      );
    });

    test('서비스 중인 배포가 다섯 건보다 오래됐으면 따로 알린다', async () => {
      const made = [1, 2, 3, 4, 5, 6].map((n) =>
        version(n, n === 1 ? {} : { status: 'failed', reason: { code: 'build_failed' } }),
      );
      openRecent(made, made[0] ?? null);
      expect((await servingLine()).getByRole('link', { name: /^1111111/ })).toBeTruthy();
      expect((await shown()).some(([, isServing]) => isServing)).toBe(false);
      // 이유는 마지막 배포에만 보인다.
      expect(screen.getAllByText('빌드에 실패했습니다')).toHaveLength(1);
    });

    test('첫 배포 중이면 서비스 중이라고 하지 않는다', async () => {
      openRecent([version(1, { trigger: 'app_create', status: 'running' })], null);
      expect((await lastRow()).getByText('첫 배포')).toBeTruthy();
      await waitFor(() => expect(recentReads()).toHaveLength(1));
      expect(await shown()).toEqual([['변경 1', false]]);
      expect(screen.queryByText(/^서비스 중/)).toBeNull();
      expect(screen.getByText('서비스 전')).toBeTruthy();
    });

    test.each([
      ['일시 중지됐으면', 'down', '일시 중지됨'],
      ['일시 중지하는 중이면', 'taking_down', '일시 중지하는 중'],
      ['재개하는 중이면', 'restoring', '재개하는 중'],
      ['삭제 중이면', 'deleting', '삭제 중'],
    ] as const)('%s 이력에 서비스 중인 배포가 있어도 상태만 보인다', async (_, state, label) => {
      const before = version(1);
      openRecent([before, version(2, { status: 'failed' })], before, { state });
      await waitFor(async () => expect(await recentRows()).toHaveLength(2));
      expect(screen.getByText(label)).toBeTruthy();
      expect(screen.queryByText(/^서비스 중/)).toBeNull();
    });

    test('서비스 상태를 확인하는 중이면 기록상 커밋과 함께 알리고 서비스 중이라고 하지 않는다', async () => {
      const before = version(1);
      openRecent([before], before, { serving: false, service_state: 'checking' });
      const line = await screen.findByText('서비스 상태를 확인하는 중');
      expect(
        within(line.parentElement as HTMLElement).getByRole('link', { name: /^1111111/ }),
      ).toBeTruthy();
      expect(screen.queryByText(/^서비스 중/)).toBeNull();
    });

    test('이력이 앱 정보보다 늦으면 마지막 배포를 먼저 보이고, 지난 버전에 표시를 남기지 않는다', async () => {
      const [before, after] = [version(1), version(2)];
      const target = openRecent([before], before);
      await waitFor(async () => expect(await shown()).toEqual([['변경 1', true]]));
      cleanup();
      const late = await (await fetch(`/api/deployments?app=${target.id}&limit=5`)).json();
      server.override.set('GET /api/deployments', () => ({ status: 200, body: late }));
      target.last_deployment = after;
      target.serving_version = { commit_sha: after.commit_sha, commit_message: '변경 2' };
      open('/app/my-app');
      expect((await servingLine()).getByRole('link', { name: /^2222222/ })).toBeTruthy();
      expect(await shown()).toEqual([
        ['변경 2', false],
        ['변경 1', false],
      ]);
    });

    test('이력에 더 새 배포가 있으면 다시 배포를 고를 수 없고, 앱 정보도 따라오면 고를 수 있다', async () => {
      vi.useFakeTimers();
      const [before, after] = [version(1), version(2)];
      const target = openRecent([before], before);
      await button('최근 배포 메뉴');
      server.record(target, after);
      await advance(10_000);
      expect(await shown()).toEqual([
        ['변경 2', false],
        ['변경 1', true],
      ]);
      expect(redeployMenu()).toBeNull();

      server.history = [{ app: target, deployment: before }];
      target.last_deployment = after;
      await advance(10_000);
      await clickRedeploy();
      await screen.findByText('배포를 요청했습니다.');
      expect(server.requests).toContain(
        `POST /api/apps/my-app/deployments/${after.id}/redeploy?id=${target.id}`,
      );
    });

    test('배포가 끝났는데 이력만 읽지 못하면 앱 정보의 결과를 보인다', async () => {
      vi.useFakeTimers();
      const last = version(1, { status: 'running', finished_at: null });
      openRecent([last], null);
      await waitFor(() => expect(recentReads()).toHaveLength(1));
      expect((await lastRow()).getByText(/경과$/)).toBeTruthy();
      server.fail('GET /api/deployments', 500);
      Object.assign(last, { status: 'failed', reason: { code: 'build_failed' } });
      await advance(10_000);
      expect((await lastRow()).getByText('실패')).toBeTruthy();
      expect((await lastRow()).getByText('빌드에 실패했습니다')).toBeTruthy();
      expect((await lastRow()).queryByText(/경과$/)).toBeNull();
    });

    test('새 배포에 밀려 서비스 중인 배포가 다섯 줄 밖으로 나가면 따로 알린다', async () => {
      vi.useFakeTimers();
      const made = [1, 2, 3, 4, 5].map((n) => version(n, n === 1 ? {} : { status: 'failed' }));
      const target = openRecent(made, made[0] ?? null);
      expect(await screen.findByText('서비스 중', { selector: 'li *' })).toBeTruthy();
      expect((await shown()).at(-1)).toEqual(['변경 1', true]);
      const late = await (await fetch(`/api/deployments?app=${target.id}&limit=5`)).json();
      server.override.set('GET /api/deployments', () => ({ status: 200, body: late }));
      target.last_deployment = version(6, { status: 'failed' });
      await advance(10_000);
      expect(await shown()).toEqual([6, 5, 4, 3, 2].map((n) => [`변경 ${n}`, false]));
      expect((await servingLine()).getByRole('link', { name: /^1111111/ })).toBeTruthy();
    });

    test('이력을 읽지 못해도 마지막 배포와 서비스 중인 버전은 보이고, 지난 배포가 없다고 하지 않는다', async () => {
      const before = version(1);
      server.fail('GET /api/deployments', 500);
      openRecent([before, version(2, { status: 'failed' })], before);
      await screen.findByText(/^이전 배포를 불러오지 못했습니다/);
      expect(await shown()).toEqual([['변경 2', false]]);
      expect((await servingLine()).getByRole('link', { name: /^1111111/ })).toBeTruthy();
    });

    test('이력을 읽지 못한 뒤 다시 읽는 동안에도 알림과 서비스 중인 버전이 그대로 보인다', async () => {
      vi.useFakeTimers();
      const before = version(1);
      server.fail('GET /api/deployments', 500);
      openRecent([before, version(2, { status: 'failed' })], before);
      await screen.findByText(/^이전 배포를 불러오지 못했습니다/);
      const reads = recentReads().length;
      server.override.set('GET /api/deployments', () => new Promise(() => {}));
      await advance(30_000);
      expect(recentReads().length).toBeGreaterThan(reads);
      expect(screen.getByText(/^이전 배포를 불러오지 못했습니다/)).toBeTruthy();
      expect(await shown()).toEqual([['변경 2', false]]);
      expect((await servingLine()).getByRole('link', { name: /^1111111/ })).toBeTruthy();
    });

    test('화면을 보고 있을 때만 다시 읽는다', async () => {
      vi.useFakeTimers();
      openRecent([version(1)], null);
      await waitFor(() => expect(recentReads()).toHaveLength(1));
      await advance(5_000);
      expect(recentReads()).toHaveLength(2);
      const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
      await advance(60_000);
      expect(recentReads()).toHaveLength(2);
      visibility.mockRestore();
      await advance(5_000);
      expect(recentReads()).toHaveLength(3);
    });
  });

  test('배포 이력 전체 보기를 누르면 이 앱으로 거른 배포 이력으로 가고, 배포한 적 없는 앱에는 없다', async () => {
    const router = open('/');
    const target = app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: deployment() });
    const fresh = app('fresh', 'haneul-dev/fresh', 'main', { last_deployment: null });
    server.apps = [target, fresh];
    await act(() => router.navigate('/app/fresh'));
    await recentSection();
    expect(screen.queryByRole('link', { name: '배포 이력 전체 보기' })).toBeNull();
    await act(() => router.navigate('/app/my-app'));
    fireEvent.click(await screen.findByRole('link', { name: '배포 이력 전체 보기' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/deployments'));
    expect(new URLSearchParams(router.state.location.search).get('app')).toBe(String(target.id));
  });

  test('마지막 배포는 결과·시작 방식·커밋·시각과 이유 요약만 보이고, 누르면 그 배포의 상세로 간다', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse('2026-12-18T05:00:00Z'));
    const router = open('/');
    const target = app('my-app', 'haneul-dev/my-app', 'main', {
      last_deployment: deployment({
        status: 'failed',
        trigger: 'rollback',
        commit_sha: 'abcdef1234',
        commit_message: '배포한 커밋',
        created_at: '2026-12-18T02:00:00Z',
        reason: { code: 'build_failed', detail: { output: 'npm ERR! missing script' } },
      }),
    });
    server.apps = [target];
    await act(() => router.navigate('/app/my-app'));
    const last = await lastRow();
    for (const each of ['실패', '배포한 커밋', 'abcdef1', '롤백', '빌드에 실패했습니다']) {
      expect(last.getByText(each)).toBeTruthy();
    }
    expect(last.getByText('3시간 전').title).toBe(shownTime('2026-12-18T02:00:00Z'));
    expect(last.queryByText(/npm ERR!|빌드 로그|푸시해 주세요/)).toBeNull();
    fireEvent.click(last.getByText('배포한 커밋'));
    await shownDetail();
    expect(router.state.location.pathname).toBe(`/deployments/${target.last_deployment?.id}`);
    await screen.findByText('npm ERR! missing script');
  });

  test('커밋이 정해지기 전이면 "커밋 정하는 중"이 보인다', async () => {
    openApp({
      last_deployment: deployment({
        status: 'queued',
        commit_sha: '',
        commit_message: '',
        started_at: null,
        finished_at: null,
        redeployable: false,
      }),
    });
    const last = await lastRow();
    expect(last.getByText('커밋 정하는 중')).toBeTruthy();
    expect(last.getByText('대기 중')).toBeTruthy();
  });

  test.each([
    ['skipped', '건너뜀'],
    ['canceled', '취소됨'],
  ] as const)('이유를 알 수 없는 %s 기록은 결과만 보인다', async (state, shown) => {
    openApp({ last_deployment: deployment({ status: state, reason: null }) });
    const last = await lastRow();
    expect(last.getByText(shown)).toBeTruthy();
    expect(last.queryByText(/Liftoff|빌드|Dockerfile/)).toBeNull();
  });

  test('화면을 연 뒤 들어온 push의 대기·진행·결과가 새로고침 없이 10초 안에 보인다', async () => {
    vi.useFakeTimers();
    const target = openApp();
    await (await recentSection()).findByText('성공');
    const push = { commit_sha: 'bbbbbbb1234', commit_message: '새 커밋' };
    const unfinished = { ...push, finished_at: null, redeployable: false };
    target.last_deployment = deployment({ ...unfinished, status: 'queued', started_at: null });
    await advance(10_000);
    expect((await lastRow()).getByText('대기 중')).toBeTruthy();
    target.last_deployment = deployment({ ...unfinished, status: 'running' });
    await advance(10_000);
    expect((await lastRow()).getByText('배포 중')).toBeTruthy();
    target.last_deployment = deployment(push);
    target.serving_version = push;
    await advance(10_000);
    expect((await lastRow()).getByText('성공')).toBeTruthy();
    expect((await servingLine()).getByRole('link', { name: /^bbbbbbb/ })).toBeTruthy();
  });

  test('진행 중인 배포가 실패하면 10초 안에 결과와 이유가 보인다', async () => {
    vi.useFakeTimers();
    const target = openApp({ last_deployment: deployment({ status: 'running' }) });
    await (await recentSection()).findByText('배포 중');
    target.last_deployment = failed('build_failed');
    await advance(10_000);
    expect((await lastRow()).getByText('실패')).toBeTruthy();
    expect((await lastRow()).getByText('빌드에 실패했습니다')).toBeTruthy();
  });

  test('다시 읽지 못하면 보던 내용을 두고 알린다', async () => {
    vi.useFakeTimers();
    openApp();
    await (await recentSection()).findByText('성공');
    server.fail('GET /api/apps/my-app', 500);
    await advance(5_000);
    await screen.findByText('앱 상태를 새로 불러오지 못했습니다');
    expect((await lastRow()).getByText('성공')).toBeTruthy();
  });

  test('사용량이 없는 응답(이전 서버)에도 목록과 앱 화면은 열린다', async () => {
    const old = app('my-app', 'haneul-dev/my-app');
    server.override.set('GET /api/apps', () => ({
      status: 200,
      body: { apps: [old], limit: 3, count: 1 },
    }));
    server.override.set('GET /api/apps/my-app', () => ({ status: 200, body: old }));
    const router = open();
    await screen.findByRole('article', { name: 'my-app' });
    expect(screen.queryByRole('region', { name: '빌드 시간' })).toBeNull();
    await act(() => router.navigate('/app/my-app'));
    await recentSection();
    expect(screen.queryByRole('region', { name: '빌드 시간' })).toBeNull();
  });

  describe('휴대폰의 앱 목록', () => {
    beforeEach(() => {
      vi.stubGlobal('matchMedia', (query: string) => ({
        matches: query === '(max-width: 767px)',
        media: query,
        addEventListener: () => {},
        removeEventListener: () => {},
      }));
      server.usage = { used_minutes: 37, limit_minutes: 300, reset_at: RESET_AT };
    });
    /** 앞의 것이 문서에서 먼저 나오는지. */
    const isInOrder = (elements: HTMLElement[]) =>
      elements.every((each, i) => {
        const next = elements[i + 1];
        return (
          !next || (each.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
        );
      });

    test('제목 옆에 빌드 시간, 그 아래에 앱 수와 초기화 날짜, 저장소 가져오기 순서로 한 번씩 보인다', async () => {
      server.apps = [app('my-app', 'haneul-dev/my-app')];
      open();
      const usage = await screen.findByRole('region', { name: '빌드 시간' });
      expect(usage.textContent).toMatch(/^빌드 시간 37 \/ 300분/);
      expect(usage.textContent).not.toContain('초기화');
      const reset = screen.getByText(`${shownDay(RESET_AT)} 초기화`);
      const order = [
        await heading('앱'),
        usage,
        screen.getByText(/개 사용 중$/),
        reset,
        screen.getByRole('link', { name: '저장소 가져오기' }),
      ];
      expect(isInOrder(order)).toBe(true);
    });

    test('목록을 읽는 동안 제목에 둔 초점이 읽은 뒤에도 남는다', async () => {
      server.apps = [app('my-app', 'haneul-dev/my-app')];
      const release = server.hold('GET /api/apps');
      open();
      const title = await heading('앱');
      title.focus();
      release();
      await screen.findByRole('region', { name: '빌드 시간' });
      expect(document.activeElement).toBe(await heading('앱'));
      expect(await heading('앱')).toBe(title);
    });
  });

  test('사용한 빌드 시간과 상한, 초기화 날짜가 앱 화면과 목록에 한 줄로 보인다', async () => {
    server.usage = { used_minutes: 37, limit_minutes: 300, reset_at: RESET_AT };
    server.apps = [app('my-app', 'haneul-dev/my-app')];
    const router = open();
    const usage = async () => {
      const shown = await screen.findByRole('region', { name: '빌드 시간' });
      expect(shown.textContent).toMatch(
        new RegExp(`빌드 시간 37 / 300분.* · ${shownDay(RESET_AT)} 초기화`),
      );
    };
    await usage();
    await act(() => router.navigate('/app/my-app'));
    await recentSection();
    await usage();
  });
});

describe('배포 결과의 이유', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  test.each([
    [
      'failed',
      'dockerfile_missing',
      undefined,
      'Dockerfile이 없어 배포하지 못했습니다',
      [/지금은 Dockerfile 없이도 배포할 수 있습니다\. .*‘다시 배포’를 눌러/],
    ],
    // spec/user-onboarding-9-auto-build.md 기준 7.
    [
      'failed',
      'build_method_missing',
      undefined,
      '빌드 방법을 찾지 못했습니다',
      [/루트에 package\.json, requirements\.txt 같은 언어 파일이나 Dockerfile/],
    ],
    [
      'failed',
      'start_command_missing',
      undefined,
      '시작 명령을 찾지 못했습니다',
      [
        /package\.json의 start 스크립트에/,
        // ‘지금 배포’는 서비스 중인 커밋을 배포하므로 실패한 커밋을 배포할 버튼을 말한다.
        /RAILPACK_START_CMD로 시작 명령을 추가한 뒤 위의 ‘다시 배포’를 눌러/,
      ],
    ],
    [
      'failed',
      'build_failed',
      { output: 'npm ERR! missing script: build' },
      '빌드에 실패했습니다',
      [/npm ERR! missing script: build/],
    ],
    [
      'failed',
      'build_timeout',
      { timeout_seconds: 900 },
      '빌드 제한 시간을 초과했습니다',
      [/15분 안에 끝나야 합니다/],
    ],
    ['failed', 'start_failed', undefined, '앱을 시작하지 못했습니다', [/CMD 또는 ENTRYPOINT/]],
    ['failed', 'branch_missing', undefined, '브랜치를 찾을 수 없습니다', [/main 브랜치/]],
    [
      'failed',
      'owner_not_approved',
      undefined,
      '승인이 취소되어 배포하지 않았습니다',
      [/관리자에게 문의/],
    ],
    ['failed', 'access_lost', undefined, '저장소에 접근할 수 없습니다', [/접근할 수 있는지 확인/]],
    [
      'failed',
      'owner_access_lost',
      undefined,
      '저장소 권한이 없어 배포하지 않았습니다',
      [/앱을 만든 GitHub 계정에 이 저장소를 읽을 권한이 없습니다/],
    ],
    [
      'failed',
      'repo_private',
      undefined,
      '당시에는 비공개 저장소를 지원하지 않아 배포하지 못했습니다',
      [/지금은 비공개 저장소도 배포할 수 있습니다/],
    ],
    [
      'failed',
      'github_unavailable',
      undefined,
      'GitHub를 확인하지 못했습니다',
      [/‘다시 배포’를 눌러/],
    ],
    ['skipped', 'taken_down', undefined, '앱이 일시 중지되어 배포하지 않았습니다', []],
    ['canceled', 'deleting', undefined, '앱을 삭제하고 있어 배포하지 않았습니다', []],
    ['skipped', 'superseded', undefined, '새 배포 요청이 있어 건너뛰었습니다', []],
    ['skipped', 'already_serving', undefined, '이미 서비스 중인 커밋입니다', [/다시 빌드하려면/]],
    ['canceled', 'rollback_superseded', undefined, '롤백 요청이 있어 이 배포를 취소했습니다', []],
    [
      'skipped',
      'build_minutes_exhausted',
      { reset_at: '2026-12-31T15:00:00Z' },
      '빌드 시간이 없어 배포하지 않았습니다',
      [],
    ],
    ['queued', 'wait_github', undefined, 'GitHub 확인을 기다리는 중입니다', []],
    ['queued', 'wait_build_slot', undefined, '다른 앱의 빌드가 끝나기를 기다리는 중입니다', []],
    ['queued', 'wait_liftoff', undefined, 'Liftoff 서버 문제로 대기 중입니다', []],
    ['verifying', 'liftoff', undefined, 'Liftoff 서버 문제로 대기 중입니다', []],
    ['verifying', 'something_new', undefined, 'Liftoff 서버 문제로 대기 중입니다', []],
  ] as const)(
    '%s의 %s는 목록과 앱 화면에 같은 요약으로 보인다',
    async (state, code, detail, title, more) => {
      server.apps = [
        app('my-app', 'haneul-dev/my-app', 'main', {
          last_deployment: deployment({ status: state, reason: { code, detail } }),
        }),
      ];
      const router = open();
      const card = within(await screen.findByRole('article', { name: 'my-app' }));
      expect(card.getByText(title)).toBeTruthy();
      await act(() => router.navigate('/app/my-app'));
      expect((await lastRow()).getByText(title)).toBeTruthy();
      await act(() => router.navigate(`/deployments/${server.apps[0]?.last_deployment?.id}`));
      await shownDetail();
      expect(screen.getByText(title)).toBeTruthy();
      for (const each of more) expect(screen.getByText(each)).toBeTruthy();
    },
  );

  test.each([
    ['liftoff', 'liftoff'],
    ['모르는 코드', 'registry_push_denied'],
    ['코드 없음', ''],
  ])(
    '%s의 실패는 빌드 출력이나 포트 안내 없이 Liftoff 쪽 문제로 알리고 다시 배포하게 한다',
    async (_, code) => {
      await openDetail({
        last_deployment: deployment({
          status: 'failed',
          reason: code ? { code, detail: { output: 'internal 10.0.0.1', port: 9999 } } : null,
        }),
      });
      expect(screen.getByText('Liftoff 서버 문제로 배포하지 못했습니다')).toBeTruthy();
      expect(screen.getByText(/‘다시 배포’를 눌러/)).toBeTruthy();
      expect(screen.queryByText(/10\.0\.0\.1|9999|PORT|빌드 로그|registry/)).toBeNull();
    },
  );

  test.each([
    ['서비스 중이던 버전이 있으면', {}, /^이전 버전\(3f9c1ab\)은 계속 서비스 중입니다\.$/],
    [
      '서비스한 적이 없으면',
      { serving: false, serving_version: null, service_state: 'none' },
      /아직 서비스되지 않습니다/,
    ],
  ] as const)(
    '준비 확인 실패는 포트·경로와 확인할 것을 알리고, %s 알린다',
    async (_, more, shown) => {
      await openDetail({
        ...more,
        last_deployment: failed('health_failed', { port: 3000, path: '/ready' }),
      });
      expect(screen.getByText(/3000 포트\(PORT 환경 변수\)에서/)).toBeTruthy();
      expect(screen.getByText(/0\.0\.0\.0 주소로 실행되는지/)).toBeTruthy();
      expect(screen.getByText(/준비 확인 경로\(\/ready\)가 200번대로 정상 응답/)).toBeTruthy();
      expect(screen.getByText(/시작 중에 종료되지 않는지/)).toBeTruthy();
      expect(screen.getByText(shown)).toBeTruthy();
    },
  );

  const paused = () => deployment({ status: 'skipped', reason: { code: 'auto_deploy_paused' } });
  const RESUME = '자동 배포를 다시 켜려면 관리자에게 문의해 주세요.';

  test('자동 배포가 멈춰 건너뛴 push에는 최신 커밋 배포와 관리자 문의 안내가 보인다', async () => {
    await openDetail({ last_deployment: paused() });
    expect(
      screen.getByText(`앱 화면의 ‘최신 커밋 배포’로 지금 배포할 수 있습니다. ${RESUME}`),
    ).toBeTruthy();
  });

  test('최신 커밋 배포가 꺼진 서버에서는 그 안내를 뺀다', async () => {
    server.deployLatestEnabled = false;
    await openDetail({ last_deployment: paused() });
    expect(screen.getByText(RESUME)).toBeTruthy();
    expect(screen.queryByText(/최신 커밋 배포’로/)).toBeNull();
  });

  test('빌드 시간을 다 썼으면 최신 커밋 배포 대신 소진 안내를 보인다', async () => {
    exhaust();
    await openDetail({ last_deployment: paused() });
    expect(
      screen.getByText(
        `빌드 시간을 모두 썼습니다. ${shownResetTime(RESET_AT)}에 초기화됩니다. ${RESUME}`,
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/최신 커밋 배포’로/)).toBeNull();
  });
});

describe('배포 요청', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  test('최신 커밋 배포를 누르면 앱 ID와 함께 요청하고 대기 중으로 바뀐다', async () => {
    const { id } = openApp();
    await click('최신 커밋 배포');
    await screen.findByText('배포를 요청했습니다.');
    expect(server.requests).toContain(`POST /api/apps/my-app/deployments?id=${id}`);
    await (await recentSection()).findByText('대기 중');
  });

  test('같은 이름으로 다시 만든 앱에는 앞 앱에 보낸 요청을 기다리는 표시가 남지 않는다', async () => {
    vi.useFakeTimers();
    const before = openApp();
    const isBusy = () => {
      const shown = latestButton() as HTMLButtonElement | null;
      expect(shown).not.toBeNull();
      return shown?.ariaDisabled === 'true' || shown?.disabled === true;
    };
    server.override.set(`POST /api/apps/my-app/deployments`, () => new Promise(() => undefined));
    await click('최신 커밋 배포');
    await waitFor(() => expect(isBusy()).toBe(true));
    const again = app('my-app', 'haneul-dev/my-app');
    expect(again.id).not.toBe(before.id);
    server.apps = [again];
    await advance(10_000);
    await waitFor(() => expect(isBusy()).toBe(false));
  });

  test('다시 배포는 화면에 보인 마지막 배포의 ID로 요청한다', async () => {
    const last = deployment({ status: 'failed' });
    const { id } = openApp({ last_deployment: last });
    await clickRedeploy();
    await screen.findByText('배포를 요청했습니다.');
    expect(server.requests).toContain(
      `POST /api/apps/my-app/deployments/${last.id}/redeploy?id=${id}`,
    );
    await (await recentSection()).findByText('대기 중');
  });

  test('다시 배포할 수 없는 마지막 배포에는 메뉴가 없다', async () => {
    openApp({ last_deployment: deployment({ status: 'running', redeployable: false }) });
    await recentSection();
    expect(redeployMenu()).toBeNull();
    expect(latestButton()).not.toBeNull();
  });

  test('배포한 적이 없으면 다시 배포 메뉴가 없다', async () => {
    openApp({
      serving: false,
      serving_version: null,
      service_state: 'none',
      last_deployment: null,
    });
    expect((await recentSection()).getByText('아직 배포한 적이 없습니다.')).toBeTruthy();
    expect(redeployMenu()).toBeNull();
  });

  test('승인이 취소된 주인에게는 두 동작 대신 이유가 보이고, 앱 정보는 보인다', async () => {
    server.me = me('revoked');
    openApp();
    await screen.findByText('승인이 취소되어 배포할 수 없습니다');
    expect(latestButton()).toBeNull();
    expect(redeployMenu()).toBeNull();
    expect((await servingLine()).getByRole('link', { name: /^3f9c1ab/ })).toBeTruthy();
    expect((await lastRow()).getByText('성공')).toBeTruthy();
  });

  test('관리자는 승인 상태와 상관없이 요청할 수 있다', async () => {
    server.me = me('revoked', true);
    openApp();
    await recentSection();
    expect(latestButton()).not.toBeNull();
    expect(redeployMenu()).not.toBeNull();
  });

  test.each([
    ['taking_down', '일시 중지하는 중'],
    ['down', '일시 중지됨'],
    ['deleting', '삭제 중'],
  ] as const)('%s 앱은 두 동작 대신 상태가 보인다', async (state, shown) => {
    openApp({ state });
    await recentSection();
    expect(screen.getAllByText(shown).length).toBeGreaterThan(0);
    expect(latestButton()).toBeNull();
    expect(redeployMenu()).toBeNull();
  });

  test.each([
    ['재개하는 중인 앱', { state: 'restoring' }],
    ['저장소 접근이 끊긴 앱', { access: { lost: true, reason: 'repository_removed' } }],
  ] as const)('%s에도 요청할 수 있다', async (_, more) => {
    openApp(more);
    await recentSection();
    expect(latestButton()).not.toBeNull();
    expect(redeployMenu()).not.toBeNull();
  });

  test('최신 커밋 배포가 꺼진 서버에는 버튼이 없고 다시 배포는 할 수 있다', async () => {
    server.deployLatestEnabled = false;
    openApp();
    await recentSection();
    expect(latestButton()).toBeNull();
    expect(redeployMenu()).not.toBeNull();
  });

  test.each([
    [409, 'rollback_unfinished', '이전 롤백이 아직 진행 중입니다. 끝난 뒤 다시 시도해 주세요.'],
    [409, 'not_redeployable', '이 배포는 다시 배포할 수 없습니다.'],
    [409, 'app_taken_down', '관리자가 앱을 일시 중지해 배포할 수 없습니다.'],
    [409, 'app_deleting', '삭제 중인 앱은 배포할 수 없습니다.'],
    [503, 'deploy_latest_disabled', '지금은 최신 커밋 배포를 쓸 수 없습니다.'],
    [403, 'approval_required', '승인이 취소되어 배포할 수 없습니다.'],
    [500, 'internal', '배포를 요청하지 못했습니다. 다시 시도해 주세요.'],
  ])('%i %s로 거절되면 알리고 상태를 다시 읽는다', async (code, name, shown) => {
    const { id } = openApp();
    server.fail('POST /api/apps/my-app/deployments', code, name);
    await recentSection();
    const reads = () => server.requests.filter((each) => each === 'GET /api/apps/my-app').length;
    const before = reads();
    await click('최신 커밋 배포');
    await screen.findByText(shown);
    expect(server.requests).toContain(`POST /api/apps/my-app/deployments?id=${id}`);
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
  });

  test('429면 초기화 시각을 알리고, 다시 읽어 두 동작 대신 소진 안내를 보인다', async () => {
    openApp();
    await recentSection();
    // 화면을 연 뒤에 시간이 다 쓰였다.
    exhaust();
    await click('최신 커밋 배포');
    await screen.findByText(/^빌드 시간을 모두 썼습니다\. .+에 초기화됩니다\.$/);
    await screen.findByText('빌드 시간을 모두 썼습니다');
    expect(latestButton()).toBeNull();
    expect(redeployMenu()).toBeNull();
  });

  test('빌드 시간을 다 썼으면 두 동작 대신 안내와 초기화 시각이 보인다', async () => {
    exhaust();
    openApp();
    await screen.findByText('빌드 시간을 모두 썼습니다');
    expect(
      screen.getByText(new RegExp(`^${shownResetTime(RESET_AT)}에 초기화됩니다\\. 그때까지`)),
    ).toBeTruthy();
    expect(latestButton()).toBeNull();
    expect(redeployMenu()).toBeNull();
  });

  const lastMonthExhausted = () =>
    deployment({
      status: 'skipped',
      reason: { code: 'build_minutes_exhausted', detail: { reset_at: '2026-11-30T15:00:00Z' } },
    });

  test('지난 주기의 소진으로 건너뛴 기록이 마지막이고 지금도 다 썼으면 지난 초기화 시각은 보이지 않는다', async () => {
    exhaust();
    await openDetail({ last_deployment: lastMonthExhausted() });
    expect(page().getByText('건너뛴 배포는 자동으로 다시 시작되지 않습니다.')).toBeTruthy();
    expect(page().queryByText(/에 초기화됩니다/)).toBeNull();
  });

  test('소진으로 건너뛴 기록 뒤에 빌드 시간이 다시 생기면 지난 초기화 시각 대신 지금 할 일을 말한다', async () => {
    await openDetail({ last_deployment: lastMonthExhausted() });
    expect(page().getByText(/^지금은 빌드 시간이 남아 있습니다\. 다시 배포하려면/)).toBeTruthy();
    expect(page().queryByText(/에 초기화됩니다|잠시 후/)).toBeNull();
  });

  test('접근이 끊긴 앱은 까닭과 다시 연결하면 배포된다는 안내를 보인다', async () => {
    openApp({
      access: { lost: true, reason: 'installation_suspended', reconnect_url: 'https://x' },
    });
    await screen.findByText('저장소 연결이 끊겨 배포가 중지되었습니다');
    expect(
      screen.getByText(
        'GitHub에서 Liftoff 앱 설치가 정지되었습니다. 다시 연결하면 다음 푸시부터 배포합니다.',
      ),
    ).toBeTruthy();
  });

  test('승인이 취소된 주인의 접근이 끊긴 앱은 까닭만 알리고 다시 연결을 권하지 않는다', async () => {
    server.me = me('revoked');
    openApp({
      access: { lost: true, reason: 'installation_suspended', reconnect_url: 'https://x' },
    });
    await screen.findByText('저장소 연결이 끊겼습니다');
    expect(screen.getByText('GitHub에서 Liftoff 앱 설치가 정지되었습니다.')).toBeTruthy();
    expect(screen.queryByText(/다음 푸시부터 배포/)).toBeNull();
    expect(screen.queryByRole('link', { name: '다시 연결' })).toBeNull();
  });

  test('일시 중지된 앱은 관리자가 적은 이유를 줄바꿈까지 보인다', async () => {
    openApp({
      state: 'down',
      serving: false,
      takedown: { reason: '약관 위반\n신고 3건', at: '2026-12-19T01:00:00Z' },
    });
    await screen.findByText('관리자가 이 앱을 일시 중지했습니다');
    expect(screen.getByText(/약관 위반/).textContent).toBe('약관 위반\n신고 3건');
  });

  test('빌드 시간을 다 써도 접근이 끊긴 앱에는 목록처럼 다시 연결을 권한다', async () => {
    const reconnect = 'https://github.com/settings/installations/7';
    exhaust();
    openApp({ access: { lost: true, reason: 'installation_suspended', reconnect_url: reconnect } });
    await screen.findByText('빌드 시간을 모두 썼습니다');
    expect((await screen.findByRole('link', { name: '다시 연결' })).getAttribute('href')).toBe(
      reconnect,
    );
  });

  test('빌드 시간을 다 썼으면 만들기 화면에 만들기 대신 안내와 초기화 시각이 보인다', async () => {
    exhaust();
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories = {
      1: { repositories: [repository(10, 'haneul-dev/my-app')] },
    };
    open('/apps/new');
    await screen.findByText('빌드 시간을 모두 써서 앱을 만들 수 없습니다');
    expect(screen.getByText(`${shownResetTime(RESET_AT)}에 초기화됩니다.`)).toBeTruthy();
    expect(screen.queryByRole('radio')).toBeNull();
    expect(screen.queryByRole('button', { name: '배포하기' })).toBeNull();
  });

  test('만들기가 429로 거절되면 다시 읽어 소진 안내를 보인다', async () => {
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories = {
      1: { repositories: [repository(10, 'haneul-dev/my-app')] },
    };
    server.branches = { 'haneul-dev/my-app': { branches: ['main'] } };
    open('/apps/new');
    fireEvent.click(await screen.findByRole('radio', { name: 'my-app' }));
    const submit = await button('배포하기');
    exhaust();
    fireEvent.click(submit);
    await screen.findByText('빌드 시간을 모두 써서 앱을 만들 수 없습니다');
    expect(server.apps).toEqual([]);
    expect(screen.queryByRole('button', { name: '배포하기' })).toBeNull();
  });
});

describe('화면 검토 뒤 고친 것', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  /** 배너의 제목 아래에 덧붙는 영역. 내용이 없으면 빈 상자만 남으므로 없어야 한다. */
  const extra = () => document.querySelector('.astryx-banner-content');

  test.each([
    ['대기', deployment({ status: 'queued', reason: { code: 'wait_build_slot' } })],
    ['건너뜀', deployment({ status: 'skipped', reason: { code: 'superseded' } })],
    ['Liftoff 문제', deployment({ status: 'failed', reason: { code: 'liftoff' } })],
    ['출력이 빈 빌드 실패', failed('build_failed', { output: '' })],
  ])('%s 안내에는 덧붙일 것이 없으면 빈 상자를 두지 않는다', async (_, last) => {
    await openDetail({ last_deployment: last });
    expect(extra()).toBeNull();
  });

  test('확인할 것은 제목 아래에 보인다', async () => {
    await openDetail({ last_deployment: failed('health_failed') });
    expect(extra()?.textContent).toMatch(/확인해 주세요/);
  });

  test('서비스 상태를 확인하는 중인 앱은 목록과 앱 화면에 "상태 확인 중"으로 보인다', async () => {
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', { serving: false, service_state: 'checking' }),
    ];
    const router = open();
    const card = within(await screen.findByRole('article', { name: 'my-app' }));
    expect(card.getByText('상태 확인 중')).toBeTruthy();
    expect(card.queryByText('서비스 전')).toBeNull();
    await act(() => router.navigate('/app/my-app'));
    await recentSection();
    expect(screen.getByText('상태 확인 중')).toBeTruthy();
    expect(screen.queryByText('서비스 전')).toBeNull();
  });

  const unresolved = (code: string) =>
    deployment({
      status: 'failed',
      commit_sha: '',
      commit_message: '',
      reason: { code },
      redeployable: false,
    });

  test.each(['liftoff', 'github_unavailable'])(
    '커밋 없이 끝난 %s 실패는 최신 커밋 배포를 권한다',
    async (code) => {
      await openDetail({ serving: false, last_deployment: unresolved(code) });
      expect(screen.getByText('잠시 후 앱 화면에서 ‘최신 커밋 배포’를 눌러 주세요.')).toBeTruthy();
      expect(screen.queryByRole('button', { name: '다시 배포' })).toBeNull();
    },
  );

  test('최신 커밋 배포를 쓸 수 없으면 권하지 않는다', async () => {
    server.deployLatestEnabled = false;
    await openDetail({ last_deployment: unresolved('liftoff') });
    expect(screen.getByText('Liftoff 서버 문제로 배포하지 못했습니다')).toBeTruthy();
    expect(screen.queryByText(/눌러 주세요/)).toBeNull();
  });

  test('초기화 시각은 목록·앱 화면·만들기 화면에서 24시간제로 보인다', async () => {
    exhaust();
    server.apps = [app('my-app', 'haneul-dev/my-app')];
    const router = open();
    const shown = async () => {
      const texts = await screen.findAllByText(/에 초기화됩니다/);
      for (const each of texts) {
        expect(each.textContent).toMatch(/\d+월 \d+일 \d{2}:\d{2}에 초기화됩니다/);
        expect(each.textContent).not.toMatch(/오전|오후/);
      }
    };
    await screen.findByRole('article', { name: 'my-app' });
    expect(screen.getByRole('region', { name: '빌드 시간' }).textContent).not.toMatch(/오전|오후/);
    await act(() => router.navigate('/app/my-app'));
    await recentSection();
    await shown();
    await act(() => router.navigate('/apps/new'));
    await screen.findByText('빌드 시간을 모두 써서 앱을 만들 수 없습니다');
    await shown();
  });

  const openList = async () => {
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', {
        access: {
          lost: true,
          reason: 'repository_removed',
          reconnect_url: 'https://github.com/settings/installations/7',
        },
      }),
    ];
    const router = open();
    const card = within(await screen.findByRole('article', { name: 'my-app' }));
    return { router, card };
  };

  test('앱 카드의 마지막 배포 요약을 누르면 그 배포의 상세로 간다', async () => {
    const { router, card } = await openList();
    fireEvent.click(card.getByRole('link', { name: /^최근 배포/ }));
    await shownDetail();
    expect(router.state.location.pathname).toBe(
      `/deployments/${server.apps[0]?.last_deployment?.id}`,
    );
  });

  test.each(['main', '서비스 중'])(
    '앱 카드의 "%s"처럼 빈 곳을 눌러도 앱 화면으로 간다',
    async (text) => {
      const { router, card } = await openList();
      fireEvent.click(card.getByText(text));
      await heading('my-app');
      expect(router.state.location.pathname).toBe('/app/my-app');
    },
  );

  test('카드 안의 다른 링크·버튼·메뉴·삭제창은 앱 화면으로 가지 않고 그대로 동작한다', async () => {
    const { router, card } = await openList();
    for (const name of [/^my-app\.apps\.example/, /^haneul-dev\/my-app/, '다시 연결']) {
      const link = card.getByRole('link', { name });
      // jsdom은 페이지 이동을 하지 못한다.
      link.addEventListener('click', (event) => event.preventDefault());
      fireEvent.click(link);
    }
    await click('my-app 메뉴');
    fireEvent.click(await screen.findByRole('menuitem', { name: '앱 삭제' }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByText(/되돌릴 수 없습니다/));
    expect(router.state.location.pathname).toBe('/');
  });

  test('카드의 글자를 선택하는 중에는 앱 화면으로 가지 않는다', async () => {
    const { router, card } = await openList();
    vi.spyOn(window, 'getSelection').mockReturnValue({ toString: () => 'main' } as Selection);
    fireEvent.click(card.getByText('main'));
    expect(router.state.location.pathname).toBe('/');
  });
});

/** 표의 머리글을 뺀 줄. */
const rows = () => screen.queryAllByRole('row').slice(1);
/** 줄마다 커밋 링크의 글자. */
const subjects = () => rows().map((row) => within(row).getByRole('link').textContent);
const rowOf = async (subject: string) => {
  const link = await screen.findByRole('link', { name: subject });
  return within(link.closest('tr') as HTMLElement);
};
const choose = async (filter: '앱' | '상태', option: string) => {
  fireEvent.click(await screen.findByRole('combobox', { name: new RegExp(`^${filter}`) }));
  fireEvent.click(await screen.findByRole('option', { name: option, hidden: true }));
};
const NOW_MS = Date.parse('2026-12-21T06:00:00Z');
const ago = (seconds: number) => new Date(NOW_MS - seconds * 1000).toISOString();
/** `blog`에 만든 순서로 `count`건의 배포를 남긴다. 마지막 것이 앱의 마지막 배포다. */
const many = (count: number, more: Parameters<typeof deployment>[0] = {}) => {
  const target = app('blog', 'haneul-dev/blog', 'main', { last_deployment: null });
  const made = Array.from({ length: count }, (_, i) =>
    deployment({ commit_message: `변경 ${i + 1}`, ...more }),
  );
  target.last_deployment = made.pop() ?? null;
  server.apps = [target];
  server.record(target, ...made);
  return target;
};
const numbered = (from: number, to: number) =>
  Array.from({ length: from - to + 1 }, (_, i) => `변경 ${from - i}`);
/** 앱의 마지막 배포를 새것으로 바꾼다. */
const push = (target: ReturnType<typeof app>, more: Parameters<typeof deployment>[0]) => {
  if (target.last_deployment) server.record(target, target.last_deployment);
  target.last_deployment = deployment(more);
  return target.last_deployment;
};

describe('배포 이력', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  test('메뉴의 Deployments를 누르면 배포 이력 화면이 열린다', async () => {
    const router = open();
    fireEvent.click(await screen.findByRole('link', { name: 'Deployments' }));
    await heading('배포 이력');
    expect(router.state.location.pathname).toBe('/deployments');
    expect(screen.getByRole('link', { name: 'Deployments' }).ariaCurrent).toBe('page');
  });

  test.each([
    [null, '/login'],
    ['pending', '/'],
  ] as const)('로그인 상태가 %s이면 %s로 보낸다', async (state, path) => {
    server.me = state && me(state);
    const router = open('/deployments');
    await waitFor(() => expect(router.state.location.pathname).toBe(path));
  });

  test('승인이 취소된 사용자도 자기 이력을 보고, 비어 있으면 만들러 가는 길은 없다', async () => {
    server.me = me('revoked');
    many(1);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    server.apps = [];
    cleanup();
    open('/deployments');
    await screen.findByText('아직 배포한 적이 없습니다');
    expect(screen.queryByRole('link', { name: '저장소 가져오기' })).toBeNull();
  });

  test('행에는 상태와 소요 시간, 앱, 커밋, 상대 시각이 보이고, 서비스 중인 배포만 표시한다', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    const target = app('my-app', 'haneul-dev/my-app', 'develop', { last_deployment: null });
    server.apps = [target];
    const served = deployment({
      trigger: 'redeploy',
      commit_sha: 'abcdef1234',
      commit_message: '타임아웃 늘리기\n\n자세한 설명',
      created_at: ago(2 * 3600),
      started_at: ago(2 * 3600),
      finished_at: ago(2 * 3600 - 124),
    });
    const broken = deployment({
      status: 'failed',
      commit_sha: '9d1e0c7aa1',
      commit_message: '',
      created_at: ago(8 * 60),
      started_at: ago(8 * 60),
      finished_at: ago(8 * 60 - 45),
    });
    server.record(target, served, broken);
    server.serving.add(served.id);
    target.last_deployment = deployment({
      status: 'queued',
      commit_sha: '',
      commit_message: '',
      created_at: ago(10),
      started_at: null,
      finished_at: null,
    });
    open('/deployments');

    const first = await rowOf('커밋 정하는 중');
    expect(first.getByText('대기 중')).toBeTruthy();
    expect(first.getByText('방금')).toBeTruthy();
    expect(first.queryByText(/\d+초|서비스 중/)).toBeNull();
    expect(subjects()).toEqual(['커밋 정하는 중', '9d1e0c7', '타임아웃 늘리기']);

    const failedRow = await rowOf('9d1e0c7');
    expect(failedRow.getByText('실패')).toBeTruthy();
    expect(failedRow.getByText('45초')).toBeTruthy();
    expect(failedRow.getByText('8분 전')).toBeTruthy();
    // 메시지가 없으면 SHA는 제목으로 한 번만 보인다.
    expect(failedRow.getAllByText('9d1e0c7')).toHaveLength(1);
    expect(failedRow.queryByText(/push|서비스 중/)).toBeNull();

    const ok = await rowOf('타임아웃 늘리기');
    expect(ok.getByText('성공')).toBeTruthy();
    expect(ok.getByText('2분 4초')).toBeTruthy();
    expect(ok.getByText('my-app')).toBeTruthy();
    expect(ok.getByText('abcdef1')).toBeTruthy();
    expect(ok.getByText('develop')).toBeTruthy();
    expect(ok.getByText('다시 배포')).toBeTruthy();
    expect(ok.getByText('서비스 중')).toBeTruthy();
    expect(ok.getByText('2시간 전').getAttribute('title')).toBe(shownTime(ago(2 * 3600)));
  });

  test('화면을 열어 두면 지난 시간도 따라 바뀐다', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    many(1, { created_at: ago(0) });
    open('/deployments');
    await screen.findByText('방금');
    await advance(3 * 60_000);
    expect(screen.getByText('3분 전')).toBeTruthy();
  });

  test('최신순으로 20건씩 보이고, 끝까지 이어 보면 중복·누락 없이 모두 나온다', async () => {
    many(45);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 45' });
    expect(subjects()).toEqual(numbered(45, 26));
    await click('더 보기');
    await screen.findByRole('link', { name: '변경 6' });
    expect(subjects()).toEqual(numbered(45, 6));
    await click('더 보기');
    await screen.findByRole('link', { name: '변경 1' });
    expect(subjects()).toEqual(numbered(45, 1));
    expect(screen.queryByRole('button', { name: '더 보기' })).toBeNull();
  });

  test('딱 20건이면 더 보기가 없다', async () => {
    many(20);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    expect(rows()).toHaveLength(20);
    expect(screen.queryByRole('button', { name: '더 보기' })).toBeNull();
  });

  test('더 읽지 못하면 알리고 다시 누를 수 있다', async () => {
    many(25);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 25' });
    server.fail('GET /api/deployments', 500);
    await click('더 보기');
    await screen.findByText('배포 이력을 더 불러오지 못했습니다. 다시 시도해 주세요.');
    server.override.clear();
    await click('더 보기');
    await screen.findByRole('link', { name: '변경 1' });
    expect(subjects()).toEqual(numbered(25, 1));
  });

  test('이어 보는 중에 새 배포가 들어와도 중복·누락 없이 새로고침 없이 반영된다', async () => {
    vi.useFakeTimers();
    const target = many(45);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 45' });
    await click('더 보기');
    await screen.findByRole('link', { name: '변경 6' });
    for (const i of [46, 47, 48]) push(target, { commit_message: `변경 ${i}`, status: 'running' });
    await advance(10_000);
    expect(subjects()).toEqual(numbered(48, 6));
    if (target.last_deployment) target.last_deployment.status = 'failed';
    await advance(10_000);
    expect((await rowOf('변경 48')).getByText('실패')).toBeTruthy();
    await click('더 보기');
    await screen.findByRole('link', { name: '변경 1' });
    expect(subjects()).toEqual(numbered(48, 1));
  });

  test('서비스 중인 배포가 새로 생기면 앞서 읽은 예전 표시는 사라진다', async () => {
    vi.useFakeTimers();
    const target = many(25);
    const oldest = server.history[0]?.deployment.id ?? 0;
    server.serving.add(oldest);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 25' });
    await click('더 보기');
    expect((await rowOf('변경 1')).getByText('서비스 중')).toBeTruthy();
    const next = push(target, { commit_message: '변경 26' });
    server.serving = new Set([next.id]);
    await advance(10_000);
    expect((await rowOf('변경 26')).getByText('서비스 중')).toBeTruthy();
    expect((await rowOf('변경 1')).queryByText('서비스 중')).toBeNull();
  });

  test('앱과 상태로 거르고, 조건은 주소에 남아 다시 열어도 유지된다', async () => {
    const blog = app('blog', 'haneul-dev/blog', 'main', {
      last_deployment: deployment({ commit_message: '블로그 성공' }),
    });
    const api = app('api', 'haneul-dev/api', 'main', { last_deployment: null });
    server.apps = [blog, api];
    server.record(
      api,
      deployment({ status: 'failed', commit_message: 'API 실패' }),
      deployment({ status: 'queued', commit_message: 'API 대기' }),
      deployment({ status: 'running', commit_message: 'API 배포 중' }),
      deployment({ status: 'verifying', commit_message: 'API 확인 중' }),
      deployment({ status: 'skipped', commit_message: 'API 건너뜀' }),
      deployment({ status: 'canceled', commit_message: 'API 취소' }),
    );
    const router = open('/deployments');
    await screen.findByRole('link', { name: '블로그 성공' });
    expect(rows()).toHaveLength(7);

    await choose('앱', 'api');
    await waitFor(() => expect(rows()).toHaveLength(6));
    await choose('상태', '진행 중');
    await waitFor(() => expect(subjects()).toEqual(['API 확인 중', 'API 배포 중', 'API 대기']));
    const search = `?app=${api.id}&status=in_progress`;
    expect(router.state.location.search).toBe(search);

    cleanup();
    open(`/deployments${search}`);
    await screen.findByRole('link', { name: 'API 대기' });
    expect(rows()).toHaveLength(3);
    for (const [option, subject] of [
      ['실패', 'API 실패'],
      ['건너뜀', 'API 건너뜀'],
      ['취소됨', 'API 취소'],
    ] as const) {
      await choose('상태', option);
      await waitFor(() => expect(subjects()).toEqual([subject]));
    }
    await choose('앱', '앱 전체');
    await choose('상태', '성공');
    await waitFor(() => expect(subjects()).toEqual(['블로그 성공']));
  });

  test('진행 중만 볼 때 끝난 배포는 목록에서 빠진다', async () => {
    vi.useFakeTimers();
    const target = many(2, { status: 'running' });
    open('/deployments?status=in_progress');
    await screen.findByRole('link', { name: '변경 2' });
    if (target.last_deployment) target.last_deployment.status = 'succeeded';
    await advance(10_000);
    expect(subjects()).toEqual(['변경 1']);
  });

  test('삭제한 앱의 배포는 빠진다', async () => {
    const gone = app('gone', 'haneul-dev/gone', 'main', {
      last_deployment: deployment({ commit_message: '지운 앱' }),
    });
    many(1);
    server.apps.push(gone);
    open('/deployments');
    await screen.findByRole('link', { name: '지운 앱' });
    server.apps.pop();
    cleanup();
    open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    expect(subjects()).toEqual(['변경 1']);
  });

  test.each([
    ['앱이 없으면', false],
    ['배포가 없으면', true],
  ])('%s 없다고 알리고 저장소를 가져오러 갈 수 있다', async (_, hasApp) => {
    server.apps = hasApp ? [app('blog', 'haneul-dev/blog', 'main', { last_deployment: null })] : [];
    open('/deployments');
    await screen.findByText('아직 배포한 적이 없습니다');
    expect(screen.getByRole('link', { name: '저장소 가져오기' }).getAttribute('href')).toBe(
      '/apps/new',
    );
    expect(screen.queryByRole('table')).toBeNull();
  });

  test('거른 결과가 없으면 조건을 풀 수 있다', async () => {
    many(1);
    const router = open('/deployments?status=failed');
    await screen.findByText('조건에 맞는 배포가 없습니다');
    await click('필터 초기화');
    await screen.findByRole('link', { name: '변경 1' });
    expect(router.state.location.search).toBe('');
  });

  test('주소의 잘못된 조건은 거르지 않은 것으로 본다', async () => {
    many(1);
    open('/deployments?app=x&status=done');
    await screen.findByRole('link', { name: '변경 1' });
  });

  test.each([
    [
      '앱 목록을 읽지 못해도',
      () => server.fail('GET /api/apps', 500),
      () =>
        waitFor(() =>
          expect(server.requests.some((r) => r.startsWith('GET /api/apps'))).toBe(true),
        ),
    ],
    ['고른 앱이 삭제됐어도', () => undefined, () => section('빌드 시간')],
  ])('%s 앱 선택 상자는 기본 문구 대신 "앱"을 보인다', async (_, arrange, settled) => {
    many(1);
    arrange();
    open('/deployments?app=4242');
    const picker = await screen.findByRole('combobox', { name: /^앱/ });
    await settled();
    expect(picker.textContent).toBe('앱');
  });

  test('불러오지 못하면 다시 시도할 수 있고, 다시 읽지 못하면 보던 목록을 둔다', async () => {
    vi.useFakeTimers();
    many(1);
    server.fail('GET /api/deployments', 500);
    open('/deployments');
    await screen.findByText('배포 이력을 불러오지 못했습니다');
    server.override.clear();
    await click('다시 시도');
    await screen.findByRole('link', { name: '변경 1' });
    server.fail('GET /api/deployments', 500);
    await advance(10_000);
    expect(screen.getByText('배포 이력을 새로 불러오지 못했습니다')).toBeTruthy();
    expect(subjects()).toEqual(['변경 1']);
  });

  test('빌드 시간 사용량이 한 줄로 보인다', async () => {
    server.usage = { used_minutes: 130, limit_minutes: 200, reset_at: RESET_AT };
    open('/deployments');
    const usage = await screen.findByRole('region', { name: '빌드 시간' });
    expect(usage.textContent).toMatch(
      new RegExp(`빌드 시간 130 / 200분.* · ${shownDay(RESET_AT)} 초기화`),
    );
  });

  test('이어 본 뒤 앱을 삭제하면 다음에 다시 읽을 때 그 앱의 배포가 모두 빠진다', async () => {
    vi.useFakeTimers();
    const gone = app('gone', 'haneul-dev/gone', 'main', { last_deployment: null });
    const removed = [1, 2, 3].map((i) => deployment({ commit_message: `지울 ${i}` }));
    gone.last_deployment = removed.pop() ?? null;
    many(22);
    server.apps.push(gone);
    server.record(gone, ...removed);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 22' });
    await click('더 보기');
    await screen.findByRole('link', { name: '지울 1' });
    expect(rows()).toHaveLength(25);
    server.apps.pop();
    await advance(10_000);
    expect(subjects()).toEqual(numbered(22, 1));
  });

  test.each(['늦으면', '실패하면'])(
    '앱 목록 갱신이 %s 새 앱의 이전 배포가 사라지지 않고, 다시 읽은 뒤에도 모두 보인다',
    async (how) => {
      vi.useFakeTimers();
      many(1);
      open('/deployments');
      await screen.findByRole('link', { name: '변경 1' });
      // 새 앱이 생기기 전의 목록. 늦는 경우에는 이 값이 뒤늦게 도착한다.
      const before = {
        status: 200,
        body: { apps: [...server.apps], limit: 3, count: 1, ...server.context() },
      };
      let arrive = () => {};
      if (how === '늦으면') {
        server.override.set(
          'GET /api/apps',
          () => new Promise((resolve) => (arrive = () => resolve(before))),
        );
      } else {
        server.fail('GET /api/apps', 500);
      }
      await advance(5_000);
      const later = app('later', 'haneul-dev/later', 'main', { last_deployment: null });
      const made = Array.from({ length: 22 }, (_, i) =>
        deployment({ commit_message: `새 ${i + 1}` }),
      );
      later.last_deployment = made.pop() ?? null;
      server.apps.push(later);
      server.record(later, ...made);
      await advance(5_000);
      await click('더 보기');
      await screen.findByRole('link', { name: '새 1' });
      const all = [...Array.from({ length: 22 }, (_, i) => `새 ${22 - i}`), '변경 1'];
      // 앱 목록이 아직 늦거나 실패하는 동안 다시 읽는다.
      await advance(5_000);
      expect(subjects()).toEqual(all);
      server.override.clear();
      await act(async () => arrive());
      await advance(5_000);
      expect(subjects()).toEqual(all);
      await advance(120_000);
      expect(subjects()).toEqual(all);
    },
  );

  test('화면을 열어 두면 빌드 시간 사용량과 앱 필터도 따라 바뀐다', async () => {
    vi.useFakeTimers();
    many(1);
    open('/deployments');
    const usage = await screen.findByRole('region', { name: '빌드 시간' });
    expect(usage.textContent).toContain('12 / 200분');
    server.usage = { ...server.usage, used_minutes: 15 };
    server.apps.push(app('later', 'haneul-dev/later', 'main', { last_deployment: null }));
    await advance(10_000);
    expect(usage.textContent).toContain('15 / 200분');
    fireEvent.click(screen.getByRole('combobox', { name: /^앱/ }));
    expect(screen.getByRole('option', { name: 'later', hidden: true })).toBeTruthy();
  });

  test('앱 목록을 읽지 못하면 알리고 다시 시도할 수 있다', async () => {
    vi.useFakeTimers();
    many(1);
    server.fail('GET /api/apps', 500);
    open('/deployments');
    await screen.findByText('앱 목록을 불러오지 못했습니다');
    expect(subjects()).toEqual(['변경 1']);
    server.override.clear();
    await click('다시 시도');
    await screen.findByRole('region', { name: '빌드 시간' });
    expect(screen.queryByText('앱 목록을 불러오지 못했습니다')).toBeNull();
    server.fail('GET /api/apps', 500);
    await advance(10_000);
    expect(screen.getByText('앱 목록을 새로 불러오지 못했습니다')).toBeTruthy();
    server.override.clear();
    await click('다시 시도');
    await waitFor(() =>
      expect(screen.queryByText('앱 목록을 새로 불러오지 못했습니다')).toBeNull(),
    );
  });

  test.each([
    ['배포가 없는 화면', '/deployments', '아직 배포한 적이 없습니다'],
    ['거른 결과가 없는 화면', '/deployments?status=failed', '조건에 맞는 배포가 없습니다'],
  ])('%s에서도 다시 읽지 못하면 알리고 다시 시도할 수 있다', async (_, path, title) => {
    vi.useFakeTimers();
    server.apps = [app('blog', 'haneul-dev/blog', 'main', { last_deployment: null })];
    open(path);
    await screen.findByText(title);
    server.fail('GET /api/deployments', 500);
    await advance(10_000);
    expect(screen.getByText('배포 이력을 새로 불러오지 못했습니다')).toBeTruthy();
    expect(screen.getByText(title)).toBeTruthy();
    server.override.clear();
    await click('다시 시도');
    await waitFor(() =>
      expect(screen.queryByText('배포 이력을 새로 불러오지 못했습니다')).toBeNull(),
    );
  });

  test.each(['커밋 링크', '행의 빈 곳'])('%s을 누르면 그 배포의 상세가 열린다', async (where) => {
    const target = many(1);
    const router = open('/deployments');
    const link = await screen.findByRole('link', { name: '변경 1' });
    fireEvent.click(
      where === '커밋 링크' ? link : within(rows()[0] as HTMLElement).getByText('blog'),
    );
    await shownDetail();
    await heading('변경 1');
    expect(router.state.location.pathname).toBe(`/deployments/${target.last_deployment?.id}`);
  });
});

describe('이미 읽은 값을 먼저 보이기', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  const stage = (name: string) => screen.queryByRole('region', { name: `${name} 단계` });

  test('목록에서 앱을 열면 읽는 동안 목록의 내용이 보이고, 답이 오면 바로 바뀐다', async () => {
    const target = many(1, { status: 'running', commit_message: '검색 기능 추가' });
    open();
    await screen.findByRole('link', { name: 'blog' });
    const release = server.hold('GET /api/apps/blog');
    fireEvent.click(screen.getByRole('link', { name: 'blog' }));
    await heading('blog');
    expect((await lastRow()).getByText('배포 중')).toBeTruthy();
    expect((await lastRow()).getByText('검색 기능 추가')).toBeTruthy();
    expect(screen.getByRole('button', { name: '최신 커밋 배포' })).toBeTruthy();

    push(target, { status: 'succeeded', commit_message: '검색 기능 추가' });
    release();
    await waitFor(async () => expect((await lastRow()).getByText('성공')).toBeTruthy());
  });

  test('앱을 다 읽기 전이라도 이력에서 읽은 결과를 목록의 지난 결과로 덮지 않는다', async () => {
    const target = many(1, { status: 'running' });
    open();
    await screen.findByRole('link', { name: 'blog' });
    server.hold('GET /api/apps/blog');
    Object.assign(target.last_deployment as object, { status: 'succeeded' });
    fireEvent.click(screen.getByRole('link', { name: 'blog' }));
    await heading('blog');
    await waitFor(async () => expect((await lastRow()).getByText('성공')).toBeTruthy());
  });

  test('앱을 다 읽기 전에는 지난 배포를 다시 배포할 수 없다', async () => {
    many(1);
    open();
    await screen.findByRole('link', { name: 'blog' });
    const release = server.hold('GET /api/apps/blog');
    fireEvent.click(screen.getByRole('link', { name: 'blog' }));
    await heading('blog');
    await lastRow();
    expect(screen.queryByRole('button', { name: '최근 배포 메뉴' })).toBeNull();
    release();
    await button('최근 배포 메뉴');
  });

  test('그사이 없어진 앱이면 먼저 보인 내용이 사라진다', async () => {
    many(1, { commit_message: '검색 기능 추가' });
    open();
    await screen.findByRole('link', { name: 'blog' });
    server.fail('GET /api/apps/blog', 404, 'app_not_found');
    fireEvent.click(screen.getByRole('link', { name: 'blog' }));
    await screen.findByText('앱을 찾을 수 없습니다');
    expect(screen.queryByText('검색 기능 추가')).toBeNull();
  });

  test('앱을 읽지 못하면 먼저 보인 내용이 사라지고, 다시 읽는 동안에도 돌아오지 않는다', async () => {
    vi.useFakeTimers();
    many(1, { commit_message: '검색 기능 추가' });
    open();
    await screen.findByRole('link', { name: 'blog' });
    server.fail('GET /api/apps/blog', 500);
    fireEvent.click(screen.getByRole('link', { name: 'blog' }));
    await screen.findByText('앱을 불러오지 못했습니다');
    expect(screen.queryByText('검색 기능 추가')).toBeNull();
    const release = server.hold('GET /api/apps/blog');
    await click('다시 시도');
    await advance(1000);
    expect(screen.queryByText('검색 기능 추가')).toBeNull();
    release();
    await screen.findByText('검색 기능 추가');
  });

  test('이력에서 배포를 열면 읽는 동안 이력의 내용이 보이고, 단계는 읽은 뒤에 보인다', async () => {
    many(1, { status: 'failed', reason: { code: 'build_failed' }, redeployable: true });
    const id = server.apps[0]?.last_deployment?.id;
    open('/deployments');
    const row = await screen.findByRole('link', { name: '변경 1' });
    const releases = [`GET /api/deployments/${id}`, 'GET /api/apps/blog'].map((key) =>
      server.hold(key),
    );
    fireEvent.click(row);
    await heading('변경 1');
    expect(screen.getByText('실패')).toBeTruthy();
    expect(screen.getByText('불러오는 중')).toBeTruthy();
    expect(stage('빌드')).toBeNull();
    const redeploy = await button('다시 배포');
    expect(redeploy.ariaDisabled).toBe('true');
    for (const release of releases) release();
    await waitFor(() => expect(redeploy.ariaDisabled).not.toBe('true'));
    expect(stage('빌드')).toBeTruthy();
    expect(screen.queryByText('불러오는 중')).toBeNull();
  });

  test('같은 배포를 여러 곳에서 읽었으면 나중에 읽은 상태를 보인다', async () => {
    const target = many(1, { status: 'running' });
    const router = open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    // 앱 목록만 새로 읽힌 뒤 배포를 연다.
    if (target.last_deployment) {
      target.last_deployment = {
        ...target.last_deployment,
        status: 'succeeded',
        finished_at: ago(0),
      };
    }
    await act(() => router.navigate('/'));
    await screen.findByText('성공');
    const release = server.hold(`GET /api/deployments/${target.last_deployment?.id}`);
    await act(() => router.navigate(`/deployments/${target.last_deployment?.id}`));
    await heading('변경 1');
    expect(screen.getByText('성공')).toBeTruthy();
    expect(screen.queryByText('배포 중')).toBeNull();
    release();
  });

  test('접근할 수 없는 배포는 먼저 보인 내용을 지우고 없다고 알린다', async () => {
    many(1);
    const id = server.apps[0]?.last_deployment?.id;
    open('/deployments');
    const row = await screen.findByRole('link', { name: '변경 1' });
    server.fail(`GET /api/deployments/${id}`, 404, 'deployment_not_found');
    fireEvent.click(row);
    await screen.findByText('배포 이력을 찾을 수 없습니다');
    expect(screen.queryByText('변경 1')).toBeNull();
  });

  test('이력의 조건을 바꾸는 동안 앞 목록이 남고, 읽으면 새 목록으로 바뀐다', async () => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    const target = many(1, { created_at: ago(8 * 60) });
    push(target, { status: 'failed', commit_message: '깨진 변경', created_at: ago(3 * 60) });
    open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    const release = server.hold('GET /api/deployments');
    await choose('상태', '실패');
    expect(subjects()).toEqual(['깨진 변경', '변경 1']);
    expect(screen.getByText('3분 전')).toBeTruthy();
    expect(screen.getByRole('table').getAttribute('aria-busy')).toBe('true');
    release();
    await waitFor(() => expect(subjects()).toEqual(['깨진 변경']));
    expect(screen.getByRole('table').getAttribute('aria-busy')).toBe('false');
  });

  test('조건을 바꾼 이력을 읽지 못하면 앞 목록이 남지 않는다', async () => {
    many(1);
    open('/deployments');
    await screen.findByRole('link', { name: '변경 1' });
    server.fail('GET /api/deployments', 500);
    await choose('상태', '실패');
    await screen.findByText('배포 이력을 불러오지 못했습니다');
    const release = server.hold('GET /api/deployments');
    await click('다시 시도');
    expect(screen.queryByRole('link', { name: '변경 1' })).toBeNull();
    release();
    await screen.findByText('조건에 맞는 배포가 없습니다');
  });

  test('비어 있던 결과는 조건을 바꾸는 동안 남기지 않는다', async () => {
    many(1);
    open('/deployments?status=failed');
    await screen.findByText('조건에 맞는 배포가 없습니다');
    const release = server.hold('GET /api/deployments');
    await click('필터 초기화');
    await screen.findByText('불러오는 중');
    expect(screen.queryByText(/배포가 없습니다|배포한 적이 없습니다/)).toBeNull();
    release();
    await screen.findByRole('link', { name: '변경 1' });
  });

  test('더 읽는 사이 조건을 바꾸면 앞 조건의 배포가 새 목록에 섞이지 않는다', async () => {
    // 두 조건의 첫 쪽이 같은 배포에서 끝나게 한다.
    const target = many(25, { status: 'failed' });
    for (const { deployment: each } of server.history.slice(0, 5)) each.status = 'succeeded';
    open('/deployments');
    await screen.findByRole('link', { name: '변경 25' });
    const before = server.history[5]?.deployment.id;
    const release = server.hold(`GET /api/deployments?before=${before}`);
    await click('더 보기');
    await choose('상태', '실패');
    await waitFor(() => expect(subjects()).toEqual(numbered(25, 6)));
    release();
    await act(async () => {});
    expect(subjects()).toEqual(numbered(25, 6));
    expect(target.last_deployment?.status).toBe('failed');
  });
});

describe('배포 상세', () => {
  beforeEach(() => {
    server.me = me('approved');
  });

  const redeployButton = () => screen.queryByRole('button', { name: '다시 배포' });
  /** 정보 칸에서 그 이름의 값. */
  const fact = (label: string) => screen.getByText(label, { selector: 'dt' }).nextSibling;

  test('경로, 제목과 상태, 앱·커밋·브랜치·시작 방식·시작 시각·소요 시간이 보인다', async () => {
    await openDetail({
      last_deployment: deployment({
        trigger: 'deploy_latest',
        commit_sha: 'abcdef1234567',
        commit_message: '핸들러 이름 바꾸기\n\n자세한 설명',
        started_at: '2026-12-18T02:00:00Z',
        finished_at: '2026-12-18T02:01:12Z',
      }),
    });
    await heading('핸들러 이름 바꾸기');
    const path = within(screen.getByRole('navigation', { name: '경로' }));
    expect(path.getByRole('link', { name: '배포 이력' }).getAttribute('href')).toBe('/deployments');
    expect(path.getByText('my-app')).toBeTruthy();
    expect(path.queryByRole('link', { current: 'page' })).toBeNull();
    expect(titleLine().getByText('성공')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'my-app' }).getAttribute('href')).toBe('/app/my-app');
    expect(screen.getByRole('link', { name: /^abcdef1/ }).getAttribute('href')).toBe(
      'https://github.com/haneul-dev/my-app/commit/abcdef1234567',
    );
    expect(fact('커밋')?.textContent).toMatch(/main$/);
    expect(fact('시작 방식')?.textContent).toBe('최신 커밋 배포');
    expect(fact('시작 시각')?.textContent).toBe(shownTime('2026-12-18T02:00:00Z'));
    expect(fact('소요 시간')?.textContent).toBe('1분 12초');
    expect(screen.getByRole('link', { name: 'Deployments' }).ariaCurrent).toBe('page');
  });

  test.each([
    ['push', '자동 배포'],
    ['app_create', '첫 배포'],
    ['redeploy', '다시 배포'],
    ['rollback', '롤백'],
    ['auto_deploy_resume', '자동 배포 재개'],
    ['restore', '관리자 재개'],
  ] as const)('시작 방식 %s는 "%s"로 보인다', async (trigger, shown) => {
    await openDetail({ last_deployment: deployment({ trigger }) });
    expect(fact('시작 방식')?.textContent).toBe(shown);
  });

  test('값이 일부 없는 예전 기록도 보인다', async () => {
    await openDetail({
      last_deployment: deployment({
        trigger: '' as never,
        status: 'canceled',
        commit_sha: '',
        commit_message: undefined,
        started_at: null,
        finished_at: null,
        created_at: '2026-12-18T02:00:00Z',
      }),
    });
    await heading('커밋 없음');
    expect(screen.getByText('취소됨')).toBeTruthy();
    expect(screen.queryByText('시작 방식')).toBeNull();
    expect(screen.queryByText('소요 시간')).toBeNull();
    expect(fact('요청 시각')?.textContent).toBe(shownTime('2026-12-18T02:00:00Z'));
    expect(screen.queryByRole('region', { name: '빌드 로그' })).toBeNull();
  });

  const NOTICE = '이전 버전(1111111)은 계속 서비스 중입니다.';
  const serving = { serving_version: { commit_sha: '1111111aaaa' } };

  test('실패한 배포에는 계속 서비스 중인 커밋이 보인다', async () => {
    await openDetail({ ...serving, last_deployment: failed('build_failed') });
    expect(screen.getByText('빌드에 실패했습니다')).toBeTruthy();
    expect(screen.getByText((text) => text.startsWith(NOTICE))).toBeTruthy();
  });

  test.each([
    ['서비스한 적이 없는 앱', { serving: false, serving_version: null }],
    ['일시 중지된 앱', { state: 'down', serving: false }],
    ['서비스 상태를 확인하는 앱', { serving: false, service_state: 'checking' }],
  ] as const)('%s의 실패에는 서비스 중이라는 안내가 없다', async (_, more) => {
    await openDetail({ ...more, last_deployment: failed('build_failed') });
    expect(screen.getByText('빌드에 실패했습니다')).toBeTruthy();
    expect(screen.queryByText(/서비스 중입니다/)).toBeNull();
  });

  test('성공한 배포는 상태만 보인다', async () => {
    await openDetail();
    expect(screen.queryByText(/서비스 중입니다/)).toBeNull();
    expect(document.querySelector('.astryx-banner')).toBeNull();
  });

  test('마지막이 아닌 실패에는 지금 서비스 중인 버전을 알리고, 다시 배포를 권하지 않는다', async () => {
    const target = app('my-app', 'haneul-dev/my-app', 'main', {
      ...serving,
      last_deployment: null,
    });
    const old = failed('github_unavailable');
    server.apps = [target];
    server.record(target, old);
    target.last_deployment = deployment();
    open(`/deployments/${old.id}`);
    await shownDetail();
    expect(screen.getByText('지금은 1111111 버전이 서비스 중입니다.')).toBeTruthy();
    expect(screen.queryByText(/눌러 주세요/)).toBeNull();
    expect(redeployButton()).toBeNull();
  });

  const OUTPUT = [
    '#10 [builder 5/5] RUN go build -o /app .',
    '#10 1.105 ./main.go:14:2: undefined: handler',
    '#10 ERROR: process did not finish',
    'The command returned a non-zero code: 1',
    'process "go build" did not complete successfully: exit code: 1',
    'npm Error: missing script',
    '',
  ].join('\n');

  const withClipboard = (writeText: (text: string) => Promise<void>) =>
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  afterEach(() => {
    Reflect.deleteProperty(navigator, 'clipboard');
  });

  test('빌드 출력은 줄 번호와 함께 보이고, 오류가 든 줄을 강조하고, 그대로 복사한다', async () => {
    const writeText = vi.fn(async () => {});
    withClipboard(writeText);
    await openDetail({ last_deployment: failed('build_failed', { output: OUTPUT }) });
    expect(screen.getByText(/아래 빌드 로그에서 원인을 확인하고/)).toBeTruthy();
    const log = within(screen.getByRole('region', { name: '빌드 로그' }));
    const lines = log.getAllByRole('listitem');
    expect(lines.map((line) => line.textContent)).toEqual(
      OUTPUT.trimEnd()
        .split('\n')
        .map((line, i) => `${i + 1}${line}`),
    );
    expect(lines.map((line) => line.querySelector('mark') !== null)).toEqual([
      false,
      false,
      true,
      true,
      true,
      true,
    ]);
    fireEvent.click(log.getByRole('button', { name: '로그 복사' }));
    await screen.findByText('로그를 복사했습니다.');
    expect(writeText).toHaveBeenCalledWith(OUTPUT);
  });

  // 가리기는 서버가 한다. 화면은 받은 빌드 출력을 그대로 보이고, 응답의 다른 값은 내보이지 않는다.
  const SECRETS = [
    'AKIAIOSFODNN7EXAMPLE', // gitleaks:allow 가리기 시험용 가짜 값
    '123456789012.dkr.ecr.ap-northeast-2.amazonaws.com',
    '10.0.12.34',
  ];
  test.each([
    [
      '로컬 Docker',
      [
        '#7 [3/4] RUN npm run build',
        '#7 0.512 npm error fetch http://[redacted]:8080/pkg',
        '#7 ERROR: process "npm run build" did not complete successfully: exit code: 1',
      ].join('\n'),
    ],
    [
      'CodeBuild',
      [
        'Step 2/3 : RUN ./push.sh',
        'AWS_ACCESS_KEY_ID=[redacted]',
        'pushing [registry]/liftoff-apps:1',
        "The command '/bin/sh -c ./push.sh' returned a non-zero code: 1",
      ].join('\n'),
    ],
  ])(
    '%s의 가린 출력은 화면과 복사 결과에 그대로 나오고, 원문 값은 어디에도 없다',
    async (_, output) => {
      const writeText = vi.fn(async (_text: string) => {});
      withClipboard(writeText);
      const last = Object.assign(failed('build_failed', { output }), {
        failure_reason: `docker build failed: ${SECRETS.join(' ')}`,
      });
      const { router } = await openDetail({ last_deployment: last });
      const leaked = () => SECRETS.filter((each) => document.body.innerHTML.includes(each));
      const log = within(screen.getByRole('region', { name: '빌드 로그' }));
      expect(log.getAllByRole('listitem').map((line) => line.textContent)).toEqual(
        output.split('\n').map((line, i) => `${i + 1}${line}`),
      );
      await click('로그 복사');
      await screen.findByText('로그를 복사했습니다.');
      expect(writeText.mock.calls).toEqual([[output]]);
      expect(leaked()).toEqual([]);
      await act(() => router.navigate('/deployments'));
      await screen.findByRole('table');
      await screen.findByRole('link', { name: '첫 화면 문구 수정' });
      expect(leaked()).toEqual([]);
      await act(() => router.navigate('/app/my-app'));
      await recentSection();
      expect(leaked()).toEqual([]);
    },
  );

  test('복사하지 못하면 알린다', async () => {
    withClipboard(() => Promise.reject(new Error('denied')));
    await openDetail({ last_deployment: failed('build_failed', { output: 'npm error' }) });
    await click('로그 복사');
    await screen.findByText('로그를 복사하지 못했습니다. 다시 시도해 주세요.');
  });

  test('다시 배포를 누르면 그 배포로 요청하고 새 배포의 상세로 간다', async () => {
    const { target, router } = await openDetail({
      last_deployment: deployment({ status: 'failed', commit_message: '다시 해 보기' }),
    });
    const source = target.last_deployment?.id;
    await click('다시 배포');
    await screen.findByText('배포를 요청했습니다.');
    expect(server.requests).toContain(
      `POST /api/apps/my-app/deployments/${source}/redeploy?id=${target.id}`,
    );
    await waitFor(() => expect(titleLine().getByText('대기 중')).toBeTruthy());
    expect(router.state.location.pathname).toBe(`/deployments/${target.last_deployment?.id}`);
  });

  test.each([
    ['진행 중인 배포', 'approved', { last_deployment: { status: 'running', redeployable: false } }],
    ['커밋이 없는 배포', 'approved', { last_deployment: { commit_sha: '', redeployable: false } }],
    ['승인이 취소된 주인', 'revoked', {}],
    ['일시 중지하는 중인 앱', 'approved', { state: 'taking_down' }],
    ['일시 중지된 앱', 'approved', { state: 'down' }],
    ['삭제 중인 앱', 'approved', { state: 'deleting' }],
  ] as const)('%s에는 다시 배포가 없다', async (_, state, more) => {
    server.me = me(state);
    const { last_deployment: last, ...rest } = { last_deployment: {}, ...more };
    await openDetail({ ...rest, last_deployment: deployment(last) });
    expect(redeployButton()).toBeNull();
  });

  test('앱의 마지막 배포가 더 새것이면 다시 배포와 마지막 배포의 안내가 없다', async () => {
    const target = app('my-app', 'haneul-dev/my-app', 'main', {
      last_deployment: failed('github_unavailable'),
    });
    server.apps = [target];
    // 상세를 읽은 뒤, 앱을 읽기 전에 새 배포가 들어왔다.
    server.override.set('GET /api/apps/my-app', () => ({
      status: 200,
      body: { ...target, last_deployment: deployment(), ...server.context() },
    }));
    open(`/deployments/${target.last_deployment?.id}`);
    await shownDetail();
    expect(redeployButton()).toBeNull();
    expect(page().queryByText(/눌러 주세요|이전 버전/)).toBeNull();
  });

  test('빌드 시간을 다 썼으면 다시 배포가 없다', async () => {
    exhaust();
    await openDetail();
    expect(redeployButton()).toBeNull();
  });

  test('관리자는 승인 상태와 상관없이 다시 배포할 수 있다', async () => {
    server.me = me('revoked', true);
    await openDetail();
    expect(redeployButton()).not.toBeNull();
  });

  test('409로 거절되면 이유를 알리고 다시 읽는다', async () => {
    const { target } = await openDetail();
    server.fail(
      `POST /api/apps/my-app/deployments/${target.last_deployment?.id}/redeploy`,
      409,
      'not_redeployable',
    );
    // 그사이 새 배포가 들어왔다.
    const click409 = await button('다시 배포');
    push(target, { status: 'running', redeployable: false });
    fireEvent.click(click409);
    await screen.findByText('이 배포는 다시 배포할 수 없습니다.');
    await waitFor(() => expect(redeployButton()).toBeNull());
  });

  test('429로 거절되면 초기화 시각을 알리고 다시 읽는다', async () => {
    await openDetail();
    exhaust();
    await click('다시 배포');
    await screen.findByText(/^빌드 시간을 모두 썼습니다\. .+에 초기화됩니다\.$/);
    await waitFor(() => expect(redeployButton()).toBeNull());
  });

  test('화면을 열어 두면 진행 상태와 결과가 새로고침 없이 반영된다', async () => {
    vi.useFakeTimers();
    const { target } = await openDetail({
      last_deployment: deployment({ status: 'running', redeployable: false }),
    });
    expect(screen.getByText('배포 중')).toBeTruthy();
    if (target.last_deployment) {
      Object.assign(target.last_deployment, {
        status: 'failed',
        redeployable: true,
        reason: { code: 'build_failed', detail: { output: 'npm error' } },
      });
    }
    await advance(10_000);
    expect(titleLine().getByText('실패')).toBeTruthy();
    expect(screen.getByRole('region', { name: '빌드 로그' })).toBeTruthy();
    expect(redeployButton()).not.toBeNull();
  });

  test.each(['999999', 'abc'])('없거나 남의 배포(%s)는 찾을 수 없다고 알린다', async (id) => {
    const router = open(`/deployments/${id}`);
    await screen.findByText('배포 이력을 찾을 수 없습니다');
    fireEvent.click(screen.getByRole('link', { name: '배포 이력으로' }));
    await heading('배포 이력');
    expect(router.state.location.pathname).toBe('/deployments');
  });

  test('불러오지 못하면 다시 시도할 수 있다', async () => {
    const target = many(1);
    const id = target.last_deployment?.id;
    server.fail(`GET /api/deployments/${id}`, 500);
    open(`/deployments/${id}`);
    await screen.findByText('배포를 불러오지 못했습니다');
    server.override.clear();
    await click('다시 시도');
    await heading('변경 1');
  });
});

describe.each([
  ['앱 화면', '/app/blog'],
  ['배포 이력', '/deployments'],
])('%s의 배포 시각', (_, path) => {
  test.each([
    ['10분 빨라도', -600_000],
    ['10분 늦어도', 600_000],
  ])('기기의 시계가 %s 서버의 시계로 지난 시간을 보인다', async (_, clockAhead) => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
    server.me = me('approved');
    server.clockAhead = clockAhead;
    many(1, { created_at: new Date(NOW_MS + clockAhead - 210_000).toISOString() });
    open(path);
    expect(await screen.findByText('3분 전')).toBeTruthy();
  });
});

describe('진행 중인 배포의 지난 시간', () => {
  beforeEach(() => {
    server.me = me('approved');
    vi.useFakeTimers();
    vi.setSystemTime(NOW_MS);
  });

  /** 서버 시계로 `seconds`초 전에 시작한 배포를 앱의 마지막 배포로 둔다. */
  const start = (seconds: number, status: DeploymentStatus = 'running') => {
    const started = new Date(NOW_MS + server.clockAhead - seconds * 1000).toISOString();
    const last = deployment({
      status,
      created_at: started,
      started_at: status === 'queued' ? null : started,
      finished_at: null,
    });
    server.apps = [app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: last })];
    server.stages.set(last.id, [
      { name: 'source', status: 'running', started_at: started, finished_at: null },
      { name: 'build', status: 'waiting', started_at: null, finished_at: null },
    ]);
    return last;
  };
  /** 화면에 보이는 "N초"들. */
  const seconds = () =>
    screen.queryAllByText(/^(\d+분|\d+초|\d+분 \d+초)$/).map((each) => {
      const [, minutes = '0', rest = '0'] =
        /^(?:(\d+)분 ?)?(?:(\d+)초)?$/.exec(each.textContent) ?? [];
      return Number(minutes) * 60 + Number(rest);
    });

  test.each([
    ['배포 이력', () => '/deployments', 1],
    ['배포 상세', (id: number) => `/deployments/${id}`, 2],
  ])('%s에서 1초마다 늘고, 스크린 리더는 읽지 않는다', async (_, path, count) => {
    open(path(start(42).id));
    await waitFor(() => expect(seconds()).toEqual(Array(count).fill(42)));
    for (const each of screen.getAllByText('42초')) {
      expect(each.closest('[aria-hidden="true"]')).toBeTruthy();
    }
    await advance(1000);
    expect(seconds()).toEqual(Array(count).fill(43));
    await advance(20_000);
    expect(seconds()).toEqual(Array(count).fill(63));
  });

  test.each([
    ['10분 빨라도', -600_000],
    ['10분 늦어도', 600_000],
  ])('기기의 시계가 %s 서버가 시작했다고 한 때부터 센다', async (_, clockAhead) => {
    server.clockAhead = clockAhead;
    open(`/deployments/${start(42).id}`);
    await screen.findByRole('heading', { name: '진행 단계' });
    // 응답의 시각이 초 단위라 1초까지는 다를 수 있다.
    const before = seconds();
    expect(before).toHaveLength(2);
    for (const each of before) expect(Math.abs(each - 42)).toBeLessThanOrEqual(1);
    await advance(3000);
    expect(seconds()).toEqual(before.map((each) => each + 3));
  });

  test('시작 시각이 조금 앞서 있어도 0초보다 작지 않다', async () => {
    open(`/deployments/${start(-0.9).id}`);
    await waitFor(() => expect(seconds()).toEqual([0, 0]));
  });

  test('확인 중에도 처음 시작한 때부터 이어서 세고, 끝나면 소요 시간으로 멈춘다', async () => {
    const last = start(42, 'verifying');
    server.stages.clear();
    open(`/deployments/${last.id}`);
    await waitFor(() => expect(seconds()).toEqual([42]));
    Object.assign(last, {
      status: 'succeeded',
      finished_at: new Date(NOW_MS + 3000).toISOString(),
    });
    await advance(5000);
    const took = screen.getByText('소요 시간', { selector: 'dt' }).parentElement as HTMLElement;
    expect(within(took).getByText('45초').closest('[aria-hidden]')).toBeNull();
    await advance(5000);
    expect(within(took).getByText('45초')).toBeTruthy();
  });

  test.each([
    ['queued', '대기 중', false],
    ['running', '배포 중', true],
    ['verifying', '확인 중', true],
  ] as const)('%s: 서버가 처리하는 동안에만 도는 표시를 보인다', async (status, label, moves) => {
    start(42, status);
    open('/deployments');
    expect((await screen.findByText(label)).hasAttribute('data-moving')).toBe(moves);
  });

  test.each(['/', '/deployments'])('%s: 대기 중이면 시간을 보이지 않는다', async (path) => {
    start(42, 'queued');
    open(path);
    await screen.findByText('대기 중');
    expect(seconds()).toEqual([]);
  });
});

describe('배포 상세의 단계와 로그', () => {
  beforeEach(() => {
    server.me = me('approved');
  });
  afterEach(() => {
    Reflect.deleteProperty(navigator, 'clipboard');
  });

  const at = (second: number) => `2026-12-18T02:00:${String(second).padStart(2, '0')}Z`;
  const stage = (
    name: 'source' | 'build' | 'deploy',
    status: DeploymentStage['status'],
    from: number | null = null,
    to: number | null = null,
  ): DeploymentStage => ({
    name,
    status,
    started_at: from === null ? null : at(from),
    finished_at: to === null ? null : at(to),
  });
  const FAILED_BUILD = [
    stage('source', 'succeeded', 0, 3),
    stage('build', 'failed', 3, 45),
    stage('deploy', 'skipped'),
  ];
  const RUNNING_BUILD = [
    stage('source', 'succeeded', 0, 3),
    stage('build', 'running', 3),
    stage('deploy', 'waiting'),
  ];

  /** 그 배포의 상세를 연다. `prepare`로 서버에 단계와 로그를 둔다. */
  const openStages = async (
    last: ReturnType<typeof deployment>,
    stages: DeploymentStage[],
    prepare: (id: number) => void = () => {},
  ) => {
    const target = app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: last });
    server.apps = [target];
    server.stages.set(last.id, stages);
    prepare(last.id);
    open(`/deployments/${last.id}`);
    await shownDetail();
    return last;
  };
  const running = () => deployment({ status: 'running', redeployable: false, finished_at: null });
  // 단계를 펼치고 접는 머리글이다. 이름이 같은 말로 시작하는 복사 버튼("빌드 로그 복사")은 뺀다.
  const header = (name: string) =>
    screen.getByRole('button', { name: new RegExp(`^${name}(?! 로그 복사)`) });
  const part = (name: string) => within(screen.getByRole('region', { name: `${name} 단계` }));
  const lineTexts = (name: string) =>
    part(name)
      .queryAllByRole('listitem')
      .map((line) => line.textContent);
  const clipboard = () => {
    const writeText = vi.fn(async (_text: string) => {});
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    return writeText;
  };

  test('단계가 순서대로 상태와 함께 보이고, 실행한 단계에만 소요 시간이 있다', async () => {
    await openStages(failed('build_failed'), FAILED_BUILD);
    const rows = screen.getAllByRole('region', { name: /^(소스 가져오기|빌드|배포) 단계$/ });
    expect(rows.map((row) => row.getAttribute('aria-label'))).toEqual([
      '소스 가져오기 단계',
      '빌드 단계',
      '배포 단계',
    ]);
    expect(part('소스 가져오기').getByText('성공')).toBeTruthy();
    expect(part('소스 가져오기').getByText('3초')).toBeTruthy();
    expect(part('빌드').getByText('실패')).toBeTruthy();
    expect(part('빌드').getByText('42초')).toBeTruthy();
    expect(part('배포').getByText('건너뜀')).toBeTruthy();
  });

  test.each([
    ['waiting', '대기 중'],
    ['running', '진행 중'],
    ['verifying', '확인 중'],
    ['canceled', '취소됨'],
  ] as const)('단계 상태 %s는 "%s"로 보인다', async (state, shown) => {
    await openStages(running(), [stage('deploy', state)]);
    expect(part('배포').getByText(shown)).toBeTruthy();
  });

  test('단계를 펼치면 그 단계의 로그가 서버 줄 번호와 함께 보인다', async () => {
    await openStages(deployment(), [stage('source', 'succeeded', 0, 3)], (id) => {
      server.log(id, 'source', ['Cloning into repo', 'HEAD is now at 3f9c1ab']);
      server.log(id, 'build', ['#1 load Dockerfile'], { complete: true });
    });
    expect(lineTexts('소스 가져오기')).toEqual([]);
    fireEvent.click(header('소스 가져오기'));
    await waitFor(() =>
      expect(lineTexts('소스 가져오기')).toEqual(['1Cloning into repo', '2HEAD is now at 3f9c1ab']),
    );
  });

  test('진행 중인 빌드는 펼친 채 새 줄을 겹치지 않게 이어 붙이고, 로그가 끝나면 다시 받지 않는다', async () => {
    vi.useFakeTimers();
    const last = running();
    await openStages(last, RUNNING_BUILD, (id) => server.log(id, 'build', ['step 1']));
    await advance(100);
    expect(lineTexts('빌드')).toEqual(['1step 1']);
    server.log(last.id, 'build', ['step 2']);
    await advance(10_000);
    expect(lineTexts('빌드')).toEqual(['1step 1', '2step 2']);
    await advance(10_000);
    expect(lineTexts('빌드')).toEqual(['1step 1', '2step 2']);

    server.log(last.id, 'build', ['done'], { complete: true });
    Object.assign(last, { status: 'succeeded', finished_at: NOW_AT });
    server.stages.set(last.id, [stage('build', 'succeeded', 3, 20)]);
    await advance(10_000);
    expect(part('빌드').getByText('성공')).toBeTruthy();
    expect(part('빌드').getByText('17초')).toBeTruthy();
    // 읽던 단계는 끝나도 접히지 않는다.
    expect(lineTexts('빌드')).toEqual(['1step 1', '2step 2', '3done']);
    server.log(last.id, 'build', ['late']);
    await advance(60_000);
    expect(lineTexts('빌드')).toHaveLength(3);
  });

  test('나눠 받는 로그는 이어서 모두 받는다', async () => {
    server.logPage = 1;
    await openStages(failed('build_failed'), FAILED_BUILD, (id) => {
      for (const line of ['a', 'b', 'c']) server.log(id, 'build', [line], { complete: true });
    });
    await waitFor(() => expect(lineTexts('빌드')).toEqual(['1a', '2b', '3c']));
  });

  test('다시 빌드해 세대가 바뀌면 새 로그로 바꾼다', async () => {
    vi.useFakeTimers();
    const last = running();
    await openStages(last, RUNNING_BUILD, (id) => server.log(id, 'build', ['old 1', 'old 2']));
    await advance(100);
    expect(lineTexts('빌드')).toHaveLength(2);
    server.buildLogs.delete(last.id);
    server.log(last.id, 'build', ['new 1']);
    server.log(last.id, 'build', ['new 2']);
    const next = server.buildLogs.get(last.id);
    if (next) next.generation = 2;
    await advance(10_000);
    expect(lineTexts('빌드')).toEqual(['1new 1', '2new 2']);
  });

  const many = (count: number) => Array.from({ length: count }, (_, i) => `line ${i + 1}`);

  test('실패한 단계는 펼쳐 열리고, 첫 오류로 이동하면 그 줄이 강조되어 보인다', async () => {
    const lines = many(300);
    lines[9] = 'npm ERR! first error';
    lines[199] = 'error: second';
    await openStages(failed('build_failed'), FAILED_BUILD, (id) =>
      server.log(id, 'build', lines, { complete: true }),
    );
    await waitFor(() => expect(lineTexts('빌드')).toContain('300line 300'));
    expect(lineTexts('빌드')).not.toContain('10npm ERR! first error');
    fireEvent.click(part('빌드').getByRole('button', { name: '첫 오류로 이동' }));
    await waitFor(() => expect(lineTexts('빌드')).toContain('10npm ERR! first error'));
    const found = part('빌드').getByText('npm ERR! first error');
    expect(found.tagName).toBe('MARK');
    // 오류 줄이 있으면 이유는 단계 안에 다시 쓰지 않는다.
    expect(screen.getAllByText('빌드에 실패했습니다')).toHaveLength(1);
    expect(part('빌드').queryByText('빌드에 실패했습니다')).toBeNull();
  });

  test('4MB 로그를 펼쳐도 보이는 줄만 그린다', async () => {
    const lines = Array.from({ length: 50_000 }, (_, i) => `${i} ${'x'.repeat(74)}`);
    await openStages(failed('build_failed'), FAILED_BUILD, (id) =>
      server.log(id, 'build', lines, { complete: true }),
    );
    await waitFor(() => expect(lineTexts('빌드').length).toBeGreaterThan(0));
    expect(lineTexts('빌드').length).toBeLessThan(200);
  });

  test.each([
    ['조용히 끝난 빌드', failed('build_failed'), FAILED_BUILD, '빌드', '빌드에 실패했습니다'],
    [
      '시간 초과',
      failed('build_timeout', { timeout_seconds: 600 }),
      FAILED_BUILD,
      '빌드',
      '빌드 제한 시간을 초과했습니다',
    ],
    [
      '배포 단계 실패',
      failed('start_failed'),
      [stage('build', 'succeeded', 3, 45), stage('deploy', 'failed', 45, 50)],
      '배포',
      '앱을 시작하지 못했습니다',
    ],
  ])('%s는 실패한 단계에 이유가 보이고 복사할 수 있다', async (_, last, stages, name, title) => {
    const writeText = clipboard();
    await openStages({ ...last, id: deployment().id }, stages, (id) =>
      server.log(id, 'build', ['step 1'], { complete: true }),
    );
    await waitFor(() => expect(part(name).getByText(title)).toBeTruthy());
    expect(screen.getAllByText(title)).toHaveLength(1);
    fireEvent.click(part(name).getByRole('button', { name: '실패 이유 복사' }));
    await screen.findByText('실패 이유를 복사했습니다.');
    expect(writeText.mock.calls[0]?.[0]).toContain(title);
  });

  test('빌드 전 검사에서 실패하면 모두 건너뜀이고 이유가 보인다', async () => {
    await openStages(failed('github_unavailable'), [
      stage('source', 'skipped'),
      stage('build', 'skipped'),
      stage('deploy', 'skipped'),
    ]);
    expect(screen.getByText('GitHub를 확인하지 못했습니다')).toBeTruthy();
    expect(screen.getAllByText('건너뜀')).toHaveLength(3);
    expect(screen.queryByRole('button', { name: /로그 복사/ })).toBeNull();
  });

  test('단계의 로그와 전체 로그를 복사하고, 생략한 앞부분도 표시한다', async () => {
    const writeText = clipboard();
    await openStages(failed('build_failed'), FAILED_BUILD, (id) => {
      server.log(id, 'source', ['cloned']);
      server.log(id, 'build', ['  step 1', '', 'error: boom'], { complete: true });
    });
    await waitFor(() => expect(lineTexts('빌드')).toHaveLength(3));
    fireEvent.click(part('빌드').getByRole('button', { name: '빌드 로그 복사' }));
    await screen.findByText('로그를 복사했습니다.');
    expect(writeText).toHaveBeenLastCalledWith('  step 1\n\nerror: boom');
    fireEvent.click(header('소스 가져오기'));
    fireEvent.click(part('소스 가져오기').getByRole('button', { name: '소스 로그 복사' }));
    await waitFor(() => expect(writeText).toHaveBeenLastCalledWith('cloned'));
    await click('전체 로그 복사');
    await waitFor(() =>
      expect(writeText).toHaveBeenLastCalledWith(
        '=== 소스 가져오기 ===\ncloned\n\n=== 빌드 ===\n  step 1\n\nerror: boom',
      ),
    );
  });

  test('앞부분을 버린 로그는 원래 줄 번호를 쓰고 생략을 화면과 복사에 알린다', async () => {
    const writeText = clipboard();
    await openStages(failed('build_failed'), FAILED_BUILD, (id) => {
      server.buildLogs.set(id, {
        generation: 1,
        complete: true,
        chunks: [{ seq: 7, stage: 'build', first_line: 501, text: 'kept 1\nkept 2' }],
      });
      server.logs.set(id, { state: 'stored', missing: false, trimmed_before_line: 501 });
    });
    await waitFor(() =>
      expect(lineTexts('빌드')).toEqual(['1~500번 줄은 생략했습니다', '501kept 1', '502kept 2']),
    );
    expect(part('소스 가져오기').queryByRole('button', { name: '소스 로그 복사' })).toBeNull();
    fireEvent.click(part('빌드').getByRole('button', { name: '빌드 로그 복사' }));
    await screen.findByText('로그를 복사했습니다.');
    expect(writeText).toHaveBeenLastCalledWith('1~500번 줄은 생략했습니다\nkept 1\nkept 2');
  });

  test('일부를 받지 못한 로그는 그렇다고 알린다', async () => {
    await openStages(deployment(), [stage('build', 'succeeded', 3, 9)], (id) => {
      server.log(id, 'build', ['ok'], { complete: true });
      server.logs.set(id, { state: 'stored', missing: true, trimmed_before_line: null });
    });
    expect(screen.getByText('로그 일부를 받지 못했습니다.')).toBeTruthy();
    expect(screen.queryByText(/보관 기간/)).toBeNull();
  });

  test('보관 기간이 지난 배포는 안내와 실패 이유가 보인다', async () => {
    await openStages(failed('build_failed'), FAILED_BUILD, (id) =>
      server.logs.set(id, { state: 'expired', missing: false, trimmed_before_line: null }),
    );
    expect(screen.getByText('로그 보관 기간(30일)이 지나 로그를 볼 수 없습니다.')).toBeTruthy();
    expect(part('빌드').getByText('빌드에 실패했습니다')).toBeTruthy();
    expect(screen.queryByText(/받지 못했습니다/)).toBeNull();
  });

  test('단계 로그가 없던 때의 배포는 저장된 출력 끝부분을 보인다', async () => {
    await openStages(failed('build_failed', { output: 'npm error' }), FAILED_BUILD);
    expect(
      within(screen.getByRole('region', { name: '빌드 로그' })).getByRole('listitem').textContent,
    ).toBe('1npm error');
    expect(part('빌드').getByText('실패')).toBeTruthy();
    expect(part('빌드').getByText('42초')).toBeTruthy();
    expect(screen.queryByText(/보관 기간|받지 못했습니다/)).toBeNull();
  });

  test('로그를 불러오지 못하면 다시 시도할 수 있다', async () => {
    const last = failed('build_failed');
    server.fail(`GET /api/deployments/${last.id}/logs`, 500);
    await openStages(last, FAILED_BUILD, (id) =>
      server.log(id, 'build', ['error: x'], { complete: true }),
    );
    await waitFor(() => expect(part('빌드').getByText('로그를 불러오지 못했습니다.')).toBeTruthy());
    server.override.clear();
    fireEvent.click(part('빌드').getByRole('button', { name: '다시 시도' }));
    await waitFor(() => expect(lineTexts('빌드')).toEqual(['1error: x']));
  });

  test('열어 둔 사이에 보관 기간이 지나면 받았던 로그를 더 보이지도 복사하지도 않는다', async () => {
    vi.useFakeTimers();
    const last = failed('build_failed');
    await openStages(last, FAILED_BUILD, (id) =>
      server.log(id, 'build', ['error: kept'], { complete: true }),
    );
    await advance(100);
    expect(lineTexts('빌드')).toEqual(['1error: kept']);
    server.logs.set(last.id, { state: 'expired', missing: false, trimmed_before_line: null });
    await advance(10_000);
    expect(screen.getByText('로그 보관 기간(30일)이 지나 로그를 볼 수 없습니다.')).toBeTruthy();
    expect(screen.queryByText('error: kept')).toBeNull();
    expect(screen.queryByRole('button', { name: /로그 복사/ })).toBeNull();
    expect(part('빌드').getByText('빌드에 실패했습니다')).toBeTruthy();
  });

  test('조각 끝의 빈 줄도 그대로 보이고 복사한다', async () => {
    const writeText = clipboard();
    await openStages(failed('build_failed'), FAILED_BUILD, (id) => {
      server.log(id, 'build', ['a', '']);
      server.log(id, 'build', ['c'], { complete: true });
    });
    await waitFor(() => expect(lineTexts('빌드')).toEqual(['1a', '2', '3c']));
    fireEvent.click(part('빌드').getByRole('button', { name: '빌드 로그 복사' }));
    await screen.findByText('로그를 복사했습니다.');
    expect(writeText).toHaveBeenLastCalledWith('a\n\nc');
  });

  test('처음부터 로그를 불러오지 못해도 실패 이유를 보고 복사할 수 있다', async () => {
    const writeText = clipboard();
    const last = failed('build_failed');
    server.fail(`GET /api/deployments/${last.id}/logs`, 500);
    await openStages(last, FAILED_BUILD, (id) =>
      server.log(id, 'build', ['error: x'], { complete: true }),
    );
    await waitFor(() => expect(part('빌드').getByText('빌드에 실패했습니다')).toBeTruthy());
    expect(screen.getAllByText('빌드에 실패했습니다')).toHaveLength(1);
    fireEvent.click(part('빌드').getByRole('button', { name: '실패 이유 복사' }));
    await screen.findByText('실패 이유를 복사했습니다.');
    expect(writeText.mock.calls[0]?.[0]).toContain('빌드에 실패했습니다');
  });

  test('첫 오류로 이동하면 원래 줄 번호가 이름에 있는 그 줄로 초점이 간다', async () => {
    const lines = many(300);
    lines[9] = 'npm ERR! first error';
    await openStages(failed('build_failed'), FAILED_BUILD, (id) =>
      server.log(id, 'build', lines, { complete: true }),
    );
    await waitFor(() => expect(lineTexts('빌드')).toContain('300line 300'));
    fireEvent.click(part('빌드').getByRole('button', { name: '첫 오류로 이동' }));
    await waitFor(() =>
      expect(document.activeElement).toBe(
        part('빌드').getByRole('listitem', { name: '10번 줄: npm ERR! first error' }),
      ),
    );
  });

  test('진행 중에 접은 단계는 실패하면 한 번 펼치고, 다시 접으면 접어 둔다', async () => {
    vi.useFakeTimers();
    const last = running();
    await openStages(last, RUNNING_BUILD, (id) => server.log(id, 'build', ['step 1']));
    await advance(100);
    fireEvent.click(header('빌드'));
    expect(header('빌드').getAttribute('aria-expanded')).toBe('false');
    // 접히는 움직임이 끝나면 로그는 화면에 없다.
    await advance(1000);
    expect(lineTexts('빌드')).toEqual([]);
    server.log(last.id, 'build', ['error: boom'], { complete: true });
    Object.assign(last, { status: 'failed', finished_at: NOW_AT });
    server.stages.set(last.id, FAILED_BUILD);
    await advance(10_000);
    expect(header('빌드').getAttribute('aria-expanded')).toBe('true');
    expect(lineTexts('빌드')).toEqual(['1step 1', '2error: boom']);
    fireEvent.click(header('빌드'));
    await advance(30_000);
    expect(header('빌드').getAttribute('aria-expanded')).toBe('false');
  });
});

describe('내 정보를 읽지 못했을 때', () => {
  const failure = () => heading('서버에 연결할 수 없습니다');

  beforeEach(() => {
    server.me = me('approved', true);
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: deployment({ id: 7001 }) }),
    ];
    server.users = Array.from({ length: 11 }, (_, i) => user(i + 1, `user-${i}`, 'approved'));
    server.fail('GET /api/me', 502);
  });

  test.each([
    ['/app/my-app?x=1', 'my-app'],
    ['/deployments?status=failed', '배포 이력'],
    ['/deployments/7001', '첫 화면 문구 수정'],
    ['/admin/users?status=approved&page=2', '사용자'],
    ['/admin/apps?filter=taken_down', '사용자 앱'],
    ['/apps/new', '저장소 가져오기'],
  ])('%s는 주소를 그대로 두고 알리며, 다시 시도하면 그 화면이 나온다', async (path, title) => {
    const router = open(path);
    const address = () => router.state.location.pathname + router.state.location.search;
    await failure();
    expect(screen.getByText('잠시 후 다시 시도해 주세요.').closest('[role="alert"]')).toBeTruthy();
    expect(address()).toBe(path);
    // 아직 읽지 못하면 그대로 남아 다시 누를 수 있다.
    const before = server.requests.length;
    await click('다시 시도');
    await waitFor(() => expect(server.requests.length).toBeGreaterThan(before));
    await failure();
    expect(address()).toBe(path);

    server.override.clear();
    await click('다시 시도');
    const shown = await heading(title);
    expect(address()).toBe(path);
    expect(screen.queryByText('서버에 연결할 수 없습니다')).toBeNull();
    // 누른 버튼이 사라지므로 초점을 새 제목으로 옮긴다.
    await waitFor(() => expect(document.activeElement).toBe(shown));
  });

  test('창으로 돌아왔을 때 연결되면 보려던 화면이 나온다', async () => {
    refetchOnWindowReturn();
    const router = open('/app/my-app');
    await failure();
    server.override.clear();
    comeBack();
    await heading('my-app');
    expect(router.state.location.pathname).toBe('/app/my-app');
  });

  test('다시 확인했더니 로그인이 끝나 있으면 로그인 화면으로 보낸다', async () => {
    const router = open('/deployments');
    await failure();
    server.override.clear();
    server.me = null;
    await click('다시 시도');
    await loginLink();
    expect(router.state.location.pathname).toBe('/login');
  });

  test('이미 읽은 뒤에 다시 읽지 못하면 보던 화면을 그대로 둔다', async () => {
    refetchOnWindowReturn();
    server.override.clear();
    open('/deployments');
    await screen.findByRole('link', { name: '첫 화면 문구 수정' });
    const asked = () => server.requests.filter((each) => each === 'GET /api/me').length;
    const before = asked();
    server.fail('GET /api/me', 502);
    comeBack();
    // 실패하면 한 번 더 시도한다.
    await waitFor(() => expect(asked()).toBe(before + 2));
    await heading('배포 이력');
    expect(screen.queryByText('서버에 연결할 수 없습니다')).toBeNull();
  });
});

describe('화면이 모르는 상태', () => {
  // 서버를 화면보다 먼저 출시하므로 옛 화면이 새 값을 받을 수 있다.
  const newStatus = 'preparing' as DeploymentStatus;
  const newState = 'moving' as AppState;
  const card = async (name: string) => within(await screen.findByRole('article', { name }));
  const count = (request: string) => server.requests.filter((each) => each === request).length;

  beforeEach(() => {
    server.me = me('approved', true);
  });

  test('앱 목록에서는 그 항목만 알 수 없다고 보이고 다른 앱은 그대로다', async () => {
    server.apps = [
      app('new-status', 'haneul-dev/a', 'main', {
        last_deployment: deployment({ status: newStatus }),
      }),
      app('new-state', 'haneul-dev/b', 'main', { state: newState }),
      app('my-app', 'haneul-dev/my-app'),
    ];
    open();
    const status = await card('new-status');
    expect(status.getByText('알 수 없음').dataset.tone).toBe('off');
    expect(status.getByText('서비스 중')).toBeTruthy();
    const state = await card('new-state');
    expect(state.getByText('알 수 없음').dataset.tone).toBe('off');
    expect(state.getByText('성공')).toBeTruthy();
    const known = await card('my-app');
    expect(known.getByText('서비스 중')).toBeTruthy();
    expect(known.getByText('성공')).toBeTruthy();
  });

  test.each([
    ['배포', { last_deployment: deployment({ status: newStatus }) }],
    ['앱', { state: newState }],
  ])('모르는 %s 상태는 끝났는지 알 수 없어 앱 목록을 계속 다시 읽는다', async (_, more) => {
    vi.useFakeTimers();
    server.apps = [app('my-app', 'haneul-dev/my-app', 'main', more)];
    open();
    await screen.findByText('알 수 없음');
    const before = count('GET /api/apps');
    await advance(5_000);
    expect(count('GET /api/apps')).toBe(before + 1);
    server.apps = [app('my-app', 'haneul-dev/my-app')];
    await advance(5_000);
    await screen.findByText('성공');
    expect(screen.queryByText('알 수 없음')).toBeNull();
  });

  test('앱 화면에서 앱과 마지막 배포의 상태만 알 수 없다고 보인다', async () => {
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', {
        state: newState,
        last_deployment: deployment({ status: newStatus }),
      }),
    ];
    open('/app/my-app');
    const last = await lastRow();
    expect(last.getByText('알 수 없음').dataset.tone).toBe('off');
    expect(last.getByText('첫 화면 문구 수정')).toBeTruthy();
    // 제목 옆에도 앱의 상태가 있다.
    expect(screen.getAllByText('알 수 없음')).toHaveLength(2);
    expect(screen.queryByText(/^서비스 중/)).toBeNull();
  });

  test('배포 이력에서는 그 행만 알 수 없다고 보인다', async () => {
    const target = app('my-app', 'haneul-dev/my-app');
    server.apps = [target];
    server.record(target, deployment({ id: 0, status: newStatus, commit_message: '새 상태' }));
    open('/deployments');
    const row = (await screen.findByRole('link', { name: '새 상태' })).closest('tr');
    expect(within(row as HTMLElement).getByText('알 수 없음').dataset.tone).toBe('off');
    expect(within(screen.getByRole('table')).getByText('성공')).toBeTruthy();
  });

  test('배포 상세에서는 배포와 단계의 상태만 알 수 없다고 보이고 이유와 로그는 그대로다', async () => {
    const last = deployment({ status: newStatus, reason: { code: 'superseded' } });
    server.stages.set(last.id, [
      { name: 'source', status: 'succeeded', started_at: null, finished_at: null },
      {
        name: 'build',
        status: 'packing' as StageStatus,
        started_at: null,
        finished_at: null,
      },
      { name: 'deploy', status: 'waiting', started_at: null, finished_at: null },
    ]);
    server.log(last.id, 'build', ['build line'], { complete: true });
    await openDetail({ last_deployment: last });
    expect(screen.getAllByText('알 수 없음').map((each) => each.dataset.tone)).toEqual([
      'off',
      'off',
    ]);
    expect(screen.getByText('새 배포 요청이 있어 건너뛰었습니다')).toBeTruthy();
    const build = within(await screen.findByRole('region', { name: '빌드 단계' }));
    expect(build.getByText('알 수 없음')).toBeTruthy();
    fireEvent.click(build.getByRole('button'));
    await screen.findByText('build line');
  });

  test.each([
    ['로그가 있으면 펼쳐 볼 수 있다', ['new line']],
    ['로그가 없으면 이름과 상태만 있다', []],
  ])('배포 상세에서 모르는 단계는 기타로 보이고 다른 단계는 그대로다. %s', async (_, lines) => {
    const newStage = 'scan' as DeploymentStage['name'];
    const last = failed('build_failed');
    server.stages.set(last.id, [
      { name: 'source', status: 'succeeded', started_at: null, finished_at: null },
      { name: newStage, status: 'succeeded', started_at: null, finished_at: null },
      { name: 'build', status: 'failed', started_at: null, finished_at: null },
      { name: 'deploy', status: 'skipped', started_at: null, finished_at: null },
    ]);
    if (lines.length) server.log(last.id, newStage as 'build', lines);
    server.log(last.id, 'build', ['ERROR: build line'], { complete: true });
    await openDetail({ last_deployment: last });
    await screen.findByText('ERROR: build line');
    const unknown = within(screen.getByRole('region', { name: '기타 단계' }));
    expect(unknown.getByText('성공')).toBeTruthy();
    expect(screen.getByRole('region', { name: '소스 가져오기 단계' })).toBeTruthy();
    expect(screen.getByRole('region', { name: '배포 단계' })).toBeTruthy();
    const header = unknown.queryByRole('button');
    expect(header !== null).toBe(lines.length > 0);
    if (!header) return;
    fireEvent.click(header);
    expect(unknown.getByText('new line')).toBeTruthy();
  });

  test('사용자 앱 관리에서는 그 앱만 알 수 없다고 보인다', async () => {
    server.adminApps = [
      adminApp('new-state', 'moon-dev', { state: newState }),
      adminApp('my-app', 'moon-dev'),
    ];
    open('/admin/apps');
    expect((await screen.findByText('알 수 없음')).dataset.tone).toBe('off');
    expect(screen.getByText('서비스 중')).toBeTruthy();
  });
});

describe('화면에서 난 오류', () => {
  beforeEach(() => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    server.me = me('approved', true);
  });

  test('머리글과 탭은 남기고 새로고침을 안내하며, 다른 탭으로 옮길 수 있다', async () => {
    open('/', replaceScreen('/deployments', { Component: Broken }));
    fireEvent.click(await screen.findByRole('link', { name: 'Deployments' }));
    await heading('페이지를 표시할 수 없습니다');
    const alert = screen.getByText('페이지를 새로고침해 주세요.').closest('[role="alert"]');
    expect(within(alert as HTMLElement).getByRole('button', { name: '새로고침' })).toBeTruthy();
    expect(document.title).toBe('페이지를 표시할 수 없습니다 | Liftoff');
    expect(await button('계정 메뉴')).toBeTruthy();
    fireEvent.click(screen.getByRole('link', { name: 'Users' }));
    await heading('사용자');
    expect(screen.queryByText('페이지를 새로고침해 주세요.')).toBeNull();
  });

  test('로그인하지 않았으면 화면 전체로 안내한다', async () => {
    server.me = null;
    open('/login', replaceScreen('/login', { Component: Broken }));
    await heading('페이지를 표시할 수 없습니다');
    expect(await button('새로고침')).toBeTruthy();
    expect(screen.queryByRole('navigation')).toBeNull();
  });
});

describe('화면을 옮길 때', () => {
  const focused = (title: HTMLElement) => waitFor(() => expect(document.activeElement).toBe(title));
  /** 화면을 그릴 때마다 맨 위로 올린 횟수. 복원은 다른 위치로 부른다. */
  const watchScroll = () => {
    const scrollTo = vi.spyOn(window, 'scrollTo').mockImplementation(() => undefined);
    return () => scrollTo.mock.calls.map(([, top]) => top);
  };
  const scrolled = (top: number) => vi.spyOn(window, 'scrollY', 'get').mockReturnValue(top);

  beforeEach(() => {
    server.me = me('approved', true);
    server.apps = [
      app('my-app', 'haneul-dev/my-app', 'main', { last_deployment: deployment({ id: 7002 }) }),
    ];
  });

  test('처음 연 화면에서는 초점을 옮기지 않는다', async () => {
    open('/deployments');
    await screen.findByRole('link', { name: '첫 화면 문구 수정' });
    expect(document.activeElement).toBe(document.body);
  });

  test('처음 연 주소에서 로그인 화면으로 보내도 초점을 옮기지 않는다', async () => {
    server.me = null;
    open('/deployments');
    await loginLink();
    expect(document.activeElement).toBe(document.body);
  });

  test('링크를 누르면 새 제목으로 초점이 가고, 내용을 읽은 뒤에도 그대로다', async () => {
    open('/deployments');
    const link = await screen.findByRole('link', { name: '첫 화면 문구 수정' });
    const release = server.hold('GET /api/deployments/7002');
    link.focus();
    fireEvent.click(link);
    await focused(await heading('첫 화면 문구 수정'));
    release();
    await shownDetail();
    await waitFor(() => expect(screen.queryByText('불러오는 중')).toBeNull());
    await focused(await heading('첫 화면 문구 수정'));
  });

  // 아직 읽지 않은 배포는 제목을 모르는 채로 열린다.
  const openUnseen = async () => {
    const router = open('/admin/users');
    await screen.findByText('승인 대기 중인 사용자가 없습니다');
    const release = server.hold('GET /api/deployments/7002');
    act(() => {
      router.navigate('/deployments/7002');
    });
    const title = await heading('배포');
    await focused(title);
    return { title, release };
  };

  test('내용을 읽어 제목이 바뀌면 초점도 따라간다', async () => {
    const { release } = await openUnseen();
    release();
    await focused(await heading('첫 화면 문구 수정'));
  });

  test('제목이 바뀌기 전에 사용자가 다른 것을 누르면 초점을 되돌리지 않는다', async () => {
    const { title } = await openUnseen();
    fireEvent.pointerDown(document.body);
    title.blur();
    await act(async () => document.body.append(document.createElement('i')));
    expect(document.activeElement).toBe(document.body);
    document.querySelector('body > i')?.remove();
  });

  test('화면 파일을 늦게 받으면 받은 뒤의 제목으로 초점이 간다', async () => {
    let receive = () => {};
    const lazy = () =>
      new Promise<{ Component: ComponentType }>((resolve) => {
        receive = () => resolve({ Component: LateTitle });
      });
    open('/', replaceScreen('/admin/users', { lazy }));
    await heading('앱');
    fireEvent.click(screen.getByRole('link', { name: 'Users' }));
    await screen.findByText('불러오는 중');
    receive();
    await screen.findByText('제목은 아직');
    expect(document.activeElement).toBe(document.body);
    fireEvent(window, new Event('late-title'));
    await focused(await heading('늦은 제목'));
  });

  test.each([
    ['메뉴 아래의 본문만', 96, '96px'],
    ['메뉴가 화면 밖으로 올라갔으면 화면 전체를', -40, '0px'],
  ])('화면 파일을 늦게 받는 동안 %s 가린다', async (_, bottom, top) => {
    open('/', replaceScreen('/admin/users', { lazy: () => new Promise(() => undefined) }));
    await heading('앱');
    vi.spyOn(screen.getByRole('banner'), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(0, bottom - 96, 1280, 96),
    );
    fireEvent.click(screen.getByRole('link', { name: 'Users' }));
    const message = await screen.findByText('불러오는 중');
    expect(message.parentElement?.style.top).toBe(top);
  });

  test('로그아웃하거나 소개 화면에서 로그인 화면으로 가도 새 제목으로 초점이 간다', async () => {
    open('/deployments');
    await heading('배포 이력');
    await clickLogout();
    await focused(await landing());
    fireEvent.click(screen.getByRole('link', { name: 'Sign in' }));
    await focused(await heading('Liftoff에 로그인'));
  });

  test('검색 조건만 바뀌면 초점과 스크롤을 그대로 둔다', async () => {
    const router = open('/admin/users');
    await screen.findByText('승인 대기 중인 사용자가 없습니다');
    const tops = watchScroll();
    const tab = screen.getByRole('tab', { name: '승인됨' });
    tab.focus();
    fireEvent.click(tab);
    await waitFor(() => expect(router.state.location.search).toBe('?status=approved'));
    await screen.findByText('승인된 사용자가 없습니다');
    expect(document.activeElement).toBe(tab);
    expect(tops()).toEqual([]);
  });

  test('새 화면은 맨 위에서 시작하고, 뒤로 가면 보던 위치로, 앞으로 가면 다시 그 위치로 간다', async () => {
    const router = open('/deployments');
    const link = await screen.findByRole('link', { name: '첫 화면 문구 수정' });
    const tops = watchScroll();
    scrolled(700);
    fireEvent.click(link);
    await shownDetail();
    expect(tops()).toEqual([0]);
    scrolled(250);
    await act(() => router.navigate(-1));
    await heading('배포 이력');
    expect(tops()).toEqual([0, 700]);
    scrolled(700);
    await act(() => router.navigate(1));
    await shownDetail();
    expect(tops()).toEqual([0, 700, 250]);
  });

  test.each([
    ['배포 이력의 필터', '/deployments', '/deployments?status=failed'],
    ['사용자의 페이지', '/admin/users', '/admin/users?page=2'],
    ['사용자 앱의 구분', '/admin/apps', '/admin/apps?filter=taken_down'],
  ])('%s를 바꿔도 맨 위로 올리지 않는다', async (_, path, next) => {
    server.users = Array.from({ length: 11 }, (__, i) => user(i + 1, `user-${i}`, 'pending'));
    const router = open(path);
    const first = { '/deployments': '첫 화면 문구 수정', '/admin/users': 'user-10' }[path];
    await screen.findByText(first ?? '앱이 없습니다');
    const tops = watchScroll();
    if (path === '/deployments') {
      fireEvent.click(await screen.findByRole('combobox', { name: /^상태/ }));
      fireEvent.click(await screen.findByRole('option', { name: '실패' }));
    } else if (path === '/admin/users') {
      // 새 페이지를 다 읽으면 목록이 스스로 한 번 맨 위로 올린다.
      server.override.set('GET /api/admin/users', () => new Promise(() => undefined));
      await click('2 페이지로 이동');
    } else {
      fireEvent.click(await screen.findByRole('tab', { name: '일시 중지됨' }));
    }
    await waitFor(() =>
      expect(router.state.location.pathname + router.state.location.search).toBe(next),
    );
    expect(tops()).toEqual([]);
  });
});
