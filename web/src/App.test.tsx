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

describe('상태별 화면', () => {
  test('로그인 전에는 GitHub로 계속하기만 보인다', async () => {
    open();
    const login = await screen.findByRole('link', { name: 'GitHub로 계속하기' });
    expect(login.getAttribute('href')).toBe('/api/auth/github/login');
    expect(currentStep()).toContain('가입');
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('대기 중이면 로그인한 계정과 승인을 기다린다는 안내가 보인다', async () => {
    server.me = me('pending');
    open();
    await heading('관리자의 승인을 기다리고 있어요');
    expect(within(screen.getByRole('main')).getByText('haneul-dev')).toBeTruthy();
    expect(currentStep()).toBe('승인기다리는 중');
    await button('다시 확인');
    await button('로그아웃');
  });

  test('승인이 취소됐으면 취소됐다고 알린다', async () => {
    server.me = me('revoked');
    open();
    await heading('승인이 취소됐어요');
    expect(currentStep()).toBe('승인취소됨');
    await button('로그아웃');
  });

  test('승인됐으면 앱이 없다고 알리고, 로그아웃 말고는 버튼이 없다', async () => {
    server.me = me('approved');
    open();
    await heading('아직 앱이 없어요');
    expect(screen.getAllByRole('button').map((b) => b.textContent)).toEqual(['로그아웃']);
    expect(screen.queryByRole('link', { name: '사용자 관리' })).toBeNull();
  });

  test('관리자에게는 사용자 관리 링크가 보인다', async () => {
    server.me = me('approved', true);
    open();
    const link = await screen.findByRole('link', { name: '사용자 관리' });
    expect(link.getAttribute('href')).toBe('/admin/users');
  });

  test('서버에 연결하지 못하면 다시 시도할 수 있다', async () => {
    server.me = me('approved');
    server.fail('GET /api/me', 500);
    open();
    await heading('Liftoff에 연결하지 못했어요');
    server.override.clear();
    await click('다시 시도');
    await heading('아직 앱이 없어요');
  });
});

describe('로그인 오류', () => {
  test.each([
    ['cancelled', 'GitHub에서 로그인을 취소했어요'],
    ['expired', '시간이 오래 지났거나'],
    ['github', 'GitHub에 연결하지 못했어요'],
    ['server', '로그인을 끝내지 못했어요 잠시 뒤'],
    ['constructor', '로그인을 끝내지 못했어요 잠시 뒤'],
  ])('%s: 이유를 알리고 다시 시도할 수 있다', async (code, text) => {
    open(`/?login_error=${code}`);
    expect((await screen.findByRole('alert')).textContent).toContain(text);
    expect(screen.getByRole('link', { name: 'GitHub로 계속하기' })).toBeTruthy();
  });

  test('누르면 이동 중이라고 알리고, 뒤로 가기로 돌아오면 다시 누를 수 있다', async () => {
    open();
    const login = await screen.findByRole('link', { name: 'GitHub로 계속하기' });
    // jsdom은 페이지 이동을 하지 못한다.
    login.addEventListener('click', (event) => event.preventDefault());
    fireEvent.click(login);
    await screen.findByRole('link', { name: 'GitHub로 이동하고 있어요' });
    fireEvent(window, new Event('pageshow'));
    await screen.findByRole('link', { name: 'GitHub로 계속하기' });
  });
});

describe('다시 확인', () => {
  beforeEach(() => {
    server.me = me('pending');
  });

  test('아직 승인 전이면 확인한 결과를 알린다', async () => {
    open();
    await click('다시 확인');
    await screen.findByText(/에 확인했어요. 아직 승인 전이에요/);
  });

  test('승인됐으면 첫 화면으로 바뀌고 새 제목으로 초점이 간다', async () => {
    open();
    await button('다시 확인');
    server.me = me('approved');
    await click('다시 확인');
    const title = await heading('아직 앱이 없어요');
    await waitFor(() => expect(document.activeElement).toBe(title));
  });

  test('확인하지 못하면 보던 화면에서 알린다', async () => {
    open();
    await button('다시 확인');
    server.fail('GET /api/me', 500);
    await click('다시 확인');
    await screen.findByText(/확인하지 못했어요/);
    await heading('관리자의 승인을 기다리고 있어요');
  });

  test('창으로 돌아오면 자동으로 다시 확인한다', async () => {
    refetchOnWindowReturn();
    open();
    await button('다시 확인');
    server.me = me('approved');
    act(() => {
      window.dispatchEvent(new Event('focus'));
    });
    await heading('아직 앱이 없어요');
    focusManager.setEventListener(() => undefined);
  });
});

describe('로그아웃', () => {
  test('로그인 화면으로 간다', async () => {
    server.me = me('approved', true);
    const router = open('/admin/users');
    await click('로그아웃');
    await screen.findByRole('link', { name: 'GitHub로 계속하기' });
    expect(router.state.location.pathname).toBe('/');
    expect(server.requests).toContain('POST /api/auth/logout');
  });

  test('실패하면 알리고 화면을 그대로 둔다', async () => {
    server.me = me('approved');
    server.fail('POST /api/auth/logout', 500);
    open();
    await click('로그아웃');
    await screen.findAllByText(/로그아웃하지 못했어요/);
    await heading('아직 앱이 없어요');
  });
});

describe('사용자 관리', () => {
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
    ['승인된 사용자', me('approved'), '아직 앱이 없어요'],
    ['대기 중인 사용자', me('pending'), '관리자의 승인을 기다리고 있어요'],
    ['로그인하지 않은 사용자', null, /GitHub에 올린 앱을/],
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
    await screen.findByText('불러오고 있어요');
    expect(screen.queryByRole('heading')).toBeNull();
  });

  test('대기 중 탭을 먼저 열고, 탭마다 그 상태만 조회한다', async () => {
    open('/admin/users');
    await screen.findByText('waiting-user');
    expect(screen.getByRole('tab', { name: '대기 중', selected: true })).toBe(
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
    await screen.findByText('기다리는 사람이 없어요');
    expect(screen.getAllByText('waiting-user 님을 승인했어요.').length).toBeGreaterThan(0);
    expect(server.requests).toContain('POST /api/admin/users/4/approve');
  });

  test('승인 취소는 한 번 더 확인한 뒤에 보낸다', async () => {
    open('/admin/users?status=approved');
    await click('approved-user 승인 취소');
    let dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '그대로 두기' }));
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
    await click('revoked-user 다시 승인');
    await screen.findByText('승인을 취소한 사람이 없어요');
    expect(server.users[2]?.status).toBe('approved');
  });

  test('관리자에게는 승인 취소 버튼이 없다', async () => {
    open('/admin/users?status=approved');
    const row = (await screen.findByText('the-admin')).closest('li') as HTMLElement;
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
    await screen.findByText('사용자를 불러오지 못했어요');
    server.override.clear();
    await click('다시 시도');
    await screen.findByText('waiting-user');
  });

  test.each([
    [500, /waiting-user 님의 상태를 바꾸지 못했어요/],
    [404, /waiting-user 님의 상태가 그사이 바뀌었어요/],
    [409, /waiting-user 님의 상태가 그사이 바뀌었어요/],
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
    await heading('관리자의 승인을 기다리고 있어요');
    expect(router.state.location.pathname).toBe('/');
  });

  test('보던 중에 로그인이 끝나면 로그인 화면으로 보낸다', async () => {
    open('/admin/users');
    await screen.findByText('waiting-user');
    server.me = null;
    fireEvent.click(screen.getByRole('tab', { name: '승인됨' }));
    await screen.findByRole('link', { name: 'GitHub로 계속하기' });
  });
});
