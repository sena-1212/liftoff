import css from './scene.module.css';
import { COLUMN, Grains, type Ledge, Pace, Pile, Snowfall } from './sim';

const FLOOR_LIMIT = 30;
/** 쌓인 눈 그림에서 윗면 선 위와 아래로 남기는 칸. */
const ABOVE = 6;
const BELOW = 16;

interface Spot extends Ledge {
  element?: HTMLElement;
  canvas: HTMLCanvasElement;
  context: CanvasRenderingContext2D;
  /** 윗면의 페이지 안 높이. 바닥은 쓰지 않는다. */
  top: number;
  /** 모서리의 둥근 정도. */
  corner: number;
  paint?: CanvasGradient;
  /** 크기가 바뀌어 캔버스를 다시 맞춰야 한다. 화면에 가까워질 때 맞춘다. */
  isStale: boolean;
  /** 마지막으로 그린 뒤 눈의 모양이 바뀌었다. */
  hasChanged: boolean;
  isVisible: boolean;
}

/**
 * layer 안에 눈을 그리고, page에서 `data-snow`가 붙은 요소의 윗면과 화면 맨 아래에 쌓는다.
 * 돌려준 함수를 부르면 그림, 이벤트, 타이머를 모두 정리한다.
 */
export function startSnow(page: HTMLElement, layer: HTMLElement): () => void {
  const sky = createCanvas(css.sky);
  const front = createCanvas(css.front);
  if (!sky || !front) return () => undefined;
  const stopping = new AbortController();
  const { signal } = stopping;

  const spots: Spot[] = [];
  const unseen = { hasChanged: false, isVisible: false };
  for (const element of page.querySelectorAll<HTMLElement>('[data-snow]')) {
    const drawn = createCanvas(css.pile);
    if (!drawn) continue;
    const { width, height } = element.getBoundingClientRect();
    const pile = new Pile({ width, limit: Math.min(15, 5 + height * 0.08) });
    const corner = Number.parseFloat(getComputedStyle(element).borderTopLeftRadius) || 0;
    spots.push({ ...drawn, element, pile, corner, x: 0, y: 0, top: 0, isStale: true, ...unseen });
  }
  let width = layer.clientWidth;
  let height = layer.clientHeight;
  const ground = createCanvas(css.floor);
  let floor: Spot | undefined;
  if (ground) {
    const pile = new Pile({ width, limit: FLOOR_LIMIT, open: true });
    floor = {
      ...ground,
      pile,
      isFloor: true,
      corner: 0,
      x: 0,
      y: 0,
      top: 0,
      isStale: true,
      ...unseen,
    };
    spots.push(floor);
  }
  layer.append(sky.canvas, front.canvas, ...spots.map(({ canvas }) => canvas));

  const snowfall = new Snowfall(width, height, countFor(width, height));
  const grains = new Grains();
  const pace = new Pace();
  const sprites = createSprites();
  let share = 1;
  let scrolled = window.scrollY;
  let seen = scrolled;

  // 자리와 크기는 배치가 바뀐 뒤 여기서만 읽는다. 프레임마다 읽지 않는다.
  const measure = () => {
    scrolled = window.scrollY;
    const origin = page.getBoundingClientRect();
    const boxes = spots.map((spot) => spot.element?.getBoundingClientRect());
    const { clientWidth, clientHeight } = layer;
    if (clientWidth !== width || clientHeight !== height) {
      [width, height] = [clientWidth, clientHeight];
      snowfall.resize(width, height, Math.round(countFor(width, height) * share));
    }
    // 눈송이는 흐릿해서 해상도를 낮춰도 티가 나지 않는다.
    if (resizeCanvas(sky, width, height, 1.5)) drawSky(sky, snowfall, sprites);
    spots.forEach((spot, i) => {
      const box = boxes[i];
      if (box) {
        spot.x = box.left;
        spot.top = box.top + scrolled;
        const x = box.left - origin.left;
        const y = box.top - origin.top - spot.pile.limit - ABOVE;
        spot.canvas.style.transform = `translate(${x}px, ${y}px)`;
      } else {
        spot.y = window.innerHeight;
      }
      spot.pile.resize(box?.width ?? width);
      spot.isStale = true;
    });
  };

  let frame = 0;
  let last = 0;
  let turn = 0;
  let hasGrains = false;

  const tick = (now: number) => {
    frame = requestAnimationFrame(tick);
    const passed = (now - last) / 1000;
    last = now;
    // 오래 멈췄다 돌아오면 눈이 순간 이동하지 않게 멈춘 자리에서 이어 간다.
    const seconds = passed > 0.25 || passed < 0 ? 1 / 60 : passed;
    if (pace.isTooSlow(seconds) && share > 0.35) {
      share *= 0.7;
      snowfall.count = Math.round(countFor(width, height) * share);
    }
    if (scrolled !== seen) snowfall.scroll(scrolled - seen, floor);
    seen = scrolled;

    const visible: Spot[] = [];
    for (const spot of spots) {
      if (!spot.isFloor) spot.y = spot.top - scrolled;
      if (spot.isStale && spot.y > -height && spot.y < height * 2) {
        refresh(spot);
        spot.isStale = false;
      }
      if (spot.y > -BELOW && spot.y - spot.pile.limit <= height) visible.push(spot);
      // 화면 밖에도 눈은 내린다. 스크롤해 내려가면 이미 쌓인 눈이 보인다.
      else if (Math.random() < spot.pile.width * 0.011 * seconds) {
        spot.pile.land(Math.random() * spot.pile.width, 19);
      }
    }
    snowfall.step(seconds, visible);
    grains.step(seconds);
    turn++;
    spots.forEach((spot, i) => {
      if (spot.pile.step(seconds)) spot.hasChanged = true;
      const wasVisible = spot.isVisible;
      spot.isVisible = visible.includes(spot);
      if (!spot.hasChanged || !spot.isVisible) return;
      // 쌓이는 변화는 아주 느려 네 프레임에 한 번, 화면에 들어올 때와 털릴 때는 바로 그린다.
      if (!wasVisible || hasGrains || (turn + i) % 4 === 0) {
        drawPile(spot);
        spot.hasChanged = false;
      }
    });
    drawSky(sky, snowfall, sprites);
    if (hasGrains || grains.list.length > 0) drawGrains(front, grains, sprites, width, height);
    if (hasGrains !== grains.list.length > 0) {
      hasGrains = !hasGrains;
      front.canvas.style.visibility = hasGrains ? 'visible' : 'hidden';
    }
  };

  const run = () => {
    cancelAnimationFrame(frame);
    if (document.hidden) return;
    last = performance.now();
    frame = requestAnimationFrame(tick);
  };

  const press = (event: PointerEvent) => {
    // 터치는 스크롤이 아닌 것이 분명해진 뒤에 턴다.
    if ((event.pointerType === 'touch') !== (event.type === 'pointerup')) return;
    const { clientX: x, clientY: y, target } = event;
    const isTouch = event.pointerType === 'touch';
    const reach = isTouch ? 46 : 40;
    let isShaken = false;
    for (const spot of spots) {
      const at = x - spot.x;
      if (at < 0 || at > spot.pile.width) continue;
      const surface = spot.isFloor ? spot.y : spot.top - scrolled;
      const isOnSnow = y > surface - spot.pile.at(at) - 8 && y < surface + 6;
      // 버튼과 링크는 어디를 눌러도 위에 쌓인 눈이 털린다.
      const isPressed =
        spot.element?.matches('a, button') &&
        target instanceof Node &&
        spot.element.contains(target);
      if (!isOnSnow && !isPressed) continue;
      resizeCanvas(front, width, height, 1.5);
      grains.burst(x, spot.x, surface, spot.pile.shake(at, reach), spot.isFloor ? 190 : 0);
      isShaken = true;
    }
    // 눈이 쌓이는 카드와 버튼은 그 뒤로 내리는 눈을 가린다.
    if (isShaken || (target instanceof Element && target.closest('[data-snow]'))) return;
    const flake = snowfall.pick(x, y, isTouch ? 24 : 14);
    if (!flake) return;
    resizeCanvas(front, width, height, 1.5);
    grains.puff(flake);
  };

  // 배치가 끝난 뒤 프레임마다 많아야 한 번 불린다.
  const observer = new ResizeObserver(measure);
  observer.observe(page);
  observer.observe(layer);
  for (const { element } of spots) if (element) observer.observe(element);
  // 휴대폰의 주소창이 접히면 배치는 그대로고 화면 맨 아래만 옮겨 간다.
  window.addEventListener(
    'resize',
    () => {
      for (const spot of spots) if (spot.isFloor) spot.y = window.innerHeight;
    },
    { signal },
  );
  window.addEventListener(
    'scroll',
    () => {
      scrolled = window.scrollY;
    },
    { signal, passive: true },
  );
  window.addEventListener('pointerdown', press, { signal, passive: true });
  window.addEventListener('pointerup', press, { signal, passive: true });
  document.addEventListener('visibilitychange', run, { signal });
  measure();
  run();

  return () => {
    stopping.abort();
    observer.disconnect();
    cancelAnimationFrame(frame);
    layer.replaceChildren();
  };
}

interface Drawing {
  canvas: HTMLCanvasElement;
  context: CanvasRenderingContext2D;
}

function createCanvas(className: string | undefined): Drawing | undefined {
  const canvas = document.createElement('canvas');
  const context = canvas.getContext('2d');
  if (!context) return undefined;
  canvas.className = className ?? '';
  canvas.width = 0;
  return { canvas, context };
}

/** 화면 넓이에 맞춘 눈송이 수. 휴대폰은 더 적다. */
function countFor(width: number, height: number) {
  const count = Math.min(260, (width * height) / 5400);
  return Math.round(width < 768 ? count * 0.85 : count);
}

/** 캔버스의 크기를 맞춘다. 바뀌었으면 true. */
function resizeCanvas({ canvas, context }: Drawing, width: number, height: number, most: number) {
  const ratio = Math.min(window.devicePixelRatio || 1, most);
  const [w, h] = [Math.ceil(width * ratio), Math.ceil(height * ratio)];
  if (canvas.width === w && canvas.height === h) return false;
  canvas.width = w;
  canvas.height = h;
  canvas.style.width = `${w / ratio}px`;
  canvas.style.height = `${h / ratio}px`;
  context.setTransform(ratio, 0, 0, ratio, 0, 0);
  return true;
}

/** 캔버스를 쌓인 눈의 크기에 맞추고 다시 그린다. */
function refresh(spot: Spot) {
  const height = spot.pile.limit + ABOVE + (spot.isFloor ? 0 : BELOW);
  if (resizeCanvas(spot, spot.pile.width, height, 2)) spot.paint = createPaint(spot);
  drawPile(spot);
}

function createPaint({ context, pile, isFloor }: Spot) {
  if (isFloor) {
    const paint = context.createLinearGradient(0, ABOVE, 0, ABOVE + pile.limit);
    paint.addColorStop(0, '#ffffff');
    paint.addColorStop(1, '#d3e1f0');
    return paint;
  }
  // 흰 카드 위에 흘러내린 아랫부분은 그늘지게 해 카드와 구별한다.
  const depth = pile.limit + 3;
  const paint = context.createLinearGradient(0, ABOVE, 0, ABOVE + depth);
  paint.addColorStop(0, '#ffffff');
  paint.addColorStop((pile.limit - 3) / depth, '#f7fafd');
  paint.addColorStop(pile.limit / depth, '#e3ecf6');
  paint.addColorStop(1, '#bdd0e5');
  return paint;
}

function drawPile({ context, pile, corner, paint, isFloor }: Spot) {
  const base = ABOVE + pile.limit;
  const { shown, width } = pile;
  context.clearRect(0, 0, width + COLUMN, base + BELOW);
  // 둥근 모서리에서는 눈도 모서리를 따라 내려앉는다.
  const drop = (x: number) => {
    const near = corner - Math.min(x, width - x);
    return near > 0 ? corner - Math.sqrt(Math.max(0, corner ** 2 - near ** 2)) : 0;
  };
  const place = (i: number) => Math.min(width, i * COLUMN);
  context.beginPath();
  context.moveTo(0, base + drop(0) - (shown[0] ?? 0));
  for (let i = 0; i < shown.length; i++) {
    const x = place(i);
    const y = base + drop(x) - (shown[i] ?? 0);
    const next = place(i + 1);
    const nextY = base + drop(next) - (shown[i + 1] ?? shown[i] ?? 0);
    context.quadraticCurveTo(x, y, (x + next) / 2, (y + nextY) / 2);
  }
  if (isFloor) {
    // 흰 카드가 뒤로 지나가도 윗면이 보이게 옅은 선을 긋는다.
    context.strokeStyle = 'rgb(140 168 201 / 0.55)';
    context.stroke();
  }
  // 아랫면은 카드 위로 살짝 흘러내린다.
  for (let i = shown.length - 1; i >= 0; i--) {
    const x = place(i);
    const lip = isFloor ? 0 : Math.min(3.2, (shown[i] ?? 0) * (0.22 + 0.1 * Math.sin(x / 11)));
    context.lineTo(x, base + drop(x) + lip);
  }
  context.closePath();
  context.fillStyle = paint ?? '#ffffff';
  context.fill();
}

type Sprites = Record<'near' | 'mid' | 'far' | 'grain', HTMLCanvasElement>;

/** 눈송이 그림을 한 번만 그려 두고 크기를 바꿔 찍는다. */
function createSprites(): Sprites {
  const draw = (size: number, stops: [number, string][]) => {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = size;
    const context = canvas.getContext('2d');
    if (context) {
      const half = size / 2;
      const paint = context.createRadialGradient(half, half, 0, half, half, half);
      for (const [at, color] of stops) paint.addColorStop(at, color);
      context.fillStyle = paint;
      context.fillRect(0, 0, size, size);
    }
    return canvas;
  };
  return {
    // 아주 가까운 눈은 초점이 맞지 않아 흐리다.
    near: draw(32, [
      [0, 'rgb(255 255 255 / 0.95)'],
      [0.5, 'rgb(255 255 255 / 0.72)'],
      [1, 'rgb(255 255 255 / 0)'],
    ]),
    mid: draw(12, [
      [0, '#ffffff'],
      [0.66, '#ffffff'],
      [1, 'rgb(255 255 255 / 0)'],
    ]),
    // 큰 그림을 몇 px로 줄이면 움직일 때 깜빡여서 작게 따로 그린다.
    far: draw(6, [
      [0, '#ffffff'],
      [0.35, '#ffffff'],
      [1, 'rgb(255 255 255 / 0)'],
    ]),
    // 흰 카드 앞에서도 보이게 옅은 푸른빛을 넣는다.
    grain: draw(12, [
      [0, '#e4eef8'],
      [0.5, 'rgb(214 228 242 / 0.95)'],
      [1, 'rgb(200 218 237 / 0)'],
    ]),
  };
}

function drawSky({ context }: Drawing, { flakes, width, height }: Snowfall, sprites: Sprites) {
  context.clearRect(0, 0, width, height);
  for (const { x, y, radius, depth, opacity, age } of flakes) {
    if (age <= 0) continue;
    const [sprite, spread] =
      depth > 0.82 ? [sprites.near, 3.4] : depth > 0.35 ? [sprites.mid, 2.9] : [sprites.far, 4.8];
    const size = radius * spread;
    context.globalAlpha = opacity * Math.min(1, age / 1.2);
    context.drawImage(sprite, x - size / 2, y - size / 2, size, size);
  }
  context.globalAlpha = 1;
}

function drawGrains(
  { context }: Drawing,
  { list }: Grains,
  { grain, mid }: Sprites,
  width: number,
  height: number,
) {
  context.clearRect(0, 0, width, height);
  for (const { x, y, radius, age, life, isFlake } of list) {
    const size = radius * 2.6;
    context.globalAlpha = Math.min(1, ((life - age) / life) * 2.2);
    context.drawImage(isFlake ? mid : grain, x - size / 2, y - size / 2, size, size);
  }
  context.globalAlpha = 1;
}
