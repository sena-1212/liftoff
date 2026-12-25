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
/** 보낸 변경과 그 뒤의 다시 읽기가 모두 끝나 화면에 반영될 때까지 기다린다. */
const settled = async ({ queryClient }: Pick<ReturnType<typeof open>, 'queryClient'>) => {
  await waitFor(
    () => expect([queryClient.isMutating(), queryClient.isFetching()]).toEqual([0, 0]),
    { timeout: 3000 },
  );
  // 끝난 결과는 다음 차례에 화면에 알려진다.
  await act(() => new Promise((done) => setTimeout(done)));
};
const openTab = (tab: 'secrets' | 'variables') => open(`/app/my-app/${tab}`);

const SECRET = 'whsec-9f3a71c2'; // gitleaks:allow 화면 시험용 가짜 값
const PATCH = 'PATCH /api/apps/my-app/env';
const DEPLOY = 'POST /api/apps/my-app/env/deployments';

const button = (name: string | RegExp) => screen.findByRole('button', { name });
const click = async (name: string | RegExp) => fireEvent.click(await button(name));
const page = () => within(screen.getByRole('main'));
/** 본문에서 찾는다. 본문 밖에는 같은 글이 스크린 리더용으로 한 번 더 있을 수 있다. */
const findText = (text: string | RegExp) => waitFor(() => page().getByText(text));
const field = async (label: string) =>
  (await waitFor(() => page().getByLabelText(label))) as HTMLInputElement;
const type = async (label: string, value: string) =>
  fireEvent.change(await field(label), { target: { value } });
/** 추가하는 칸을 채운다. */
const fill = async (name: string, value: string) => {
  await type('이름', name);
  await type('값', value);
};
/** 저장된 변수의 줄. */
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
/** 휴지통을 누르고, 뜬 창에서 답한다. */
const askDelete = async (name: string) => {
  await click(`${name} 삭제`);
  return within(await screen.findByRole('alertdialog', { name: new RegExp(name) }));
};
const remove = async (name: string) =>
  fireEvent.click((await askDelete(name)).getByRole('button', { name: '삭제' }));
const saved = () =>
  Object.fromEntries((server.env.get(target.id) ?? []).map((each) => [each.name, each.value]));
const isSecret = (name: string) =>
  server.env.get(target.id)?.find((each) => each.name === name)?.secret;
const sentTo = (request: string) =>
  server.requests.filter((each) => each.startsWith(request)).length;
/** 창을 닫을 때 묻지 않고 나간다. */
const leaves = () => {
  const event = new Event('beforeunload', { cancelable: true });
  window.dispatchEvent(event);
  return !event.defaultPrevented;
};
const comeBack = () => act(() => void window.dispatchEvent(new Event('focus')));

/** 앱 만들기에서 한 종류에 추가한 것. 이름과 보이는 값이다. */
const listed = (part: Pick<typeof screen, 'queryAllByRole'>) =>
  part
    .queryAllByRole('button', { name: /^\S+ 삭제$/ })
    .map((trash) => trash.closest('li')?.firstElementChild?.textContent);

const PENDING = '적용되지 않은 환경 변수가 있습니다';
const DEPLOYING = '환경 변수를 적용하고 있습니다';
const NOT_DEPLOYED = '환경 변수를 적용하지 못했습니다';
/** 버튼이 열어 주는 설명. */
const helpOf = async (name: string) => {
  const help = await button(name);
  return (help.getAttribute('aria-describedby') ?? '')
    .split(' ')
    .map((id) => document.getElementById(id)?.textContent)
    .join(' ');
};

describe('추가하고 저장하기', () => {
  test('Secret을 추가해 저장하면 목록에 이름만 보이고, 배포는 생기지 않는다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill('API_KEY', SECRET);
    await click('저장');
    await savedRow('API_KEY');
    expect(server.bodies.get(PATCH)).toEqual({
      set: [{ name: 'API_KEY', value: SECRET, secret: true }],
    });
    expect(server.queries(PATCH)).toEqual([{ id: String(target.id) }]);
    expect(sentTo('POST')).toBe(0);
    expect(await findText(PENDING)).toBeTruthy();
  });

  test('Variable을 추가해 저장하면 값이 보이고, 알림의 "지금 배포"를 누르면 적용하고 있다고 알린다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill('LOG_LEVEL', 'debug');
    // 저장하는 버튼은 하나다. 배포는 저장한 뒤 알림에서만 한다.
    expect(screen.getAllByRole('button', { name: /저장/ })).toHaveLength(1);
    expect(screen.queryByRole('button', { name: /배포$/ })).toBeNull();
    await click('저장');
    expect((await savedRow('LOG_LEVEL')).textContent).toContain('debug');
    // 이름만으로는 Secret이 기본이라 종류를 적어 보내야 한다.
    expect(server.bodies.get(PATCH)).toEqual({
      set: [{ name: 'LOG_LEVEL', value: 'debug', secret: false }],
    });
    expect(sentTo('POST')).toBe(0);
    await click('지금 배포');
    await waitFor(() => expect(sentTo('POST')).toBe(1));
    expect(server.queries(DEPLOY)).toEqual([{ id: String(target.id) }]);
    await findText(DEPLOYING);
    const link = await screen.findByRole('link', { name: '진행 상황' });
    expect(link.getAttribute('href')).toBe(`/deployments/${target.last_deployment?.id}`);
  });

  test('저장하면 목록으로 돌아가 바로 하나 더 넣을 수 있고, 모아서 한 번에 배포한다', async () => {
    openTab('secrets');
    for (const name of ['FIRST_KEY', 'SECOND_KEY']) {
      await click('Secret 추가');
      // 한 번에 하나만 넣는다.
      expect(page().getAllByRole('textbox')).toHaveLength(2);
      expect((await field('이름')).value).toBe('');
      await fill(name, SECRET);
      await click('저장');
      await savedRow(name);
    }
    expect(Object.keys(saved())).toEqual(['FIRST_KEY', 'SECOND_KEY']);
    expect(sentTo('POST')).toBe(0);
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(sentTo('POST')).toBe(1);
  });

  test('여러 줄 값은 적은 그대로 저장한다', async () => {
    const pem = '-----BEGIN KEY-----\nab=c # d\n\n-----END KEY-----';
    openTab('secrets');
    await click('Secret 추가');
    await fill('TLS_KEY', pem);
    await click('저장');
    await savedRow('TLS_KEY');
    expect(saved()).toEqual({ TLS_KEY: pem });
  });

  test('저장된 변수를 지운다', async () => {
    server.setEnv(target, [
      { name: 'OLD_KEY', value: SECRET, secret: true },
      { name: 'KEEP_KEY', value: SECRET, secret: true },
    ]);
    openTab('secrets');
    await remove('OLD_KEY');
    await isGone('OLD_KEY');
    expect(Object.keys(saved())).toEqual(['KEEP_KEY']);
    await findText(PENDING);
  });

  test('지우기 전에 되돌릴 수 없다고 묻고, 취소하면 그대로 두고 누른 휴지통으로 돌아간다', async () => {
    server.setEnv(target, [{ name: 'OLD_KEY', value: SECRET, secret: true }]);
    openTab('secrets');
    const trash = await button('OLD_KEY 삭제');
    trash.focus();
    const dialog = await askDelete('OLD_KEY');
    expect(dialog.getByText('삭제하면 되돌릴 수 없습니다.')).toBeTruthy();
    fireEvent.click(dialog.getByRole('button', { name: '취소' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(document.activeElement).toBe(trash);
    expect(findSaved('OLD_KEY')).toBeTruthy();
    expect(sentTo(PATCH)).toBe(0);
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
    return opened;
  };
  const kind = async (name: 'Secrets' | 'Variables') =>
    within(await screen.findByRole('region', { name }));
  /** 이름과 값을 적는다. "저장"은 누르지 않는다. */
  const write = async (name: 'Secrets' | 'Variables', env: string, value: string) => {
    fireEvent.click((await kind(name)).getByRole('button', { name: /추가$/ }));
    const box = await kind(name);
    fireEvent.change(box.getByLabelText('이름'), { target: { value: env } });
    fireEvent.change(box.getByLabelText('값'), { target: { value } });
  };
  const add = async (name: 'Secrets' | 'Variables', env: string, value: string) => {
    await write(name, env, value);
    fireEvent.click((await kind(name)).getByRole('button', { name: /저장$/ }));
  };
  const list = async (name: 'Secrets' | 'Variables') => listed(await kind(name));

  test('종류마다 빌드에서 쓰는 방법을 도움말로 볼 수 있고, 자물쇠는 Secret의 이름 앞에만 있다', async () => {
    await openForm();
    expect(await helpOf('Secret 정보')).toMatch(
      /Dockerfile에 RUN --mount=type=secret,id=이름을 적어/,
    );
    expect(await helpOf('Variable 정보')).toMatch(/Dockerfile에 ARG 이름을 적어/);
    await add('Secrets', 'API_KEY', SECRET);
    await add('Variables', 'MODE', 'a');
    const icon = (await kind('Secrets')).getByText('API_KEY').querySelector('svg');
    expect(icon?.getAttribute('aria-hidden')).toBe('true');
    expect((await kind('Variables')).getByText('MODE').querySelector('svg')).toBeNull();
  });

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

  test('추가한 것은 목록에 쌓이고, 빼면 보내지 않는다. Secret의 값은 보이지 않는다', async () => {
    await openForm();
    await add('Secrets', 'API_KEY', SECRET);
    await add('Secrets', 'WRONG_KEY', 'x');
    await add('Variables', 'LOG_LEVEL', 'info');
    expect(await list('Secrets')).toEqual(['API_KEY', 'WRONG_KEY']);
    expect(await list('Variables')).toEqual(['LOG_LEVELinfo']);
    expect(document.body.innerHTML).not.toContain(SECRET);
    await remove('WRONG_KEY');
    expect(await list('Secrets')).toEqual(['API_KEY']);
    await click('배포하기');
    await waitFor(() =>
      expect(server.posted[0]?.env).toEqual([
        { name: 'API_KEY', value: SECRET, secret: true },
        { name: 'LOG_LEVEL', value: 'info', secret: false },
      ]),
    );
  });

  test('지우기 전에 묻고, 취소하면 목록에 남아 함께 보내고 누른 휴지통으로 돌아간다', async () => {
    await openForm();
    await add('Secrets', 'API_KEY', SECRET);
    const trash = await button('API_KEY 삭제');
    trash.focus();
    const dialog = await askDelete('API_KEY');
    // 아직 저장하지 않은 값이다.
    expect(dialog.getByText('입력한 값이 사라집니다.')).toBeTruthy();
    expect(dialog.queryByText(/되돌릴/)).toBeNull();
    expect(await list('Secrets')).toEqual(['API_KEY']);
    fireEvent.click(dialog.getByRole('button', { name: '취소' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(document.activeElement).toBe(trash);
    await click('배포하기');
    await waitFor(() =>
      expect(server.posted[0]?.env).toEqual([{ name: 'API_KEY', value: SECRET, secret: true }]),
    );
  });

  test('지운 뒤에는 그 종류의 "추가"로 초점을 옮긴다', async () => {
    await openForm();
    await add('Variables', 'LOG_LEVEL', 'info');
    await remove('LOG_LEVEL');
    await waitFor(async () => expect(await list('Variables')).toEqual([]));
    expect(document.activeElement).toBe(await button('Variable 추가'));
    expect(screen.queryByRole('alertdialog')).toBeNull();
  });

  test('저장소를 고르면 펼치지 않아도 두 종류의 추가 버튼이 보인다', async () => {
    await openForm();
    for (const name of ['Secrets', 'Variables'] as const) {
      expect((await kind(name)).getAllByRole('button', { name: /추가$/ })).toHaveLength(1);
      expect(await list(name)).toEqual([]);
    }
    expect(screen.queryByRole('button', { name: /^환경 변수/ })).toBeNull();
  });

  test('추가하거나 취소한 뒤 바로 이어서 추가할 수 있게 초점을 옮긴다', async () => {
    await openForm();
    await add('Secrets', 'API_KEY', SECRET);
    const next = await button('Secret 추가');
    expect(document.activeElement).toBe(next);
    fireEvent.click(next);
    const name = (await kind('Secrets')).getByLabelText('이름');
    await waitFor(() => expect(document.activeElement).toBe(name));
    await click('취소');
    expect(document.activeElement).toBe(await button('Secret 추가'));
  });

  test('"저장"을 누르지 않고 적어 둔 것도 함께 보낸다', async () => {
    await openForm();
    await add('Variables', 'LOG_LEVEL', 'info');
    await write('Secrets', 'API_KEY', SECRET);
    await click('배포하기');
    await waitFor(() =>
      expect(server.posted[0]?.env).toEqual([
        { name: 'LOG_LEVEL', value: 'info', secret: false },
        { name: 'API_KEY', value: SECRET, secret: true },
      ]),
    );
  });

  test('적어 둔 것을 넣을 수 없으면 만들지 않고, 그 칸으로 옮긴다', async () => {
    await openForm();
    await write('Secrets', '1ST', SECRET);
    await click('배포하기');
    const box = await kind('Secrets');
    await waitFor(() => expect(document.activeElement).toBe(box.getByLabelText('이름')));
    expect((box.getByLabelText('값') as HTMLTextAreaElement).value).toBe(SECRET);
    expect(server.posted).toEqual([]);
  });

  test('이미 추가한 이름은 알리고, 다른 종류면 추가하지 않는다', async () => {
    await openForm();
    await add('Secrets', 'API_KEY', 'old');
    await write('Secrets', 'API_KEY', SECRET);
    await findText('이미 있는 이름입니다. 저장하면 값이 바뀝니다.');
    fireEvent.click((await kind('Secrets')).getByRole('button', { name: /저장$/ }));
    expect(await list('Secrets')).toEqual(['API_KEY']);
    await add('Variables', 'API_KEY', 'x');
    await findText('Secrets에 이미 있어 추가할 수 없습니다.');
    expect(await list('Variables')).toEqual([]);
  });

  test('서버가 거절한 변수는 칸으로 돌아와 이유를 보이고, 그 칸으로 옮긴다', async () => {
    await openForm();
    await add('Variables', 'MODE', 'a');
    server.override.set('POST /api/apps', () => ({
      status: 400,
      body: { error: { code: 'invalid_env_value', message: '', name: 'MODE' } },
    }));
    await click('배포하기');
    await findText('사용할 수 없는 문자가 있습니다.');
    const value = (await kind('Variables')).getByLabelText('값') as HTMLTextAreaElement;
    await waitFor(() => expect(document.activeElement).toBe(value));
    expect(value.value).toBe('a');
    expect(await list('Variables')).toEqual([]);
  });

  test.each([
    ['적기만 하고', write],
    ['저장하고', add],
  ])('%s 만들지 않은 채 나가면 묻는다', async (_, put) => {
    const { router } = await openForm();
    await put('Secrets', 'API_KEY', SECRET);
    act(() => void router.navigate('/'));
    const dialog = await screen.findByRole('alertdialog', { name: '앱을 만들지 않고 나갈까요?' });
    fireEvent.click(within(dialog).getByRole('button', { name: '나가기' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/'));
  });
});

describe('1. 앱을 만들 때 이름이 이미 쓰이면', () => {
  const TAKEN = '이미 사용 중인 이름입니다.';
  const CREATE = 'POST /api/apps';
  beforeEach(() => {
    server.apps = [];
    server.installations = [installation(1, 'haneul-dev')];
    server.repositories[1] = { repositories: [repository(10, 'haneul-dev/shop')] };
    server.branches['haneul-dev/shop'] = { branches: ['main'] };
  });
  /** 화면이 만들려는 앱과 이름, 저장소, 브랜치, 포트, 경로가 같은 앱. */
  const store = (env: { name: string; value: string; secret: boolean }[] = []) => {
    const made = app('shop', 'haneul-dev/shop', 'main', {
      last_deployment: deployment({ trigger: 'app_create', status: 'queued' }),
    });
    server.apps.push(made);
    server.changeEnv(made.id, { set: env });
    return made;
  };
  /** 요청은 서버에 닿았지만 응답을 받지 못한다. */
  const loseOnce = () =>
    server.override.set(CREATE, () => {
      server.override.delete(CREATE);
      throw new TypeError('Failed to fetch');
    });
  const kind = async (name: 'Secrets' | 'Variables') =>
    within(await screen.findByRole('region', { name }));
  const add = async (name: 'Secrets' | 'Variables', env: string, value: string) => {
    fireEvent.click((await kind(name)).getByRole('button', { name: /추가$/ }));
    const box = await kind(name);
    fireEvent.change(box.getByLabelText('이름'), { target: { value: env } });
    fireEvent.change(box.getByLabelText('값'), { target: { value } });
    fireEvent.click(box.getByRole('button', { name: /저장$/ }));
  };
  const openWith = async (value: string) => {
    const opened = open('/apps/new');
    fireEvent.click(await screen.findByRole('radio', { name: /shop/ }));
    await add('Variables', 'MODE', value);
    return opened;
  };
  /** 만들기 화면에 남아 이유를 보이고, 적은 변수도 그대로다. */
  const staysWith = async (opened: ReturnType<typeof open>, variables: string[]) => {
    await findText(TAKEN);
    await settled(opened);
    expect(opened.router.state.location.pathname).toBe('/apps/new');
    expect(page().getByText(TAKEN)).toBeTruthy();
    expect(listed(await kind('Variables'))).toEqual(variables);
  };

  test('예전에 만든 같은 설정의 앱이면 화면에 남아 알리고, 적은 변수를 버리지 않는다', async () => {
    store();
    const opened = await openWith('a');
    await click('배포하기');
    await staysWith(opened, ['MODEa']);
    expect(saved()).toEqual({});
  });

  test('응답을 놓친 요청이 뒤늦게 저장됐어도, 변수를 고쳐 보냈으면 만들어진 것으로 보지 않는다', async () => {
    loseOnce();
    const opened = await openWith('old');
    await click('배포하기');
    await click('확인하기');
    await click('다시 만들기');
    const made = store([{ name: 'MODE', value: 'old', secret: false }]);
    await add('Variables', 'MODE', 'new');
    await click('배포하기');
    await staysWith(opened, ['MODEnew']);
    expect(server.env.get(made.id)?.[0]?.value).toBe('old');
  });

  test('응답을 놓친 요청이 뒤늦게 저장됐고 같은 내용을 다시 보냈으면, 그 배포로 간다', async () => {
    loseOnce();
    const { router } = await openWith('old');
    await click('배포하기');
    await click('확인하기');
    await click('다시 만들기');
    const made = store([{ name: 'MODE', value: 'old', secret: false }]);
    await click('배포하기');
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(`/deployments/${made.last_deployment?.id}`),
    );
  });

  test('응답을 놓친 뒤 확인하면 만들어진 앱의 배포로 간다', async () => {
    loseOnce();
    const { router } = await openWith('old');
    await click('배포하기');
    await button('확인하기');
    const made = store([{ name: 'MODE', value: 'old', secret: false }]);
    await click('확인하기');
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(`/deployments/${made.last_deployment?.id}`),
    );
  });

  test('내용이 다른 요청을 두 번 놓쳤으면, 어느 것이 저장됐는지 몰라 만들어진 것으로 보지 않는다', async () => {
    loseOnce();
    const opened = await openWith('old');
    await click('배포하기');
    await click('확인하기');
    await click('다시 만들기');
    await add('Variables', 'MODE', 'new');
    loseOnce();
    await click('배포하기');
    await button('확인하기');
    store([{ name: 'MODE', value: 'old', secret: false }]);
    await click('확인하기');
    await staysWith(opened, ['MODEnew']);
  });

  test.each(['이름이 이미 쓰인다고 하면', '또 놓쳐 확인하면'])(
    '응답을 놓친 뒤 변수를 모두 지우고 다시 만들다 %s, 지운 변수가 든 앱을 만들어진 것으로 보지 않는다',
    async (how) => {
      loseOnce();
      const opened = await openWith('old');
      await click('배포하기');
      await click('확인하기');
      await click('다시 만들기');
      await remove('MODE');
      if (how === '또 놓쳐 확인하면') loseOnce();
      const made = store([{ name: 'MODE', value: 'old', secret: false }]);
      await click('배포하기');
      if (how === '또 놓쳐 확인하면') await click('확인하기');
      await staysWith(opened, []);
      // 그대로 다시 눌러도 같다.
      await click('배포하기');
      await staysWith(opened, []);
      expect(server.env.get(made.id)?.[0]?.value).toBe('old');
    },
  );

  test('다른 이름으로도 놓친 뒤 처음 이름으로 돌아와도, 지운 변수가 든 앱을 만들어진 것으로 보지 않는다', async () => {
    loseOnce();
    const opened = await openWith('old');
    await click('배포하기');
    await click('확인하기');
    await click('다시 만들기');
    await remove('MODE');
    await type('앱 이름', 'shop-2');
    loseOnce();
    await click('배포하기');
    await click('확인하기');
    await click('다시 만들기');
    await type('앱 이름', 'shop');
    store([{ name: 'MODE', value: 'old', secret: false }]);
    await click('배포하기');
    await staysWith(opened, []);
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
    const now = await button('지금 배포');
    now.focus();
    fireEvent.click(now);
    const applying = await findText(DEPLOYING);
    // 누른 버튼이 사라져도 키보드로 이어 갈 수 있다.
    await waitFor(() => expect(document.activeElement).not.toBe(document.body));
    expect(document.activeElement?.contains(applying)).toBe(true);
  });

  test('"지금 배포"는 최신 커밋이 아니라 서비스 중인 커밋에 적용한다고 알린다', async () => {
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b', secret: false }] });
    openTab('variables');
    const sha = target.serving_version?.commit_sha.slice(0, 7);
    expect(await helpOf('환경 변수 적용 정보')).toContain(`서비스 중인 커밋(${sha})`);
    // 최신 커밋 배포와 헷갈리지 않게 이 탭에는 그 버튼이 없다.
    expect(screen.queryByRole('button', { name: '최신 커밋 배포' })).toBeNull();
  });

  test('서비스 중인 버전이 없으면 보이지 않는다', async () => {
    Object.assign(target, { serving: false, serving_version: null, service_state: 'none' });
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b', secret: false }] });
    openTab('variables');
    await savedRow('MODE');
    expect(page().queryByText(PENDING)).toBeNull();
  });
});

// spec/user-onboarding-9-auto-build.md 요구 6과 기준 11, 12, 19.
describe('빌드 없이 배포하거나 새로 빌드해서 배포하기', () => {
  const REUSE = '빌드 없이 배포';
  const REBUILD = '새로 빌드해서 배포';
  const MENU = '배포 방법 선택';
  beforeEach(() => {
    server.setEnv(target, [
      { name: 'API_KEY', value: 'old', secret: true },
      { name: 'MODE', value: 'a', secret: false },
    ]);
  });
  const changeSecret = () =>
    server.changeEnv(target.id, { set: [{ name: 'API_KEY', value: SECRET }] });
  const changePlain = () => server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b' }] });
  const changeBoth = () => {
    changeSecret();
    changePlain();
  };
  const choose = async (name: string) => {
    await click(MENU);
    fireEvent.click(await screen.findByRole('menuitem', { name }));
  };

  test.each([
    ['비밀값만 바꿨으면 빌드 없이', () => changeSecret(), REUSE, REBUILD],
    ['일반 변수를 바꿨으면 새로 빌드해서', () => changePlain(), REBUILD, REUSE],
    ['둘 다 바꿨으면 새로 빌드해서', () => changeBoth(), REBUILD, REUSE],
  ])(
    '%s 배포한다는 것이 누르기 전에 보이고, 방법은 서버가 정하게 한다',
    async (_, change, how, other) => {
      change();
      open('/app/my-app');
      await findText(`${how}합니다`);
      expect(page().queryByText(`${other}합니다`)).toBeNull();
      await click('지금 배포');
      await findText(DEPLOYING);
      expect(sentTo(DEPLOY)).toBe(1);
      expect(server.bodies.has(DEPLOY)).toBe(false);
    },
  );

  test.each([
    [REUSE, false],
    [REBUILD, true],
  ])('메뉴에서 "%s"를 고르면 그 방법으로 배포한다', async (name, rebuild) => {
    changePlain();
    openTab('variables');
    await choose(name);
    await findText(DEPLOYING);
    expect(sentTo(DEPLOY)).toBe(1);
    expect(server.queries(DEPLOY)).toEqual([{ id: String(target.id) }]);
    expect(server.bodies.get(DEPLOY)).toEqual({ rebuild });
  });

  test('빌드 시간을 다 썼어도 빌드 없이 배포할 수 있다', async () => {
    server.usage = { ...server.usage, used_minutes: server.usage.limit_minutes };
    changePlain();
    openTab('variables');
    await click('지금 배포');
    await findText(NOT_DEPLOYED);
    await choose(REUSE);
    await findText(DEPLOYING);
  });

  test('배포한 뒤에도 반영되지 않았으면 "다시 배포"로 새로 빌드하라는 것을 누르기 전에 볼 수 있다', async () => {
    changeSecret();
    openTab('secrets');
    expect(await helpOf('환경 변수 적용 정보')).toMatch(
      /새 값이 반영되지 않았으면 ‘다시 배포’로 새로 빌드/,
    );
  });

  test('서비스 중인 버전이 없으면 메뉴 없이 배포한다', async () => {
    changePlain();
    Object.assign(target, { serving_version: null });
    openTab('variables');
    await button('지금 배포');
    expect(screen.queryByRole('button', { name: MENU })).toBeNull();
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(server.bodies.has(DEPLOY)).toBe(false);
  });

  test('빌드하는지 알려 주지 않는 서버에서도 배포할 수 있다', async () => {
    changePlain();
    const { env_needs_build: _, ...old } = (await (await fetch('/api/apps/my-app')).json()) as {
      env_needs_build: boolean;
    };
    server.override.set('GET /api/apps/my-app', () => ({ status: 200, body: old }));
    openTab('variables');
    await click('지금 배포');
    await waitFor(() => expect(sentTo(DEPLOY)).toBe(1));
    expect(page().queryByText(/합니다$/)).toBeNull();
    expect(screen.queryByRole('button', { name: MENU })).toBeNull();
  });
});

describe('9. 배포를 시작할 수 없을 때', () => {
  const add = async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill('MODE', 'b');
    await click('저장');
  };
  const addAndDeploy = async () => {
    await add();
    await click('지금 배포');
  };

  test('빌드 시간을 다 썼으면 저장은 되고, 배포하지 못한 이유가 남는다', async () => {
    server.usage = { ...server.usage, used_minutes: server.usage.limit_minutes };
    await addAndDeploy();
    await findText(NOT_DEPLOYED);
    expect(page().getByText(/^빌드 시간을 모두 썼습니다\. .*초기화됩니다\./)).toBeTruthy();
    expect(saved()).toEqual({ MODE: 'b' });
    await savedRow('MODE');
  });

  test('끝나지 않은 롤백이 있으면 이유가 보이고, 끝난 뒤 바로 배포할 수 있다', async () => {
    server.rollingBack.add(target.id);
    await addAndDeploy();
    await findText(NOT_DEPLOYED);
    expect(page().getByText(/이전 롤백이 아직 진행 중입니다/)).toBeTruthy();
    expect(saved()).toEqual({ MODE: 'b' });
    server.rollingBack.clear();
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(page().queryByText(NOT_DEPLOYED)).toBeNull();
  });

  test.each(['저장', '삭제'])(
    '거절된 뒤 변수를 새로 %s하면 지난 이유는 사라지고, 적용되지 않은 변경만 알린다',
    async (how) => {
      server.setEnv(target, [{ name: 'OLD', value: 'a', secret: false }]);
      server.usage = { ...server.usage, used_minutes: server.usage.limit_minutes };
      await addAndDeploy();
      await findText(NOT_DEPLOYED);
      if (how === '저장') {
        const row = await openRow('OLD');
        fireEvent.change(row.getByLabelText('값'), { target: { value: 'b' } });
        fireEvent.click(row.getByRole('button', { name: '저장' }));
        await waitFor(() => expect(saved().OLD).toBe('b'));
      } else {
        await remove('OLD');
        await isGone('OLD');
      }
      await waitFor(() => expect(page().queryByText(NOT_DEPLOYED)).toBeNull());
      await findText(PENDING);
      // 다시 거절되면 새 이유를 보인다.
      await click('지금 배포');
      await findText(NOT_DEPLOYED);
    },
  );

  test('저장이 거절되면 바뀐 것이 없으므로 지난 이유가 남는다', async () => {
    server.usage = { ...server.usage, used_minutes: server.usage.limit_minutes };
    await addAndDeploy();
    await findText(NOT_DEPLOYED);
    server.fail(PATCH, 500);
    fireEvent.change((await openRow('MODE')).getByLabelText('값'), { target: { value: 'c' } });
    await click('저장');
    await findText('저장하지 못했습니다. 다시 시도해 주세요.');
    expect(page().getByText(NOT_DEPLOYED)).toBeTruthy();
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
    await fill('MODE', 'b');
    await click('저장');
    await savedRow('MODE');
    expect(saved()).toEqual({ MODE: 'b' });
    expect(screen.queryByRole('button', { name: /배포$/ })).toBeNull();
  });

  test('배포를 요청하지 못하면 이유를 알리고 다시 배포할 수 있다', async () => {
    server.fail(DEPLOY, 500);
    await addAndDeploy();
    await findText(NOT_DEPLOYED);
    expect(saved()).toEqual({ MODE: 'b' });
    server.override.clear();
    await click('지금 배포');
    await findText(DEPLOYING);
    expect(sentTo('PATCH')).toBe(1);
  });

  test('저장하지 못하면 입력을 남겨 다시 저장할 수 있다', async () => {
    server.fail(PATCH, 500);
    await add();
    await findText('저장하지 못했습니다. 다시 시도해 주세요.');
    expect(sentTo('POST')).toBe(0);
    expect(page().queryByText(PENDING)).toBeNull();
    server.override.clear();
    await click('저장');
    await savedRow('MODE');
    expect(saved()).toEqual({ MODE: 'b' });
  });

  test('삭제 중인 앱은 보기만 한다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    target.state = 'deleting';
    openTab('variables');
    const row = await openRow('MODE');
    expect((row.getByLabelText('값') as HTMLTextAreaElement).readOnly).toBe(true);
    expect(screen.queryByRole('button', { name: /추가|^저장|삭제$/ })).toBeNull();
  });
});

describe('저장이나 삭제의 응답을 받지 못했을 때', () => {
  const UNSURE = '저장되었는지 알 수 없습니다. 다시 저장해 주세요.';
  const UNSURE_DELETE = '삭제되었는지 알 수 없습니다. 목록에 남아 있으면 다시 삭제해 주세요.';
  beforeEach(() => {
    server.setEnv(target, [
      { name: 'MODE', value: 'a', secret: false },
      { name: 'API_KEY', value: 'old', secret: true },
    ]);
  });
  /** 한 번만 응답이 끊긴다. `isStored`면 서버는 처리했다. */
  const lose = (how: string, isStored = true) =>
    server.override.set(PATCH, (_, init) => {
      server.override.delete(PATCH);
      if (isStored) server.changeEnv(target.id, JSON.parse(String(init?.body)));
      if (how === '네트워크') throw new TypeError('Failed to fetch');
      return { status: 502 };
    });
  /** 본문과 화면에 떠 있는 알림. 본문 밖에는 앞 시험의 알림이 스크린 리더용으로 남아 있을 수 있다. */
  const body = () =>
    [screen.getByRole('main'), ...document.querySelectorAll('[data-toast-id]')]
      .map((each) => each.textContent)
      .join('\n');
  const list = (name: string) => screen.getByRole('region', { name });

  describe.each(['네트워크', '프록시 5xx'])('%s', (how) => {
    test('삭제가 반영됐으면 줄이 사라지고, 적용되지 않은 변경을 알리고, 초점은 목록에 있다', async () => {
      openTab('variables');
      await savedRow('MODE');
      lose(how);
      await remove('MODE');
      await isGone('MODE');
      await findText(PENDING);
      await waitFor(() => expect(body()).toContain('MODE 환경 변수를 삭제했습니다.'));
      expect(body()).not.toMatch(/삭제하지 못했|알 수 없습니다/);
      await waitFor(() => expect(document.activeElement).toBe(list('Variable이 없습니다')));
    });

    test('Variable 추가가 반영됐으면 저장한 것으로 마친다', async () => {
      openTab('variables');
      await click('Variable 추가');
      await fill('NEW', 'b');
      lose(how);
      await click('저장');
      expect((await savedRow('NEW')).textContent).toContain('b');
      await findText(PENDING);
      await waitFor(() => expect(page().queryByLabelText('이름')).toBeNull());
      expect(body()).not.toMatch(/저장하지 못했|알 수 없습니다/);
      expect(leaves()).toBe(true);
    });

    test('Variable 수정이 반영됐으면 저장한 것으로 마친다', async () => {
      openTab('variables');
      const row = await openRow('MODE');
      fireEvent.change(row.getByLabelText('값'), { target: { value: 'b' } });
      lose(how);
      await click('저장');
      await waitFor(() => expect(findSaved('MODE')?.ariaExpanded).toBe('false'));
      expect(findSaved('MODE')?.textContent).toContain('b');
      await findText(PENDING);
      expect(body()).not.toMatch(/저장하지 못했|알 수 없습니다/);
      expect(leaves()).toBe(true);
    });

    test('Secret은 값을 확인할 수 없어 단정하지 않고, 목록을 새로 보이고, 입력을 남겨 다시 저장할 수 있다', async () => {
      openTab('secrets');
      await click('Secret 추가');
      await fill('NEW_KEY', SECRET);
      lose(how);
      await click('저장');
      await findText(UNSURE);
      await savedRow('NEW_KEY');
      await findText(PENDING);
      expect(body()).not.toContain('저장하지 못했');
      expect((await field('값')).value).toBe(SECRET);
      await click('저장');
      await waitFor(() => expect(page().queryByLabelText('이름')).toBeNull());
      expect(saved()).toEqual({ MODE: 'a', API_KEY: 'old', NEW_KEY: SECRET });

      const row = await openRow('API_KEY');
      fireEvent.change(row.getByLabelText('새 값'), { target: { value: 'new' } });
      lose(how);
      await click('저장');
      await findText(UNSURE);
      expect((row.getByLabelText('새 값') as HTMLTextAreaElement).value).toBe('new');
      expect(leaves()).toBe(false);
    });

    test('반영되지 않았으면 단정하지 않고, 입력과 줄이 남아 다시 할 수 있다', async () => {
      const opened = openTab('variables');
      await click('Variable 추가');
      await fill('NEW', 'b');
      lose(how, false);
      await click('저장');
      await findText(UNSURE);
      await settled(opened);
      expect(body()).not.toContain('저장하지 못했');
      expect(page().queryByText(PENDING)).toBeNull();
      expect([(await field('이름')).value, (await field('값')).value]).toEqual(['NEW', 'b']);
      await click('저장');
      await savedRow('NEW');

      const trash = await button('MODE 삭제');
      trash.focus();
      lose(how, false);
      await remove('MODE');
      await waitFor(() => expect(body()).toContain(UNSURE_DELETE));
      expect(body()).not.toContain('삭제하지 못했');
      await settled(opened);
      await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
      expect(findSaved('MODE')).toBeTruthy();
      expect(document.activeElement).toBe(trash);
    });
  });

  test('바로 확인하지 못하다 뒤늦게 지운 줄이 사라져도, 초점은 목록에 남는다', async () => {
    const opened = openTab('variables');
    (await button('MODE 삭제')).focus();
    const GET = 'GET /api/apps/my-app/env';
    server.override.set(GET, () => {
      throw new TypeError('Failed to fetch');
    });
    lose('네트워크');
    await remove('MODE');
    await waitFor(() => expect(body()).toContain(UNSURE_DELETE));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    await settled(opened);
    expect(document.activeElement).toBe(await button('MODE 삭제'));
    server.override.delete(GET);
    comeBack();
    await isGone('MODE');
    await findText(PENDING);
    expect(document.activeElement).toBe(list('Variable이 없습니다'));
  });

  test('바로 확인하지 못하다 뒤늦게 저장된 값이 보이면, 알 수 없다는 안내가 사라진다', async () => {
    const opened = openTab('variables');
    const row = await openRow('MODE');
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'b' } });
    lose('네트워크', false);
    await click('저장');
    await findText(UNSURE);
    await settled(opened);
    server.changeEnv(target.id, { set: [{ name: 'MODE', value: 'b' }] });
    comeBack();
    await waitFor(() => expect(findSaved('MODE')?.textContent).toContain('b'));
    await waitFor(() => expect(page().queryByText(UNSURE)).toBeNull());
    expect(leaves()).toBe(true);
  });
});

describe('2. 종류를 바꾸려면 지우고 새로 넣는다', () => {
  test('저장된 Variable에는 종류를 바꾸는 곳이 없고, 지우면 Secrets에 넣을 수 있다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'plain-7d21', secret: false }]);
    openTab('variables');
    const row = await openRow('MODE');
    expect(row.queryByRole('checkbox')).toBeNull();
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'plain-8e32' } });
    await click('저장');
    await waitFor(() => expect(saved()).toEqual({ MODE: 'plain-8e32' }));
    expect(isSecret('MODE')).toBe(false);

    await waitFor(() => expect(findSaved('MODE')?.ariaExpanded).toBe('false'));
    await remove('MODE');
    await isGone('MODE');
    fireEvent.click(screen.getByRole('tab', { name: 'Secrets' }));
    await click('Secret 추가');
    await fill('MODE', SECRET);
    await click('저장');
    await savedRow('MODE');
    expect(isSecret('MODE')).toBe(true);
    expect(document.body.innerHTML).not.toContain(SECRET);
  });
});

describe('5. 비밀값의 자물쇠', () => {
  /** 이름 앞의 그림. */
  const lockOf = (name: string) => page().getByText(name).querySelector('svg');

  test('Secrets 탭의 이름 앞에만 있고, 스크린 리더는 이름만 읽는다', async () => {
    server.setEnv(target, [
      { name: 'API_KEY', value: SECRET, secret: true },
      { name: 'MODE', value: 'a', secret: false },
    ]);
    openTab('secrets');
    await button('API_KEY');
    expect(lockOf('API_KEY')?.getAttribute('aria-hidden')).toBe('true');
    fireEvent.click(screen.getByRole('tab', { name: 'Variables' }));
    await savedRow('MODE');
    expect(lockOf('MODE')).toBeNull();
  });
});

describe('15. 넣을 수 없는 것', () => {
  test.each([
    ['1ST', 'x', '영문, 숫자, 밑줄(_)만 쓸 수 있고 숫자로 시작할 수 없습니다.', '이름'],
    ['A=1', 'x', '영문, 숫자, 밑줄(_)만 쓸 수 있고 숫자로 시작할 수 없습니다.', '이름'],
    ['LIFTOFF_KEY', 'x', 'LIFTOFF_로 시작하는 이름은 쓸 수 없습니다.', '이름'],
    ['PORT', '99999', '1~65535 사이의 숫자를 입력해 주세요.', '값'],
    ['BAD', 'a\0b', '사용할 수 없는 문자가 있습니다.', '값'],
    ['BIG', 'x'.repeat(65_536), '이름과 값을 합쳐 64KB까지 저장할 수 있습니다.', '값'],
  ])('%s는 이유를 보이고 그 칸으로 옮기며, 저장하지 않는다', async (name, value, why, label) => {
    openTab('variables');
    await click('Variable 추가');
    await fill(name, value);
    await click('저장');
    await findText(why);
    expect(document.activeElement).toBe(await field(label));
    expect(sentTo('PATCH')).toBe(0);
    expect(saved()).toEqual({});
  });

  test('이름을 다 적으면 저장하기 전에도 이유를 보인다. 적는 중이거나 칸을 떠나는 순간에는 화면을 밀지 않는다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await type('이름', 'API-KEY');
    fireEvent.blur(await field('이름'));
    expect(page().queryByText(/^영문, 숫자, 밑줄/)).toBeNull();
    await findText(/^영문, 숫자, 밑줄/);
  });

  test('아무것도 적지 않고 저장하면 이름을 넣으라고 한다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await click('저장');
    await findText('이름을 입력해 주세요.');
    expect(sentTo('PATCH')).toBe(0);
  });

  test('PORT는 Secret으로 넣을 수 없다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill('PORT', '3000');
    await findText('PORT는 Variables에 추가해 주세요.');
    await click('저장');
    expect(sentTo('PATCH')).toBe(0);
  });

  test('서버가 거절하면 그 칸에 이유를 보이고 그 칸으로 옮기며, 입력은 남는다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill('BAD', '2');
    server.override.set(PATCH, () => ({
      status: 400,
      body: { error: { code: 'invalid_env_value', message: '', name: 'BAD' } },
    }));
    await click('저장');
    await findText('사용할 수 없는 문자가 있습니다.');
    const value = await field('값');
    await waitFor(() => expect(document.activeElement).toBe(value));
    expect(value.value).toBe('2');
    expect(saved()).toEqual({});
  });

  test('이미 저장된 것과 합쳐 한도를 넘으면 이유를 보인다', async () => {
    server.setEnv(target, [{ name: 'BIG', value: 'x'.repeat(60_000), secret: true }]);
    openTab('secrets');
    await click('Secret 추가');
    await fill('MORE', 'x'.repeat(6_000));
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

describe('16. 이미 있는 이름', () => {
  beforeEach(() =>
    server.setEnv(target, [
      { name: 'API_KEY', value: 'old', secret: true },
      { name: 'MODE', value: 'a', secret: false },
    ]),
  );

  test.each([
    ['secrets', 'Secret 추가', 'API_KEY'],
    ['variables', 'Variable 추가', 'MODE'],
  ] as const)('%s: 같은 종류면 값이 바뀐다고 알리고 바꾼다', async (tab, add, name) => {
    openTab(tab);
    await click(add);
    await fill(name, 'new');
    await findText('이미 있는 이름입니다. 저장하면 값이 바뀝니다.');
    expect(sentTo('PATCH')).toBe(0);
    await click('저장');
    await waitFor(() => expect(saved()[name]).toBe('new'));
    expect(Object.keys(saved())).toHaveLength(2);
  });

  test.each([
    ['secrets', 'Secret 추가', 'MODE', 'Variables에 이미 있어 추가할 수 없습니다.'],
    ['variables', 'Variable 추가', 'API_KEY', 'Secrets에 이미 있어 추가할 수 없습니다.'],
  ] as const)(
    '%s: 다른 종류면 어디에 있는지 알리고 저장하지 않는다',
    async (tab, add, name, why) => {
      openTab(tab);
      await click(add);
      await fill(name, 'new');
      await findText(why);
      await click('저장');
      expect(document.activeElement).toBe(await field('이름'));
      expect(sentTo('PATCH')).toBe(0);
      expect(saved()).toEqual({ API_KEY: 'old', MODE: 'a' });
      expect([isSecret('API_KEY'), isSecret('MODE')]).toEqual([true, false]);
    },
  );
});

describe('18. 두 화면에서 함께 바꾸기', () => {
  beforeEach(() => server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]));

  test('서로 다른 변수는 둘 다 남고, 다른 화면에서 저장한 것도 보인다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill('MINE', '1');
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

  test('다른 화면에서 지우고 Secrets에 넣었으면 이유를 알리고 지금 상태를 보인다', async () => {
    openTab('variables');
    const row = await openRow('MODE');
    fireEvent.change(row.getByLabelText('값'), { target: { value: 'mine' } });
    server.changeEnv(target.id, {
      unset: ['MODE'],
      set: [{ name: 'MODE', value: 'b', secret: true }],
    });
    await click('저장');
    await waitFor(() =>
      expect(document.body.textContent).toContain(
        '다른 화면에서 MODE 환경 변수를 Secrets에 추가했습니다.',
      ),
    );
    await isGone('MODE');
    expect(saved()).toEqual({ MODE: 'b' });
  });
});

describe('18. 한 화면에서 이어서 바꾸기', () => {
  beforeEach(() =>
    server.setEnv(target, [
      { name: 'AAA', value: 'a', secret: false },
      { name: 'BBB', value: 'b', secret: false },
    ]),
  );
  const pause = (ms: number) => act(() => new Promise((done) => setTimeout(done, ms)));
  /** 서버가 처리한 답이 늦게 닿는다. */
  const slow = (ms: number) => {
    const send = globalThis.fetch;
    vi.stubGlobal('fetch', async (...args: Parameters<typeof fetch>) => {
      const reply = await send(...args);
      await new Promise((done) => setTimeout(done, ms));
      return reply;
    });
  };
  type Row = Awaited<ReturnType<typeof openRow>>;
  const change = (row: Row, value: string) =>
    fireEvent.change(row.getByLabelText('값'), { target: { value } });
  const save = (row: Row) => fireEvent.click(row.getByRole('button', { name: '저장' }));

  test.each([0, 50])(
    '앞의 저장이 끝나기 전(%dms)에 다른 줄을 저장해도 둘 다 저장된 값이 보인다',
    async (gap) => {
      const opened = openTab('variables');
      const [first, second] = [await openRow('AAA'), await openRow('BBB')];
      change(first, 'a2');
      change(second, 'b2');
      slow(100);
      save(first);
      await pause(gap);
      save(second);
      await waitFor(() => expect(sentTo(PATCH)).toBe(2), { timeout: 3000 });
      await settled(opened);
      expect(saved()).toEqual({ AAA: 'a2', BBB: 'b2' });
      expect(findSaved('AAA')?.textContent).toContain('a2');
      expect(findSaved('BBB')?.textContent).toContain('b2');
    },
  );

  test('앞의 저장이 끝나기 전에 다른 줄을 삭제하면 목록에서도 사라진다', async () => {
    const opened = openTab('variables');
    const first = await openRow('AAA');
    change(first, 'a2');
    slow(100);
    save(first);
    await remove('BBB');
    await waitFor(() => expect(sentTo(PATCH)).toBe(2), { timeout: 3000 });
    await settled(opened);
    expect(saved()).toEqual({ AAA: 'a2' });
    expect(findSaved('BBB')).toBeUndefined();
    expect(findSaved('AAA')?.textContent).toContain('a2');
  });

  test('앞의 저장이 실패해도 뒤의 저장은 보내진다', async () => {
    openTab('variables');
    const [first, second] = [await openRow('AAA'), await openRow('BBB')];
    change(first, 'a2');
    change(second, 'b2');
    server.override.set(PATCH, () => {
      server.override.delete(PATCH);
      return { status: 500, body: { error: { code: 'internal', message: '' } } };
    });
    slow(50);
    save(first);
    save(second);
    await first.findByText('저장하지 못했습니다. 다시 시도해 주세요.');
    await waitFor(() => expect(saved()).toEqual({ AAA: 'a', BBB: 'b2' }));
    expect((first.getByLabelText('값') as HTMLTextAreaElement).value).toBe('a2');
  });

  test.each(['저장', '삭제'])('다른 줄을 %s해도 추가하려고 적은 것은 남는다', async (how) => {
    const opened = openTab('variables');
    await click('Variable 추가');
    await fill('NEW_KEY', 'typed');
    const row = await openRow('AAA');
    if (how === '저장') {
      change(row, 'a2');
      save(row);
      await waitFor(() => expect(saved().AAA).toBe('a2'));
      await waitFor(() => expect(findSaved('AAA')?.ariaExpanded).toBe('false'));
    } else {
      await remove('AAA');
      await isGone('AAA');
    }
    await settled(opened);
    expect((page().getByLabelText('이름') as HTMLInputElement).value).toBe('NEW_KEY');
    expect((page().getAllByLabelText('값')[0] as HTMLTextAreaElement).value).toBe('typed');
  });

  test('저장하는 동안 다른 줄에 적고 있으면, 저장이 끝나도 초점을 빼앗지 않는다', async () => {
    const opened = openTab('variables');
    const [first, second] = [await openRow('AAA'), await openRow('BBB')];
    change(first, 'a2');
    slow(50);
    save(first);
    second.getByLabelText('값').focus();
    await waitFor(() => expect(findSaved('AAA')?.ariaExpanded).toBe('false'));
    await settled(opened);
    expect(document.activeElement).toBe(second.getByLabelText('값'));
  });

  test('추가한 것을 저장하는 동안 다른 줄에 적고 있으면, 추가 칸만 닫히고 초점은 남는다', async () => {
    openTab('variables');
    const row = await openRow('BBB');
    await click('Variable 추가');
    await type('이름', 'NEW_KEY');
    slow(50);
    fireEvent.click(screen.getAllByRole('button', { name: '저장' })[0] as HTMLElement);
    row.getByLabelText('값').focus();
    await savedRow('NEW_KEY');
    await waitFor(() => expect(page().queryByLabelText('이름')).toBeNull());
    expect(document.activeElement).toBe(row.getByLabelText('값'));
  });

  test('저장한 칸에 초점이 있었으면 목록으로 옮겨 키보드로 이어 갈 수 있다', async () => {
    openTab('variables');
    const row = await openRow('AAA');
    change(row, 'a2');
    row.getByRole('button', { name: '저장' }).focus();
    save(row);
    await waitFor(() => expect(findSaved('AAA')?.ariaExpanded).toBe('false'));
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole('region', { name: 'Variables' })),
    );
  });

  test('add라는 변수의 줄을 고쳤다가 취소해도, 추가하려고 적은 것이 있으면 나갈 때 묻는다', async () => {
    server.setEnv(target, [{ name: 'add', value: 'a', secret: false }]);
    openTab('variables');
    await click('Variable 추가');
    await fill('NEW_KEY', 'typed');
    const row = await openRow('add');
    change(row, 'b');
    fireEvent.click(row.getByRole('button', { name: '취소' }));
    fireEvent.click(screen.getByRole('tab', { name: 'Overview' }));
    expect(await screen.findByRole('alertdialog')).toBeTruthy();
  });
});

describe('탭의 주소', () => {
  test.each([
    ['Secrets', 'Secrets'],
    ['VARIABLES', 'Variables'],
  ])('/app/my-app/%s도 소문자 주소와 같은 탭을 보인다', async (path, label) => {
    server.setEnv(target, [
      { name: 'API_KEY', value: SECRET, secret: true },
      { name: 'MODE', value: 'a', secret: false },
    ]);
    open(`/app/my-app/${path}`);
    expect((await screen.findByRole('tab', { name: label })).ariaSelected).toBe('true');
    await savedRow(label === 'Secrets' ? 'API_KEY' : 'MODE');
  });
});

describe('19. 저장하기 전의 안내', () => {
  test.each([
    [
      'secrets',
      'Secret',
      [
        /비밀번호, API 키처럼 숨겨야 하는 값/,
        /Dockerfile에 RUN --mount=type=secret,id=이름을 적어/,
        /‘다시 배포’를 눌러야 빌드에 반영/,
      ],
    ],
    [
      'variables',
      'Variable',
      [/숨기지 않아도 되는 값/, /Dockerfile에 ARG 이름을 적어/, /이미지에 남을 수 있습니다/],
    ],
  ] as const)(
    '%s: 무엇을 넣는지와 빌드에서 쓰는 방법을 비어 있을 때와 추가할 때 도움말로 볼 수 있다',
    async (tab, name, texts) => {
      openTab(tab);
      for (const text of texts) expect(await helpOf(`${name} 정보`)).toMatch(text);
      await click(`${name} 추가`);
      for (const text of texts) expect(await helpOf(`${name} 정보`)).toMatch(text);
    },
  );

  test('Secret: 브라우저 이름과 앞뒤 공백을 알리고 그대로 저장한다', async () => {
    openTab('secrets');
    await click('Secret 추가');
    await fill('VITE_KEY', 'x \n');
    expect(page().getByText(/누구나 볼 수 있는 값입니다/)).toBeTruthy();
    expect(page().getByText('값 뒤에 줄바꿈이 있습니다. 그대로 저장됩니다.')).toBeTruthy();
    await click('저장');
    await savedRow('VITE_KEY');
    expect(saved()).toEqual({ VITE_KEY: 'x \n' });
  });

  test('Variable: 브라우저 이름을 알리고 그대로 저장한다', async () => {
    openTab('variables');
    await click('Variable 추가');
    await fill('VITE_API_URL', '/api');
    expect(page().getByText(/누구나 볼 수 있는 값입니다/)).toBeTruthy();
    await click('저장');
    await savedRow('VITE_API_URL');
  });

  test('저장된 Secret을 비워 두면 빈 값이 된다고 알리고 막지 않는다', async () => {
    server.setEnv(target, [{ name: 'API_KEY', value: SECRET, secret: true }]);
    openTab('secrets');
    const row = await openRow('API_KEY');
    expect((row.getByLabelText('새 값') as HTMLTextAreaElement).value).toBe('');
    expect(row.getByText(/비워 두면 빈 값으로 저장됩니다/)).toBeTruthy();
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
    await fill('API_KEY', SECRET);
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

describe('22. 입력하는 동안 바꿀 수 없게 되면', () => {
  beforeEach(() =>
    server.setEnv(target, [
      { name: 'API_KEY', value: SECRET, secret: true },
      { name: 'MODE', value: 'saved-1', secret: false },
    ]),
  );

  describe.each(['승인 취소', '앱 삭제 중'])('%s', (why) => {
    const block = () => {
      if (why === '승인 취소') server.me = me('revoked');
      else target.state = 'deleting';
      comeBack();
    };

    test('고치던 Variable은 서버의 값을 보이고, 나갈 때 묻지 않는다', async () => {
      openTab('variables');
      const row = await openRow('MODE');
      fireEvent.change(row.getByLabelText('값'), { target: { value: 'typed' } });
      expect(leaves()).toBe(false);
      block();
      const value = row.getByLabelText('값') as HTMLTextAreaElement;
      await waitFor(() => expect(value.readOnly).toBe(true));
      expect(value.value).toBe('saved-1');
      expect(leaves()).toBe(true);
    });

    test('틀린 값을 고치던 중이면 그 이유도 사라진다', async () => {
      server.changeEnv(target.id, { set: [{ name: 'PORT', value: '3000', secret: false }] });
      openTab('variables');
      const row = await openRow('PORT');
      fireEvent.change(row.getByLabelText('값'), { target: { value: '0' } });
      await click('저장');
      await row.findByText(/^1~65535/);
      block();
      const value = row.getByLabelText('값') as HTMLTextAreaElement;
      await waitFor(() => expect([value.readOnly, value.value]).toEqual([true, '3000']));
      expect(row.queryByText(/^1~65535/)).toBeNull();
    });

    test.each([
      [
        '고치던 Secret',
        async () => {
          const row = await openRow('API_KEY');
          fireEvent.change(row.getByLabelText('새 값'), { target: { value: 'typed' } });
        },
      ],
      [
        '추가하던 것',
        async () => {
          await click('Secret 추가');
          await fill('NEW_KEY', 'typed');
        },
      ],
    ])('%s은 칸이 사라지고, 나갈 때 묻지 않는다', async (_, write) => {
      openTab('secrets');
      await write();
      expect(leaves()).toBe(false);
      block();
      await waitFor(() => expect(page().queryByRole('textbox')).toBeNull());
      expect(leaves()).toBe(true);
    });
  });
});

describe('저장하지 않고 나가기', () => {
  test('탭을 옮기면 묻고, 계속 입력을 고르면 입력이 남는다', async () => {
    const { router } = openTab('secrets');
    await click('Secret 추가');
    await fill('API_KEY', SECRET);
    fireEvent.click(screen.getByRole('tab', { name: 'Variables' }));
    const dialog = await screen.findByRole('alertdialog', { name: '저장하지 않고 나갈까요?' });
    fireEvent.click(within(dialog).getByRole('button', { name: '계속 입력' }));
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
    expect(router.state.location.pathname).toBe('/app/my-app/secrets');
    expect((await field('값')).value).toBe(SECRET);

    fireEvent.click(screen.getByRole('tab', { name: 'Variables' }));
    fireEvent.click(
      within(await screen.findByRole('alertdialog')).getByRole('button', { name: '나가기' }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/my-app/variables'));
  });

  test('줄에서 값을 고치다 나가도 묻고, 취소하거나 저장한 뒤에는 묻지 않는다', async () => {
    server.setEnv(target, [{ name: 'MODE', value: 'a', secret: false }]);
    const { router } = openTab('variables');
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
