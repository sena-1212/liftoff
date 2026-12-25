import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { createMemoryRouter } from 'react-router';
import { beforeAll, beforeEach, describe, expect, test, vi } from 'vitest';
import { App, routes } from '../App';
import type { App as LiftoffApp } from '../api';
import { createQueryClient, refetchOnWindowReturn } from '../queries';
import {
  adminApp,
  app,
  deployment,
  FakeServer,
  installation,
  me,
  repository,
} from '../test/server';

// 시험의 번호는 spec/user-onboarding-8-env-vars.md의 완료 기준이다.

beforeAll(async () => {
  await Promise.all(Object.values(import.meta.glob('../screens/*.tsx')).map((load) => load()));
});

let server: FakeServer;
let target: LiftoffApp;
beforeEach(() => {
  server = new FakeServer();
  server.me = me('approved');
  target = app('my-app', 'haneul-dev/my-app');
  server.apps = [target];
});

function open(path: string) {
  refetchOnWindowReturn();
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  const queryClient = createQueryClient();
  const defaults = queryClient.getDefaultOptions();
  queryClient.setDefaultOptions({ ...defaults, queries: { ...defaults.queries, retryDelay: 0 } });
  render(<App router={router} queryClient={queryClient} />);
  return { router, queryClient };
}
const openTab = (tab: 'secrets' | 'variables') => open(`/app/my-app/${tab}`);

const SECRET = 'whsec-9f3a71c2';
const PATCH = 'PATCH /api/apps/my-app/env';
const DEPLOY = 'POST /api/apps/my-app/env/deployments';

const button = (name: string | RegExp) => screen.findByRole('button', { name });
const click = async (name: string | RegExp) => fireEvent.click(await button(name));
const page = () => within(screen.getByRole('main'));
/** 본문에서 찾는다. 본문 밖에는 같은 글이 스크린 리더용으로 한 번 더 있을 수 있다. */
const findText = (text: string | RegExp) => waitFor(() => page().getByText(text));
const line = async (at: number) => {
  const all = await screen.findAllByRole('group');
  const found = all[at];
  if (!found) throw new Error(`${at + 1}번째 줄이 없다`);
  return within(found);
};
const fill = async (at: number, name: string, value: string) => {
  fireEvent.change((await line(at)).getByLabelText('이름'), { target: { value: name } });
  fireEvent.blur((await line(at)).getByLabelText('이름'));
  fireEvent.change((await line(at)).getByLabelText('값'), { target: { value } });
};
const paste = async (text: string) =>
  fireEvent.paste((await line(0)).getByLabelText('이름'), {
    clipboardData: { getData: () => text },
  });
/** 저장된 변수의 줄. 추가하는 칸의 "제외" 버튼과 구분한다. */
const findSaved = (name: string) =>
  screen
    .queryAllByRole('button')
    .find((each) => each.ariaExpanded !== null && each.textContent?.startsWith(name));
const savedRow = (name: string) =>
  waitFor(() => {
    const found = findSaved(name);
    if (!found) throw new Error(`${name} 줄이 없다`);
    return found;
  });
const isGone = (name: string) => waitFor(() => expect(findSaved(name)).toBeUndefined());
/** 저장된 변수의 줄을 펼친다. */
const openRow = async (name: string) => {
  const found = await savedRow(name);
  fireEvent.click(found);
  return within(found.closest('li') as HTMLElement);
};
const saved = () =>
  Object.fromEntries((server.env.get(target.id) ?? []).map((each) => [each.name, each.value]));
const isSecret = (name: string) =>
  server.env.get(target.id)?.find((each) => each.name === name)?.secret;
const sentTo = (request: string) =>
  server.requests.filter((each) => each.startsWith(request)).length;
const comeBack = () => act(() => void window.dispatchEvent(new Event('focus')));

const PENDING = '적용되지 않은 환경 변수가 있습니다';
const DEPLOYING = '환경 변수를 배포하고 있습니다';
const NOT_DEPLOYED = '저장했지만 배포하지 못했습니다';

describe('추가하고 저장하기', () => {
  test('Secret을 추가해 저장하면 목록에 이름만 보이고, 배포는 생기지 않는다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'API_KEY', SECRET);
    await click('저장');
    await savedRow('API_KEY');
    expect(server.bodies.get(PATCH)).toEqual({
      set: [{ name: 'API_KEY', value: SECRET, secret: true }],
    });
    expect(server.queries(PATCH)).toEqual([{ id: String(target.id) }]);
    expect(sentTo('POST')).toBe(0);
    expect(await findText(PENDING)).toBeTruthy();
  });

  test('Variable을 추가해 "저장하고 배포"하면 값이 보이고, 배포하고 있다고 알린다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill(0, 'LOG_LEVEL', 'debug');
    await click('저장하고 배포');
    expect((await savedRow('LOG_LEVEL')).textContent).toContain('debug');
    // 이름만으로는 Secret이 기본이라 종류를 적어 보내야 한다.
    expect(server.bodies.get(PATCH)).toEqual({
      set: [{ name: 'LOG_LEVEL', value: 'debug', secret: false }],
    });
    expect(server.queries(DEPLOY)).toEqual([{ id: String(target.id) }]);
    await findText(DEPLOYING);
    const link = await screen.findByRole('link', { name: '배포 보기' });
    expect(link.getAttribute('href')).toBe(`/deployments/${target.last_deployment?.id}`);
  });

  test('저장된 변수를 지운다', async () => {
    server.setEnv(target, [
      { name: 'OLD_KEY', value: SECRET, secret: true },
      { name: 'KEEP_KEY', value: SECRET, secret: true },
    ]);
    openTab('secrets');
    fireEvent.click((await openRow('OLD_KEY')).getByRole('button', { name: '삭제' }));
    const dialog = await screen.findByRole('alertdialog', { name: /OLD_KEY/ });
    fireEvent.click(within(dialog).getByRole('button', { name: '삭제' }));
    await isGone('OLD_KEY');
    expect(Object.keys(saved())).toEqual(['KEEP_KEY']);
    await findText(PENDING);
  });

  test('배포 이력에 "환경 변수 변경"으로 보인다', async () => {
    target.last_deployment = deployment({ trigger: 'env_change' });
    open('/deployments');
    await findText('환경 변수 변경');
  });
});

describe('1. 앱을 만들 때 함께 넣기', () => {
  beforeEach(() => {
    server.apps = [];
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories[1] = { repositories: [repository(10, 'haneul-dev/shop')] };
    server.branches['haneul-dev/shop'] = { branches: ['main'] };
  });
  const openForm = async () => {
    const opened = open('/apps/new');
    fireEvent.click(await screen.findByRole('radio', { name: /shop/ }));
    await click(/^환경 변수/);
    return opened;
  };
  const kind = async (name: 'Secrets' | 'Variables') =>
    within(await screen.findByRole('region', { name }));
  const add = async (name: 'Secrets' | 'Variables', env: string, value: string) => {
    fireEvent.click((await kind(name)).getByRole('button', { name: /추가$/ }));
    const box = await kind(name);
    fireEvent.change(box.getByLabelText('이름'), { target: { value: env } });
    fireEvent.blur(box.getByLabelText('이름'));
    fireEvent.change(box.getByLabelText('값'), { target: { value } });
  };

  test('넣은 Secret과 Variable을 앱 만들기 요청에 함께 보낸다', async () => {
    const { router, queryClient } = await openForm();
    await add('Secrets', 'API_KEY', SECRET);
    await add('Variables', 'PORT', '3000');
    await click('배포하기');
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/deployments\/\d+$/));
    expect(server.posted[0]?.env).toEqual([
      { name: 'API_KEY', value: SECRET, secret: true },
      { name: 'PORT', value: '3000', secret: false },
    ]);
    expect(screen.queryByRole('alertdialog')).toBeNull();
    await waitFor(() => expect(cached(queryClient)).not.toContain(SECRET));
  });

  test('아무것도 넣지 않으면 환경 변수 없이 만든다', async () => {
    const { router } = await openForm();
    fireEvent.click((await kind('Secrets')).getByRole('button', { name: /추가$/ }));
    await click('배포하기');
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/deployments\/\d+$/));
    expect(server.posted[0]).not.toHaveProperty('env');
  });

  test('서버가 거절한 변수는 그 칸에 이유를 보이고, 접어 두었어도 그 칸으로 옮긴다', async () => {
    await openForm();
    await add('Variables', 'MODE', 'a');
    server.override.set('POST /api/apps', () => ({
      status: 400,
      body: { error: { code: 'invalid_env_value', message: '', name: 'MODE' } },
    }));
    await click(/^환경 변수/);
    await click('배포하기');
    await findText('사용할 수 없는 문자가 있습니다.');
    const value = (await kind('Variables')).getByLabelText('값');
    await waitFor(() => expect(document.activeElement).toBe(value));
    expect((value as HTMLTextAreaElement).value).toBe('a');
  });

  test('입력하고 만들지 않은 채 나가면 묻는다', async () => {
    const { router } = await openForm();
    await add('Secrets', 'API_KEY', SECRET);
    act(() => void router.navigate('/'));
    const dialog = await screen.findByRole('alertdialog');
    fireEvent.click(within(dialog).getByRole('button', { name: '나가기' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/'));
  });
});

describe('8. 적용되지 않은 변경', () => {
  test('그 값으로 배포에 성공할 때까지 보이고, 실패해도 계속 보인다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    openTab('variables');
    const row = await openRow('MODE');
    expect(page().queryByText(PENDING)).toBeNull();
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'b' } });
    await click('저장');
    await findText(PENDING);

    await click('지금 배포');
    await findText(DEPLOYING);
    server.start(target);
    server.finish(target, 'failed');
    comeBack();
    await findText(PENDING);

    await click('지금 배포');
    await findText(DEPLOYING);
    server.start(target);
    server.finish(target, 'succeeded');
    comeBack();
    await waitFor(() => expect(page().queryByText(DEPLOYING)).toBeNull());
    expect(page().queryByText(PENDING)).toBeNull();
  });

  test('배포가 시작된 뒤 다시 저장한 값은 아직 적용되지 않은 것으로 보인다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b' }] });
    target.last_deployment = deployment({ trigger: 'env_change', status: 'queued' });
    server.start(target);
    openTab('variables');
    await findText(DEPLOYING);
    fireEvent.change((await openRow('MODE')).getByLabelText('값'), { target: { value: 'c' } });
    await click('저장');
    await findText(PENDING);
  });

  test('Variable을 원래 값으로 되돌리면 사라진다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b' }] });
    openTab('variables');
    await findText(PENDING);
    fireEvent.change((await openRow('MODE')).getByLabelText('값'), { target: { value: 'a' } });
    await click('저장');
    await waitFor(() => expect(page().queryByText(PENDING)).toBeNull());
  });

  test('Secret은 같은 값을 다시 넣어도 변경으로 본다', async () => {
    server.setEnv(target, [{ name: 'API_KEY', value: SECRET, secret: true }]);
    openTab('secrets');
    const row = await openRow('API_KEY');
    fireEvent.change(row.getByLabelText('새 값'), { target: { value: SECRET } });
    await click('저장');
    await findText(PENDING);
  });

  test('Overview에서도 보이고 거기서 바로 배포할 수 있다', async () => {
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b', secret: false }] });
    open('/app/my-app');
    await findText(PENDING);
    await click('지금 배포');
    await findText(DEPLOYING);
  });

  test('서비스 중인 버전이 없으면 보이지 않는다', async () => {
    Object.assign(target, { serving: false, serving_version: null, service_state: 'none' });
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b', secret: false }] });
    openTab('variables');
    await savedRow('MODE');
    expect(page().queryByText(PENDING)).toBeNull();
  });
});

describe('9. 배포를 시작할 수 없을 때', () => {
  const add = async (deploys: boolean) => {
    openTab('variables');
    await click('Variable 추가');
    await fill(0, 'MODE', 'b');
    await click(deploys ? '저장하고 배포' : '저장');
  };

  test('빌드 시간을 다 썼으면 저장은 되고, 배포하지 못한 이유가 남는다', async () => {
    server.usage = { ...server.usage, used_minutes: server.usage.limit_minutes };
    await add(true);
    await findText(NOT_DEPLOYED);
    expect(page().getByText(/^빌드 시간을 모두 썼습니다\. .*초기화됩니다\./)).toBeTruthy();
    expect(saved()).toEqual({ MODE: 'b' });
    await savedRow('MODE');
  });

  test('끝나지 않은 롤백이 있으면 이유가 보이고, 끝난 뒤 바로 배포할 수 있다', async () => {
    server.rollingBack.add(target.id);
    await add(true);
    await findText(NOT_DEPLOYED);
    expect(page().getByText(/이전 롤백이 아직 진행 중입니다/)).toBeTruthy();
    expect(saved()).toEqual({ MODE: 'b' });
    server.rollingBack.clear();
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(page().queryByText(NOT_DEPLOYED)).toBeNull();
  });

  test('관리자가 일시 중지한 앱은 이유를 보이고, 저장만 할 수 있다', async () => {
    Object.assign(target, {
      state: 'down',
      serving: false,
      takedown: { reason: '신고 접수', at: '2026-12-19T01:00:00Z' },
    });
    openTab('variables');
    await findText(/신고 접수/);
    await click('Variable 추가');
    expect(screen.queryByRole('button', { name: '저장하고 배포' })).toBeNull();
    await fill(0, 'MODE', 'b');
    await click('저장');
    await savedRow('MODE');
    expect(saved()).toEqual({ MODE: 'b' });
  });

  test('배포 요청만 실패하면 저장된 것을 알리고 다시 배포할 수 있다', async () => {
    server.fail(DEPLOY, 500);
    await add(true);
    await findText(NOT_DEPLOYED);
    expect(saved()).toEqual({ MODE: 'b' });
    server.override.clear();
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(sentTo('PATCH')).toBe(1);
  });

  test('저장하지 못하면 배포하지 않고, 입력을 남겨 다시 저장할 수 있다', async () => {
    server.fail(PATCH, 500);
    await add(true);
    await findText('저장하지 못했습니다. 다시 시도해 주세요.');
    expect(sentTo('POST')).toBe(0);
    server.override.clear();
    await click('저장하고 배포');
    await savedRow('MODE');
    expect(saved()).toEqual({ MODE: 'b' });
  });

  test('삭제 중인 앱은 보기만 한다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    target.state = 'deleting';
    openTab('variables');
    const row = await openRow('MODE');
    expect((row.getByLabelText('값') as HTMLTextAreaElement).readOnly).toBe(true);
    expect(screen.queryByRole('button', { name: /추가|^저장|^삭제$/ })).toBeNull();
  });
});

describe('11. Secret으로 변경', () => {
  test('바꾸면 Secrets로 옮겨지고 값을 다시 볼 수 없다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'plain-7d21', secret: false }]);
    const { router } = openTab('variables');
    fireEvent.click((await openRow('MODE')).getByLabelText(/Secret으로 변경/));
    await findText(/값을 다시 보거나 되돌릴 수 없습니다/);
    await click('저장');
    await isGone('MODE');
    expect(isSecret('MODE')).toBe(true);
    // 값을 바꾸지 않았으면 지금 값을 그대로 둔다.
    expect(saved()).toEqual({ MODE: 'plain-7d21' });

    fireEvent.click(screen.getByRole('tab', { name: 'Secrets' }));
    const row = await openRow('MODE');
    expect(router.state.location.pathname).toBe('/app/my-app/secrets');
    expect((row.getByLabelText('새 값') as HTMLTextAreaElement).value).toBe('');
    expect(document.body.innerHTML).not.toContain('plain-7d21');
    expect(row.queryByRole('checkbox')).toBeNull();
  });

  test('이미 Secret인 이름은 Variables에 넣을 수 없다', async () => {
    server.setEnv(target, [{ name: 'API_KEY', value: SECRET, secret: true }]);
    openTab('variables');
    await click('Variable 추가');
    await fill(0, 'API_KEY', 'x');
    await findText('Secrets에 이미 있는 이름입니다.');
    await click('저장');
    expect(sentTo('PATCH')).toBe(0);
    expect(isSecret('API_KEY')).toBe(true);
  });
});

describe('15. 넣을 수 없는 것', () => {
  test.each([
    ['1ST', 'x', '영문, 숫자, 밑줄(_)만 쓸 수 있고 숫자로 시작할 수 없습니다.', '이름'],
    ['LIFTOFF_KEY', 'x', 'LIFTOFF_로 시작하는 이름은 쓸 수 없습니다.', '이름'],
    ['PORT', '99999', '1~65535 사이의 숫자를 입력해 주세요.', '값'],
    ['BAD', 'a\0b', '사용할 수 없는 문자가 있습니다.', '값'],
    ['BIG', 'x'.repeat(65_536), '이름과 값을 합쳐 64KB까지 저장할 수 있습니다.', '값'],
  ])(
    '%s는 이유를 보이고 그 칸으로 옮기며, 함께 넣은 것도 저장하지 않는다',
    async (name, value, why, field) => {
      openTab('variables');
      await click('Variable 추가');
      await fill(0, 'GOOD', '1');
      await click('입력 칸 추가');
      await fill(1, name, value);
      await click('저장');
      await findText(why);
      expect(document.activeElement).toBe((await line(1)).getByLabelText(field));
      expect(sentTo('PATCH')).toBe(0);
      expect(saved()).toEqual({});
    },
  );

  test('PORT는 Secret으로 넣을 수 없다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'PORT', '3000');
    await findText('PORT는 Variables에 추가해 주세요.');
    await click('저장');
    expect(sentTo('PATCH')).toBe(0);
  });

  test('서버가 거절하면 그 칸에 이유를 보이고 그 칸으로 옮기며, 입력은 남는다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'GOOD', '1');
    await click('입력 칸 추가');
    await fill(1, 'BAD', '2');
    server.override.set(PATCH, () => ({
      status: 400,
      body: { error: { code: 'invalid_env_value', message: '', name: 'BAD' } },
    }));
    await click('저장');
    await findText('사용할 수 없는 문자가 있습니다.');
    const value = (await line(1)).getByLabelText('값') as HTMLTextAreaElement;
    await waitFor(() => expect(document.activeElement).toBe(value));
    expect(value.value).toBe('2');
    expect(saved()).toEqual({});
  });

  test('이미 저장된 것과 합쳐 한도를 넘으면 이유를 보인다', async () => {
    server.setEnv(target, [{ name: 'BIG', value: 'x'.repeat(60_000), secret: true }]);
    openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'MORE', 'x'.repeat(6_000));
    await click('저장');
    await findText('이름과 값을 합쳐 64KB까지 저장할 수 있습니다.');
    expect(Object.keys(saved())).toEqual(['BIG']);
  });

  test('저장된 PORT를 틀린 값으로 바꾸면 이유를 보이고 저장하지 않는다', async () => {
    server.setEnv(target, [{ name: 'PORT', value: '3000', secret: false }]);
    openTab('variables');
    const row = await openRow('PORT');
    fireEvent.change(row.getByLabelText('값'), { target: { value: '0' } });
    await click('저장');
    await findText('1~65535 사이의 숫자를 입력해 주세요.');
    expect(document.activeElement).toBe(row.getByLabelText('값'));
    expect(saved()).toEqual({ PORT: '3000' });
  });
});

describe('16. .env 붙여 넣기', () => {
  test('붙여 넣은 것은 넣는 곳의 종류가 되고, 다른 종류로 이미 있는 이름은 빼고 저장한다', async () => {
    server.setEnv(target, [
      { name: 'VITE_API_URL', value: '/api', secret: false },
      { name: 'LOG_LEVEL', value: 'info', secret: false },
      { name: 'API_KEY', value: 'old', secret: true },
    ]);
    openTab('secrets');
    await click('Secret 추가');
    await paste(
      `# 설명\nexport DB_URL="postgres://db"\nAPI_KEY=${SECRET}\nVITE_API_URL=/v2\nLOG_LEVEL=debug\n이상한 줄\nLAST=1\nLAST=2`,
    );
    await findText(/5개를 불러왔습니다\. 1줄은 제외했습니다\./);
    expect(page().getByText('6번째 줄')).toBeTruthy();
    expect(page().getAllByText('Variables에 이미 있는 이름입니다.')).toHaveLength(2);
    // 이미 있는 Secret은 값이 바뀐다고 알린다.
    const replaced = within(screen.getByRole('group', { name: 'API_KEY' }));
    expect(replaced.getByText(/이미 있는 이름입니다\. 저장하면 값이 바뀝니다/)).toBeTruthy();

    // 틀린 줄이 남아 있으면 저장하지 않는다.
    await click('저장');
    expect(sentTo('PATCH')).toBe(0);
    await click('2개 제외');
    await click('저장');
    await savedRow('DB_URL');
    expect(saved()).toEqual({
      DB_URL: 'postgres://db',
      API_KEY: SECRET,
      LAST: '2',
      VITE_API_URL: '/api',
      LOG_LEVEL: 'info',
    });
    expect(isSecret('DB_URL')).toBe(true);
    expect(isSecret('LOG_LEVEL')).toBe(false);
  });

  test('채운 줄은 저장하기 전에 고칠 수 있다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await paste('A=1\nB=2');
    await findText('2개를 불러왔습니다.');
    await fill(1, 'B2', '22');
    await click('저장');
    await savedRow('B2');
    expect(saved()).toEqual({ A: '1', B2: '22' });
  });

  test('이름만 붙여 넣으면 이름 칸에 그대로 들어가게 둔다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    // 막지 않으면 fireEvent가 true를 돌려준다.
    expect(await paste('API_KEY')).toBe(true);
    expect(page().queryByText(/불러왔습니다/)).toBeNull();
  });
});

describe('18. 두 화면에서 함께 바꾸기', () => {
  beforeEach(() => server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]));

  test('서로 다른 변수는 둘 다 남고, 다른 화면에서 저장한 것도 보인다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill(0, 'MINE', '1');
    server.changeEnv(target.id, { set: [{ name: 'THEIRS', value: '2', secret: false }] });
    await click('저장');
    await savedRow('THEIRS');
    await savedRow('MINE');
    expect(saved()).toEqual({ MODE: 'a', MINE: '1', THEIRS: '2' });
  });

  test('같은 변수는 나중에 저장한 것이 남고, 저장하기 전에 바뀐 것을 알린다', async () => {
    openTab('variables');
    const row = await openRow('MODE');
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'mine' } });
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'theirs' }] });
    comeBack();
    await row.findByText(/다른 화면에서 값이 바뀌었습니다/);
    expect((row.getByLabelText('값') as HTMLTextAreaElement).value).toBe('mine');
    await click('저장');
    await waitFor(() => expect(saved()).toEqual({ MODE: 'mine' }));
  });

  test('다른 화면에서 Secret으로 바꿨으면 이유를 알리고 지금 상태를 보인다', async () => {
    openTab('variables');
    const row = await openRow('MODE');
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'mine' } });
    server.changeEnv(target.id, { set: [{ name: 'MODE', secret: true }] });
    await click('저장');
    await waitFor(() =>
      expect(document.body.textContent).toContain('MODE: 다른 화면에서 Secret으로 변경했습니다.'),
    );
    await isGone('MODE');
    expect(saved()).toEqual({ MODE: 'a' });
  });

  test('다른 화면에서 지운 변수를 값 없이 Secret으로 바꾸면 이유를 알린다', async () => {
    openTab('variables');
    fireEvent.click((await openRow('MODE')).getByLabelText(/Secret으로 변경/));
    server.changeEnv(target.id, { unset: ['MODE'] });
    await click('저장');
    await waitFor(() =>
      expect(document.body.textContent).toContain('MODE: 다른 화면에서 삭제했습니다.'),
    );
    expect(saved()).toEqual({});
  });
});

describe('19. 저장하기 전의 안내', () => {
  test('Secret: 다시 볼 수 없음, Dockerfile에 적는 방법, 브라우저 이름, 앞뒤 공백을 알리고 그대로 저장한다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'VITE_KEY', 'x \n');
    expect(page().getByText(/저장하면 다시 볼 수 없습니다/)).toBeTruthy();
    expect(page().getByText(/누구나 볼 수 있는 값입니다/)).toBeTruthy();
    expect(page().getByText('값 뒤에 줄바꿈이 있습니다.')).toBeTruthy();
    await click(/Dockerfile 설정이 필요합니다/);
    await findText(/RUN --mount=type=secret,id=VITE_KEY/);
    expect(page().getByText(/‘다시 배포’를 눌러/)).toBeTruthy();
    await click('저장');
    await savedRow('VITE_KEY');
    expect(saved()).toEqual({ VITE_KEY: 'x \n' });
  });

  test('Variable: Dockerfile에 적는 방법과 이미지에 남을 수 있음을 알린다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill(0, 'VITE_API_URL', '/api');
    expect(page().getByText(/누구나 볼 수 있는 값입니다/)).toBeTruthy();
    await click(/Dockerfile 설정이 필요합니다/);
    await findText('ARG VITE_API_URL');
    expect(page().getByText(/이미지에 남을 수 있습니다/)).toBeTruthy();
    await click('저장');
    await savedRow('VITE_API_URL');
  });

  test('저장된 Secret을 바꿀 때 다시 볼 수 없음과 다시 빌드해야 하는 경우를 알린다', async () => {
    server.setEnv(target, [{ name: 'API_KEY', value: SECRET, secret: true }]);
    openTab('secrets');
    const row = await openRow('API_KEY');
    expect(row.getByText(/저장된 값은 볼 수 없습니다/)).toBeTruthy();
    expect(row.getByText(/‘다시 배포’를 눌러야 반영됩니다/)).toBeTruthy();
    // 빈 값도 막지 않고 알린다.
    expect(row.getByText('비워 두면 빈 값으로 저장됩니다.')).toBeTruthy();
    await click('저장');
    await waitFor(() => expect(saved()).toEqual({ API_KEY: '' }));
  });
});

/** 조회와 요청의 기록 전체. */
const cached = (client: ReturnType<typeof createQueryClient>) =>
  JSON.stringify([
    client
      .getQueryCache()
      .getAll()
      .map((each) => each.state),
    client
      .getMutationCache()
      .getAll()
      .map((each) => each.state),
  ]);

describe('20. 비밀값', () => {
  test('저장한 뒤 화면, 주소, 브라우저 저장소, 콘솔, 요청 기록에 남지 않는다', async () => {
    const log = (['log', 'info', 'warn', 'error', 'debug'] as const).map((level) =>
      vi.spyOn(console, level),
    );
    server.setEnv(target, [{ name: 'OLD_KEY', value: 'old', secret: true }]);
    const { router, queryClient } = openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'API_KEY', SECRET);
    await click('저장');
    await savedRow('API_KEY');
    fireEvent.change((await openRow('OLD_KEY')).getByLabelText('새 값'), {
      target: { value: `${SECRET}-2` },
    });
    await click('저장');
    await waitFor(() => expect(saved().OLD_KEY).toBe(`${SECRET}-2`));
    await waitFor(() => expect(cached(queryClient)).not.toContain(SECRET));

    // 다시 펼쳐도 값은 비어 있다.
    await waitFor(() => expect(findSaved('OLD_KEY')?.ariaExpanded).toBe('false'));
    const row = await openRow('OLD_KEY');
    expect((row.getByLabelText('새 값') as HTMLTextAreaElement).value).toBe('');
    const fields = [...document.querySelectorAll('input, textarea')] as HTMLInputElement[];
    expect(fields.map((each) => each.value).join()).not.toContain(SECRET);
    expect(document.documentElement.outerHTML).not.toContain(SECRET);
    expect(JSON.stringify(router.state.location)).not.toContain(SECRET);
    expect(server.requests.join()).not.toContain(SECRET);
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }])).not.toContain(SECRET);
    expect(document.cookie).not.toContain(SECRET);
    expect(JSON.stringify(log.flatMap((each) => each.mock.calls))).not.toContain(SECRET);
  });

  test('관리자 화면에는 이름도 값도 없고, 환경 변수를 묻지도 않는다', async () => {
    server.me = me('approved', true);
    server.setEnv(target, [{ name: 'MODE_NAME', value: 'plain-7d21', secret: false }]);
    server.adminApps = [adminApp('my-app', 'haneul-dev', { id: target.id })];
    open('/admin/apps');
    await findText('my-app');
    expect(document.body.innerHTML).not.toMatch(/MODE_NAME|plain-7d21/);
    expect(server.requests.some((each) => each.includes('/env'))).toBe(false);
  });
});

describe('22. 승인이 취소된 주인', () => {
  beforeEach(() => {
    server.me = me('revoked');
    server.setEnv(target, [
      { name: 'API_KEY', value: SECRET, secret: true },
      { name: 'MODE', value: 'plain-7d21', secret: false },
    ]);
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'plain-88' }] });
  });

  test('이름과 Variable의 값을 보지만 바꾸거나 배포할 수 없다', async () => {
    openTab('variables');
    await findText('승인이 취소되어 환경 변수를 바꿀 수 없습니다');
    const row = await openRow('MODE');
    const value = row.getByLabelText('값') as HTMLTextAreaElement;
    expect([value.value, value.readOnly]).toEqual(['plain-88', true]);
    fireEvent.click(screen.getByRole('tab', { name: 'Secrets' }));
    await findText('API_KEY');
    expect(document.body.innerHTML).not.toContain(SECRET);
    expect(screen.queryByRole('button', { name: /추가|저장|삭제|배포/ })).toBeNull();
  });

  test('보는 동안 취소되면 저장되지 않고 이유가 보인다', async () => {
    server.me = me('approved');
    openTab('variables');
    const row = await openRow('MODE');
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'new' } });
    server.me = me('revoked');
    await click('저장');
    await findText('승인이 취소되어 환경 변수를 바꿀 수 없습니다');
    expect(saved().MODE).toBe('plain-88');
  });
});

describe('저장하지 않고 나가기', () => {
  test('탭을 옮기면 묻고, 계속 입력을 고르면 입력이 남는다', async () => {
    const { router } = openTab('secrets');
    await click('Secret 추가');
    await fill(0, 'API_KEY', SECRET);
    fireEvent.click(screen.getByRole('tab', { name: 'Variables' }));
    const dialog = await screen.findByRole('alertdialog', { name: '저장하지 않고 나갈까요?' });
    fireEvent.click(within(dialog).getByRole('button', { name: '계속 입력' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(router.state.location.pathname).toBe('/app/my-app/secrets');
    expect(((await line(0)).getByLabelText('값') as HTMLTextAreaElement).value).toBe(SECRET);

    fireEvent.click(screen.getByRole('tab', { name: 'Variables' }));
    fireEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', { name: '나가기' }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/my-app/variables'));
  });

  test('줄에서 값을 고치다 나가도 묻고, 취소하거나 저장한 뒤에는 묻지 않는다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    const { router } = openTab('variables');
    const leaves = () => {
      const event = new Event('beforeunload', { cancelable: true });
      window.dispatchEvent(event);
      return !event.defaultPrevented;
    };
    fireEvent.change((await openRow('MODE')).getByLabelText('값'), { target: { value: 'b' } });
    expect(leaves()).toBe(false);
    await click('취소');
    expect(leaves()).toBe(true);
    fireEvent.change((await openRow('MODE')).getByLabelText('값'), { target: { value: 'b' } });
    await click('저장');
    await waitFor(() => expect(saved()).toEqual({ MODE: 'b' }));
    await waitFor(() => expect(leaves()).toBe(true));
    fireEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/my-app'));
  });
});

test('서버가 읽지 못한 Variable은 이유를 보이고 새 값을 넣을 수 있다', async () => {
  server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
  server.override.set('GET /api/apps/my-app/env', () => ({
    status: 200,
    body: { variables: [{ name: 'MODE', secret: false }] },
  }));
  openTab('variables');
  const row = await openRow('MODE');
  expect(row.getByText('저장된 값을 읽을 수 없습니다')).toBeTruthy();
  fireEvent.change(row.getByLabelText('새 값'), { target: { value: 'b' } });
  server.override.clear();
  await click('저장');
  await waitFor(() => expect(saved()).toEqual({ MODE: 'b' }));
});
