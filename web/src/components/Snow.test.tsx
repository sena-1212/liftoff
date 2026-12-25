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

test.each([
  ['바탕을 누르면 그 자리의 눈송이가 흩어진다', 'heading', true],
  ['카드를 누르면 그 뒤로 내리는 눈은 그대로다', 'figure', false],
] as const)('%s', async (_, role, isSeen) => {
  today('2026-12-25T12:00:00');
  // 캔버스마다 마지막 프레임에 찍은 눈의 자리를 적는다.
  const drawn = new Map<HTMLCanvasElement, { x: number; y: number }[]>();
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (
    this: HTMLCanvasElement,
  ) {
    const drawing: Record<string, unknown> = {
      clearRect: () => drawn.set(this, []),
      drawImage: (_: unknown, x: number, y: number, size: number) =>
        drawn.get(this)?.push({ x: x + size / 2, y: y + size / 2 }),
    };
    return new Proxy(drawing, {
      get: (target, name: string) => target[name] ?? (() => ({ addColorStop: () => undefined })),
      set: () => true,
    }) as never;
  });
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1000);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(700);
  await open();
  await waitFor(() => expect(canvases()).toBeGreaterThan(0));
  advance(5);

  // 누르기 전에는 내리는 눈을 그리는 캔버스에만 찍힌다.
  const [sky, ...others] = [...drawn].filter(([, spots]) => spots.length > 0);
  expect(others).toEqual([]);
  // 왼쪽에는 눈이 쌓이는 카드의 윗면이 있다.
  const flake = sky?.[1].find(({ x, y }) => x > 500 && x < 900 && y > 100 && y < 600);
  const [target] = screen.getAllByRole(role);
  if (!sky || !flake || !target) throw new Error('no flake or target');
  fireEvent.pointerDown(target, { clientX: flake.x, clientY: flake.y, pointerType: 'mouse' });
  advance(1 / 60);
  const pieces = [...drawn].filter(([canvas]) => canvas !== sky[0]).flatMap(([, spots]) => spots);
  expect(pieces.length > 0).toBe(isSeen);
  for (const { x, y } of pieces) expect(Math.hypot(x - flake.x, y - flake.y)).toBeLessThan(12);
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

test.each([
  ['카드가 화면 가운데로 바로 들어올 때', 900],
  ['카드보다 그 위의 눈이 먼저 들어올 때', 498],
])('%s: 화면 밖에서 쌓인 눈이 들어오는 순간부터 보인다', async (_, distance) => {
  today('2026-12-25T12:00:00');
  // 그릴 때마다 캔버스에 마지막으로 그린 눈의 가장 높은 곳(위가 0)을 적는다.
  const tops = new Map<HTMLCanvasElement, number>();
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (
    this: HTMLCanvasElement,
  ) {
    const drawing: Record<string, unknown> = {
      clearRect: () => tops.set(this, Number.POSITIVE_INFINITY),
      quadraticCurveTo: (_: number, y: number) => tops.set(this, Math.min(tops.get(this) ?? y, y)),
    };
    return new Proxy(drawing, {
      get: (target, name: string) => target[name] ?? (() => ({ addColorStop: () => undefined })),
      set: () => true,
    }) as never;
  });
  let scrolled = 0;
  vi.spyOn(window, 'scrollY', 'get').mockImplementation(() => scrolled);
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1000);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(700);
  // 첫 화면의 예시 카드만 화면 아래에 있다.
  vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
    return this.tagName === 'FIGURE'
      ? new DOMRect(0, 1200 - scrolled, 400, 100)
      : new DOMRect(0, -scrolled, 1000, 48);
  });
  await open();
  await waitFor(() => expect(canvases()).toBeGreaterThan(0));
  advance(400);

  const outside = new Map(tops);
  scrolled = distance;
  window.dispatchEvent(new Event('scroll'));
  advance(1 / 60);
  const entered = new Map(tops);
  advance(1);
  const rises = [...outside].map(([canvas, top]) => top - (entered.get(canvas) ?? top));
  expect(rises.filter((rise) => rise > 5)).toHaveLength(screen.getAllByRole('figure').length);
  for (const [canvas, top] of entered) expect(tops.get(canvas)).toBeCloseTo(top, 0);
});
