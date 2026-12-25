import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { createMemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import { App, routes } from '../App';
import { createQueryClient } from '../queries';
import { FakeServer } from '../test/server';

// jsdom에는 캔버스 그리기, 배치, 크기 관찰, 움직임 설정이 없다.
let frames: Map<number, FrameRequestCallback>;
let observed: Set<object>;
let motion: EventTarget & { matches: boolean };

beforeEach(() => {
  new FakeServer();
  frames = new Map();
  observed = new Set();
  motion = Object.assign(new EventTarget(), { matches: false });
  let id = 0;
  vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => {
    frames.set(++id, callback);
    return id;
  });
  vi.stubGlobal('cancelAnimationFrame', (frame: number) => frames.delete(frame));
  vi.stubGlobal('matchMedia', () => motion);
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {
        observed.add(this);
      }
      unobserve() {}
      disconnect() {
        observed.delete(this);
      }
    },
  );
  const context = new Proxy(
    {},
    { get: () => () => ({ addColorStop: () => undefined }), set: () => true },
  );
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(context as never);
  vi.spyOn(Element.prototype, 'getBoundingClientRect').mockReturnValue(
    new DOMRect(0, 300, 400, 48),
  );
});

const today = (date: string) => vi.useFakeTimers({ toFake: ['Date'], now: new Date(date) });
const canvases = () => document.querySelectorAll('canvas').length;
/** 60Hz로 화면을 진행한다. */
function advance(seconds: number) {
  let now = performance.now();
  for (let i = 0; i < seconds * 60; i++) {
    now += 1000 / 60;
    const due = [...frames.values()];
    frames.clear();
    for (const callback of due) callback(now);
  }
}
async function open() {
  const router = createMemoryRouter(routes, { initialEntries: ['/'] });
  render(<App router={router} queryClient={createQueryClient()} />);
  await screen.findByRole('heading', { level: 1 });
  return router;
}
/** 계속 이어지는 그리기가 있는지. 다른 컴포넌트가 한 번만 쓰는 프레임은 흘려 보낸다. */
function isDrawing() {
  advance(0.1);
  return frames.size > 0;
}
/** 눈을 그리는 코드를 받을 시간을 준 뒤에도 눈이 없는지 본다. */
async function expectNoSnow() {
  await new Promise((resolve) => setTimeout(resolve, 400));
  expect(canvases()).toBe(0);
  expect(isDrawing()).toBe(false);
}

test.each(['2026-12-01T12:00:00', '2027-01-15T12:00:00', '2027-02-28T12:00:00'])(
  '%s: 첫 화면에 눈이 내리고, 화면 읽기 프로그램에는 드러나지 않는다',
  async (date) => {
    today(date);
    await open();
    await waitFor(() => expect(canvases()).toBeGreaterThan(0));
    for (const canvas of document.querySelectorAll('canvas')) {
      expect(canvas.closest('[aria-hidden="true"]')).not.toBeNull();
    }
    expect(screen.queryByRole('button')).toBeNull();
  },
);

test.each(['2026-11-30T12:00:00', '2027-03-01T12:00:00', '2027-07-01T12:00:00'])(
  '%s: 다른 달에는 눈도 겨울 배경도 없다',
  async (date) => {
    today(date);
    await open();
    await expectNoSnow();
    expect(document.querySelector('[data-winter]')).toBeNull();
  },
);

test('움직임을 줄이라는 설정이면 눈이 내리지 않고, 보는 중에 바꿔도 바로 따른다', async () => {
  today('2026-12-25T12:00:00');
  motion.matches = true;
  await open();
  await expectNoSnow();
  motion.matches = false;
  motion.dispatchEvent(new Event('change'));
  await waitFor(() => expect(canvases()).toBeGreaterThan(0));
  motion.matches = true;
  motion.dispatchEvent(new Event('change'));
  await waitFor(() => expect(canvases()).toBe(0));
  expect(isDrawing()).toBe(false);
});

test('눈이 쌓인 버튼도 한 번에 눌리고, 화면을 떠나면 남는 것이 없다', async () => {
  today('2026-12-25T12:00:00');
  const added = vi.spyOn(EventTarget.prototype, 'addEventListener');
  const router = await open();
  await waitFor(() => expect(canvases()).toBeGreaterThan(0));
  advance(60);
  const snowing = observed.size;

  const [start] = screen.getAllByRole('link', { name: '시작하기' });
  if (!start) throw new Error('no start button');
  const at = { clientX: 200, clientY: 299, pointerType: 'mouse' };
  fireEvent.pointerDown(start, at);
  fireEvent.pointerUp(start, at);
  fireEvent.click(start, at);
  await screen.findByRole('link', { name: 'GitHub로 로그인' });
  expect(router.state.location.pathname).toBe('/login');

  expect(canvases()).toBe(0);
  expect(isDrawing()).toBe(false);
  expect(observed.size).toBeLessThan(snowing);
  // 눈이 건 이벤트는 모두 풀렸다.
  const signals = added.mock.calls
    .filter(([type]) => ['scroll', 'pointerdown', 'pointerup', 'visibilitychange'].includes(type))
    .map(([, , options]) => (typeof options === 'object' ? options.signal : undefined))
    .filter((signal) => signal !== undefined);
  expect(signals.length).toBeGreaterThan(0);
  for (const signal of signals) expect(signal?.aborted).toBe(true);
});

test('보지 않는 탭에서는 멈추고, 돌아오면 이어서 내린다', async () => {
  today('2026-12-25T12:00:00');
  await open();
  await waitFor(() => expect(canvases()).toBeGreaterThan(0));
  expect(isDrawing()).toBe(true);
  const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true);
  document.dispatchEvent(new Event('visibilitychange'));
  expect(isDrawing()).toBe(false);
  hidden.mockReturnValue(false);
  document.dispatchEvent(new Event('visibilitychange'));
  expect(isDrawing()).toBe(true);
});
