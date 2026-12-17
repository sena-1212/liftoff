import { focusManager } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { createMemoryRouter } from 'react-router';
import { beforeEach, describe, expect, test } from 'vitest';
import { App, routes } from './App';
import { createQueryClient, refetchOnWindowReturn } from './queries';
import { FakeServer, me, user } from './test/server';

let server: FakeServer;
beforeEach(() => {
  server = new FakeServer();
});

function open(path = '/') {
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  const queryClient = createQueryClient();
  // 다시 시도하기 전의 기다림만 없앤다. 다시 시도하는 조건은 실제와 같다.
  queryClient.setDefaultOptions({
    queries: { ...queryClient.getDefaultOptions().queries, retryDelay: 0 },
  });
  render(<App router={router} queryClient={queryClient} />);
  return router;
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
const clickLogout = async () => {
  await click('계정 메뉴');
  fireEvent.click(await screen.findByRole('menuitem', { name: '로그아웃' }));
};

describe('상태별 화면', () => {
  test('로그인 전에는 GitHub로 로그인만 보인다', async () => {
    open();
    const login = await screen.findByRole('link', { name: 'GitHub로 로그인' });
    expect(login.getAttribute('href')).toBe('/api/auth/github/login');
    expect(screen.queryByRole('navigation')).toBeNull();
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('대기 중이면 로그인한 계정과 승인을 기다린다는 안내가 보인다', async () => {
    server.me = me('pending');
    open();
    await status('승인 대기 관리자 승인 후 이용할 수 있습니다.');
    const main = within(screen.getByRole('main'));
    expect(main.getByText('haneul-dev')).toBeTruthy();
    expect(main.getByText('마지막 확인').nextSibling?.textContent).toMatch(/\d:\d\d/);
    expect(currentStep()).toBe('승인');
    expect(screen.queryByRole('navigation')).toBeNull();
    await button('새로고침');
    await click('계정 메뉴');
    await screen.findByRole('menuitem', { name: '로그아웃' });
  });

  test('승인이 취소됐으면 취소됐다고 알린다', async () => {
    server.me = me('revoked');
    open();
    await status('승인 취소됨 승인이 취소되어 이용할 수 없습니다. 관리자에게 문의해 주세요.');
    expect(currentStep()).toBe('승인');
    expect(screen.queryByRole('navigation')).toBeNull();
    await click('계정 메뉴');
    await screen.findByRole('menuitem', { name: '로그아웃' });
  });

  test('승인됐으면 앱이 없다고 알리고, 계정 메뉴 말고는 버튼이 없다', async () => {
    server.me = me('approved');
    open();
    await heading('앱');
    expect(screen.getByText(/^아직 앱이 없습니다\./)).toBeTruthy();
    expect(screen.getAllByRole('button')).toEqual([screen.getByLabelText('계정 메뉴')]);
    expect(tabs()).toEqual([['Apps', '/']]);
  });

  test('앱 그림은 예시라고 알리고, 로그인한 이름의 저장소를 보인다', async () => {
    server.me = me('approved');
    open();
    const example = within(await screen.findByRole('figure', { name: /^예시 / }));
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
      ['Users', '/admin/users'],
    ]);
  });

  test('서버에 연결하지 못하면 다시 시도할 수 있다', async () => {
    server.me = me('approved');
    server.fail('GET /api/me', 500);
    open();
    await heading('Liftoff에 연결할 수 없습니다');
    server.override.clear();
    await click('다시 시도');
    await heading('앱');
  });
});

describe('로그인 오류', () => {
  test.each([
    ['cancelled', 'GitHub 로그인을 취소했습니다'],
    ['expired', '시간이 초과되었거나'],
    ['github', 'GitHub에 연결할 수 없습니다'],
    ['server', '로그인하지 못했습니다 잠시 후'],
    ['constructor', '로그인하지 못했습니다 잠시 후'],
  ])('%s: 이유를 알리고 다시 시도할 수 있다', async (code, text) => {
    open(`/?login_error=${code}`);
    expect((await screen.findByRole('alert')).textContent).toContain(text);
    expect(screen.getByRole('link', { name: 'GitHub로 로그인' })).toBeTruthy();
  });

  test('누르면 이동 중이라고 알리고, 뒤로 가기로 돌아오면 다시 누를 수 있다', async () => {
    open();
    const login = await screen.findByRole('link', { name: 'GitHub로 로그인' });
    // jsdom은 페이지 이동을 하지 못한다.
    login.addEventListener('click', (event) => event.preventDefault());
    fireEvent.click(login);
    await screen.findByRole('link', { name: 'GitHub로 이동 중' });
    fireEvent(window, new Event('pageshow'));
    await screen.findByRole('link', { name: 'GitHub로 로그인' });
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

  test('창으로 돌아오면 자동으로 다시 확인한다', async () => {
    refetchOnWindowReturn();
    open();
    await button('새로고침');
    server.me = me('approved');
    act(() => {
      window.dispatchEvent(new Event('focus'));
    });
    await heading('앱');
    focusManager.setEventListener(() => undefined);
  });
});

describe('로그아웃', () => {
  test('로그인 화면으로 간다', async () => {
    server.me = me('approved', true);
    const router = open('/admin/users');
    await clickLogout();
    await screen.findByRole('link', { name: 'GitHub로 로그인' });
    expect(router.state.location.pathname).toBe('/');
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
    ['승인된 사용자', me('approved'), '앱'],
    ['대기 중인 사용자', me('pending'), '가입 상태'],
    ['로그인하지 않은 사용자', null, 'Liftoff에 로그인'],
  ])('%s는 /로 보내고 사용자 목록을 요청하지 않는다', async (_, who, title) => {
    server.me = who;
    const router = open('/admin/users');
    await heading(title);
    expect(router.state.location.pathname).toBe('/');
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
    open('/admin/users');
    await screen.findByText('waiting-user');
    expect(screen.getByRole('tab', { name: '승인 대기', selected: true })).toBe(
      screen.getAllByRole('tab')[0],
    );
    expect(screen.queryByText('approved-user')).toBeNull();

    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await screen.findByText('approved-user');
    expect(screen.queryByText('waiting-user')).toBeNull();
    const lists = server.requests.filter((r) => r.includes('/api/admin/users?'));
    expect(lists).toEqual([
      'GET /api/admin/users?status=pending&limit=50',
      'GET /api/admin/users?status=approved&limit=50',
    ]);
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

  test('관리자에게는 승인 취소 버튼이 없다', async () => {
    open('/admin/users?status=approved');
    const row = (await screen.findByText('the-admin')).closest('tr') as HTMLElement;
    expect(within(row).getByText('관리자')).toBeTruthy();
    expect(within(row).queryByRole('button')).toBeNull();
  });

  test('50명을 넘으면 더 보기로 이어서 읽는다', async () => {
    server.users = Array.from({ length: 51 }, (_, i) => user(i + 1, `user-${i + 1}`, 'pending'));
    open('/admin/users');
    await screen.findByText('user-51');
    expect(screen.queryByText('user-1')).toBeNull();
    await click('더 보기');
    await screen.findByText('user-1');
    expect(server.requests).toContain('GET /api/admin/users?status=pending&limit=50&before=2');
    await waitFor(() => expect(screen.queryByRole('button', { name: '더 보기' })).toBeNull());
  });

  test('승인해서 첫 쪽이 줄어도 나머지를 더 볼 수 있다', async () => {
    server.users = Array.from({ length: 52 }, (_, i) => user(i + 1, `user-${i + 1}`, 'pending'));
    open('/admin/users');
    await click('user-52 승인');
    await waitFor(() => expect(screen.queryByText('user-52')).toBeNull());
    await click('더 보기');
    await screen.findByText('user-1');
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

  test('보던 중에 관리자가 아니게 되면 /로 보낸다', async () => {
    const router = open('/admin/users');
    await screen.findByText('waiting-user');
    server.me = me('pending');
    await click('waiting-user 승인');
    await heading('가입 상태');
    expect(router.state.location.pathname).toBe('/');
  });

  test('보던 중에 로그인이 끝나면 로그인 화면으로 보낸다', async () => {
    open('/admin/users');
    await screen.findByText('waiting-user');
    server.me = null;
    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await screen.findByRole('link', { name: 'GitHub로 로그인' });
  });
});
