import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { createMemoryRouter } from 'react-router';
import { beforeEach, describe, expect, test, vi } from 'vitest';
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
let now = 0;
/** 60Hz로 화면을 진행한다. 앞서 진행한 시각에서 이어 간다. */
function advance(seconds: number) {
  now = Math.max(now, performance.now());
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

describe('눈덩이', () => {
  const SURFACE = 300;
  let base: number;

  /** 눈이 가득 쌓인 카드 하나만 화면에 있는 첫 화면. 카드는 x 200~700, y 300~500이다. */
  beforeEach(async () => {
    today('2026-12-25T12:00:00');
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1000);
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(700);
    vi.stubGlobal('innerHeight', 700);
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: Element,
    ) {
      if (this.getAttribute('aria-label') === '예시: 앱 구성') {
        return new DOMRect(200, SURFACE, 500, 200);
      }
      return this.hasAttribute('data-snow')
        ? new DOMRect(0, -5000, 400, 48)
        : new DOMRect(0, 0, 1000, 3000);
    });
  });
  const openSnowy = async () => {
    const router = await open();
    await waitFor(() => expect(canvases()).toBeGreaterThan(0));
    advance(90);
    base = canvases();
    return router;
  };

  /** 눈덩이마다 하나씩 더해지는 그림의 자리. */
  const balls = () =>
    [...document.querySelectorAll('canvas')].slice(base).map(({ style }) => {
      const [x = 0, y = 0] = (style.transform.match(/-?[\d.]+(?=px)/g) ?? []).map(Number);
      const half = Number.parseFloat(style.width) / 2;
      return { x: x + half, y: y + half };
    });
  const card = () => screen.getByRole('figure', { name: '예시: 앱 구성' });
  const at = (x: number, y: number, more = {}) => ({
    clientX: x,
    clientY: y,
    pointerType: 'mouse',
    pointerId: 1,
    isPrimary: true,
    ...more,
  });
  const slide = (from: number, to: number, y: number, more = {}) => {
    for (let i = 0; i <= 30; i++) {
      fireEvent.pointerMove(card(), at(from + ((to - from) * i) / 30, y, more));
      advance(1 / 60);
    }
  };
  const TOUCH = { pointerType: 'touch' };

  test('마우스를 옆으로 움직이면 카드 위에 생기고, 누르면 흩어져 없어진다', async () => {
    await openSnowy();
    slide(300, 450, SURFACE - 4);
    fireEvent.pointerMove(card(), at(450, 100));
    advance(4);
    const [ball, ...more] = balls();
    if (!ball) throw new Error('no ball');
    expect(more).toEqual([]);
    expect(ball.x).toBeGreaterThan(420);
    expect(ball.y).toBeGreaterThan(SURFACE - 60);
    expect(ball.y).toBeLessThan(SURFACE);
    // 다른 곳을 누르면 그대로다.
    fireEvent.pointerDown(card(), at(ball.x, 450));
    advance(0.1);
    expect(balls()).toHaveLength(1);
    fireEvent.pointerDown(card(), at(ball.x, ball.y));
    advance(0.1);
    expect(balls()).toEqual([]);
  });

  test.each([
    ['화면에 있는 동안', 0],
    ['화면 밖에 있는 동안에도', 2500],
  ])('%s 눈덩이가 내리는 눈을 맞아 커지고, 눈 위에 그대로 있다', async (_, distance) => {
    // 눈덩이의 둘레를 그린 점에서 반지름을 구한다.
    const radii = new Map<HTMLCanvasElement, number>();
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (
      this: HTMLCanvasElement,
    ) {
      const drawing: Record<string, unknown> = {
        clearRect: () => radii.set(this, 0),
        lineTo: (x: number, y: number) =>
          radii.set(this, Math.max(radii.get(this) ?? 0, Math.hypot(x, y))),
      };
      return new Proxy(drawing, {
        get: (target, name: string) => target[name] ?? (() => ({ addColorStop: () => undefined })),
        set: () => true,
      }) as never;
    });
    let scrolled = 0;
    vi.spyOn(window, 'scrollY', 'get').mockImplementation(() => scrolled);
    const scrollTo = (y: number) => {
      scrolled = y;
      window.dispatchEvent(new Event('scroll'));
      advance(1 / 60);
    };
    const radius = () => {
      const [drawn, ...more] = [...document.querySelectorAll('canvas')].slice(base);
      if (!drawn || more.length > 0) throw new Error('not one ball');
      return radii.get(drawn) ?? 0;
    };
    await openSnowy();
    slide(300, 340, SURFACE - 4);
    fireEvent.pointerMove(card(), at(340, 100));
    advance(4);
    const before = { radius: radius(), x: balls()[0]?.x ?? 0 };
    scrollTo(distance);
    advance(90);
    scrollTo(0);
    expect(radius()).toBeGreaterThan(before.radius + 3);
    const [ball] = balls();
    expect(ball?.x).toBeCloseTo(before.x, 0);
    expect(ball?.y).toBeGreaterThan(SURFACE - 19 - radius());
    expect(ball?.y).toBeLessThan(SURFACE - 0.8 * radius());
  });

  test('카드 끝에서 떨어지는 중에도 눌러 흩뜨릴 수 있다', async () => {
    await openSnowy();
    slide(500, 700, SURFACE - 4);
    for (let i = 0; i < 120 && (balls()[0]?.y ?? 0) < SURFACE + 60; i++) advance(1 / 60);
    const [ball] = balls();
    if (!ball) throw new Error('no ball');
    expect(ball.x).toBeGreaterThan(700);
    fireEvent.pointerDown(document.body, at(ball.x, ball.y));
    advance(1 / 60);
    expect(balls()).toEqual([]);
  });

  test('마우스를 누른 채 움직이면 글자를 고르는 것이라 구르지 않는다', async () => {
    await openSnowy();
    slide(300, 500, SURFACE - 4, { buttons: 1 });
    expect(balls()).toEqual([]);
  });

  test('손가락을 옆으로 밀면 구르고, 떼어도 흩어지거나 아래의 링크가 눌리지 않는다', async () => {
    const router = await openSnowy();
    const start = at(300, SURFACE + 15, TOUCH);
    fireEvent.pointerDown(card(), start);
    slide(300, 450, SURFACE + 15, TOUCH);
    fireEvent.pointerUp(card(), at(450, SURFACE + 15, TOUCH));
    const [link] = screen.getAllByRole('link', { name: '시작하기' });
    if (!link) throw new Error('no link');
    fireEvent.click(link);
    expect(router.state.location.pathname).toBe('/');
    advance(4);
    const [ball] = balls();
    if (!ball) throw new Error('no ball');

    // 짧게 누르면 흩어진다.
    fireEvent.pointerDown(card(), at(ball.x, ball.y, TOUCH));
    advance(0.05);
    expect(balls()).toHaveLength(1);
    fireEvent.pointerUp(card(), at(ball.x + 2, ball.y, TOUCH));
    advance(0.05);
    expect(balls()).toEqual([]);
  });

  // iOS Safari는 45px까지 흔들려도 탭으로 보고 click을 보낸다.
  test.each([
    ['조금 흔들려도 버튼은 눌린다', [12], true],
    ['45px까지 흔들려도 버튼은 눌린다', [20, 45], true],
    ['분명히 옆으로 밀면 버튼은 눌리지 않는다', [20, 45, 60], false],
    ['옆으로 밀었다가 되돌아와도 버튼은 눌리지 않는다', [20, 60, 20, 2], false],
  ])('눈 쌓인 버튼의 윗부분에서 손가락이 %s', async (_, offsets, isPressed) => {
    const button = new DOMRect(400, 600, 114, 48);
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (
      this: Element,
    ) {
      if (this.matches('a[data-snow]') && this.textContent === '시작하기') return button;
      return this.hasAttribute('data-snow')
        ? new DOMRect(0, -5000, 400, 48)
        : new DOMRect(0, 0, 1000, 3000);
    });
    const router = await openSnowy();
    const [link] = screen.getAllByRole('link', { name: '시작하기' });
    if (!link) throw new Error('no link');
    const pressed = vi.fn();
    link.addEventListener('click', pressed);
    const y = button.y + 6;
    fireEvent.pointerDown(link, at(430, y, TOUCH));
    for (const offset of offsets) {
      fireEvent.pointerMove(link, at(430 + offset, y, TOUCH));
      advance(1 / 60);
    }
    // 눈이 있는 자리라 눈덩이도 잡혔다.
    expect(balls()).not.toEqual([]);
    fireEvent.pointerUp(link, at(430 + (offsets.at(-1) ?? 0), y, TOUCH));
    fireEvent.click(link);
    expect(pressed).toHaveBeenCalledTimes(isPressed ? 1 : 0);
    const path = isPressed ? '/login' : '/';
    await waitFor(() => expect(router.state.location.pathname).toBe(path));
  });

  test('손가락을 위아래로 밀어 브라우저가 스크롤하면 구르지 않는다', async () => {
    await openSnowy();
    fireEvent.pointerDown(card(), at(300, SURFACE - 4, TOUCH));
    for (let i = 1; i <= 20; i++) {
      fireEvent.pointerMove(card(), at(300 + i / 5, SURFACE - 4 - i * 6, TOUCH));
      advance(1 / 60);
    }
    fireEvent.pointerCancel(card(), at(304, 0, TOUCH));
    advance(1);
    expect(balls()).toEqual([]);
  });

  test.each([
    ['왼쪽 끝', 15, 1, 0],
    ['왼쪽 끝보다 안쪽', 60, 1, 1],
    ['오른쪽 끝', 985, -1, 0],
    ['오른쪽 끝보다 안쪽', 940, -1, 1],
  ])(
    '바닥의 눈을 창의 %s(x %i)에서 가운데로 밀 때, 뒤로 가기 자리에서만 구르지 않는다',
    async (_, from, way, count) => {
      await openSnowy();
      // 바닥의 눈은 창의 왼쪽 끝부터 오른쪽 끝까지 쌓인다.
      const y = 700 - 4;
      fireEvent.pointerDown(document.body, at(from, y, TOUCH));
      for (let i = 1; i <= 20; i++) {
        fireEvent.pointerMove(document.body, at(from + way * i * 10, y, TOUCH));
        advance(1 / 60);
      }
      expect(balls()).toHaveLength(count);
    },
  );

  test('세로 스크롤과 확대는 브라우저에 맡기고, 확대했거나 눈이 그치면 모두 돌려준다', async () => {
    const viewport = Object.assign(new EventTarget(), { scale: 1 });
    vi.stubGlobal('visualViewport', viewport);
    await openSnowy();
    const page = document.querySelector<HTMLElement>('[data-winter]');
    if (!page) throw new Error('no page');
    const action = () => page.style.touchAction;
    expect(action().split(' ').sort()).toEqual(['pan-y', 'pinch-zoom']);
    viewport.scale = 2;
    viewport.dispatchEvent(new Event('resize'));
    expect(action()).toBe('');
    viewport.scale = 1;
    viewport.dispatchEvent(new Event('resize'));
    expect(action()).not.toBe('');
    motion.matches = true;
    motion.dispatchEvent(new Event('change'));
    await waitFor(() => expect(canvases()).toBe(0));
    expect(action()).toBe('');
  });
});
