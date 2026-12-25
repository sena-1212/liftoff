import css from './scene.module.css';
import {
  type Ball,
  COLUMN,
  Falling,
  Grains,
  type Ledge,
  Pace,
  Pile,
  Roller,
  Snowfall,
} from './sim';

const FLOOR_LIMIT = 38;
/** 눈덩이가 가장 커졌을 때의 반지름. */
const CARD_BALL = 31;
const FLOOR_BALL = 42;
/** 한 곳에 남을 수 있는 눈덩이 수. */
const MOST_BALLS = 10;
/** 눈덩이 그림의 한 변. 울퉁불퉁한 가장자리까지 들어간다. */
const BALL_BOX = 2 * FLOOR_BALL + 10;
/** 쌓인 눈에서 이만큼 벗어나도 굴릴 수 있다. 손가락은 마우스보다 두껍다. */
const MOUSE_SLACK = 8;
const TOUCH_SLACK = 24;
/** 손가락이 이보다 적게 움직이면 누른 것이다. */
const TAP = 10;
/** 버튼은 브라우저가 탭으로 봐 주는 만큼 눌린다. 가장 너그러운 iOS가 가로세로 45px이다. */
const CLICK = 45;
/** 휴대폰의 뒤로 가기 동작이 시작되는 화면 양 끝. */
const SCREEN_EDGE = 24;
/** 쌓인 눈 그림에서 윗면 선 위와 아래로 남기는 칸. */
const ABOVE = 6;
const BELOW = 16;

interface Spot extends Ledge {
  element?: HTMLElement;
  height: number;
  corner: number;
  roller: Roller;
  canvas: HTMLCanvasElement;
  context: CanvasRenderingContext2D;
  /** 윗면의 페이지 안 높이. 바닥은 쓰지 않는다. */
  top: number;
  paint?: CanvasGradient;
  /** 크기가 바뀌어 캔버스를 다시 맞춰야 한다. 화면에 가까워질 때 맞춘다. */
  isStale: boolean;
  /** 마지막으로 그린 뒤 눈의 모양이 바뀌었다. */
  hasChanged: boolean;
  isVisible: boolean;
  /** 털린 눈이 다 꺼질 때까지 남은 시간. */
  settling: number;
}

/** 눈덩이 하나의 그림. 자리는 transform으로만 옮기고, 구르거나 커졌을 때만 다시 그린다. */
interface BallView extends Drawing {
  angle: number;
  radius: number;
}

/** 화면을 짚은 손가락. 옆으로 밀면 굴리고, 움직이지 않고 떼면 누른 것이다. */
interface Touch {
  id: number;
  x: number;
  y: number;
  spot?: Spot;
  ball?: Ball;
  hasMoved: boolean;
  /** 탭으로 볼 수 없을 만큼 멀리 갔다. */
  hasSwiped: boolean;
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
  const unseen = { hasChanged: false, isVisible: false, settling: 0 };
  for (const element of page.querySelectorAll<HTMLElement>('[data-snow]')) {
    const drawn = createCanvas(css.pile);
    if (!drawn) continue;
    const { width, height } = element.getBoundingClientRect();
    // 카드 위의 글까지 가장 가까운 곳이 20px이다.
    const pile = new Pile({ width, limit: Math.min(19, 6 + height * 0.11) });
    const corner = Number.parseFloat(getComputedStyle(element).borderTopLeftRadius) || 0;
    const largest = Math.min(CARD_BALL, 8 + height * 0.21);
    const roller = new Roller({ pile, largest, most: MOST_BALLS, corner });
    const place = { x: 0, y: 0, top: 0, height, corner };
    spots.push({ ...drawn, element, pile, roller, ...place, isStale: true, ...unseen });
  }
  let width = layer.clientWidth;
  let height = layer.clientHeight;
  const ground = createCanvas(css.floor);
  let floor: Spot | undefined;
  if (ground) {
    const pile = new Pile({ width, limit: FLOOR_LIMIT, open: true });
    const roller = new Roller({
      pile,
      largest: FLOOR_BALL,
      most: MOST_BALLS,
      walled: true,
    });
    const place = { x: 0, y: 0, top: 0, height: 0, corner: 0 };
    floor = { ...ground, pile, roller, isFloor: true, ...place, isStale: true, ...unseen };
    spots.push(floor);
  }
  layer.append(sky.canvas, front.canvas, ...spots.map(({ canvas }) => canvas));

  const snowfall = new Snowfall(width, height, countFor(width, height));
  const grains = new Grains();
  const falling = new Falling();
  const views = new Map<Ball, BallView>();
  const pace = new Pace();
  const sprites = createSprites();
  let share = 1;
  let scrolled = window.scrollY;
  let seen = scrolled;
  // 페이지 왼쪽 위 모서리의 자리. 스크롤해도 바뀌지 않는다.
  let origin = { x: 0, y: 0 };

  // 자리와 크기는 배치가 바뀐 뒤 여기서만 읽는다. 프레임마다 읽지 않는다.
  const measure = () => {
    scrolled = window.scrollY;
    const { left, top } = page.getBoundingClientRect();
    origin = { x: left, y: top + scrolled };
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
        spot.height = box.height;
        const x = spot.x - origin.x;
        const y = spot.top - origin.y - spot.pile.limit - ABOVE;
        spot.canvas.style.transform = `translate(${x}px, ${y}px)`;
      } else {
        spot.y = window.innerHeight;
      }
      spot.roller.resize(box?.width ?? width);
      spot.isStale = true;
    });
  };

  const showBall = (ball: Ball, x: number, y: number, isFixed = false) => {
    let view = views.get(ball);
    if (!view) {
      const drawn = createCanvas(isFixed ? css.floorBall : css.ball);
      if (!drawn) return;
      view = { ...drawn, angle: 0, radius: 0 };
      views.set(ball, view);
      resizeCanvas(view, BALL_BOX, BALL_BOX, 2);
      layer.append(view.canvas);
    }
    const half = BALL_BOX / 2;
    view.canvas.style.transform = `translate(${x - half}px, ${y - (isFixed ? 0 : half)}px)`;
    const turned = Math.abs(ball.angle - view.angle) * ball.radius;
    if (turned < 0.25 && Math.abs(ball.radius - view.radius) < 0.05) return;
    view.angle = ball.angle;
    view.radius = ball.radius;
    drawBall(view, ball, sprites);
  };

  /** 눈덩이를 굴리고 떨어뜨린다. 부딪힌 것은 그 자리에서 흩어진다. */
  const stepBalls = (seconds: number) => {
    for (const ball of falling.step(seconds, spots, width)) grains.shatter(ball);
    for (const spot of spots) {
      if (spot.roller.balls.length === 0) continue;
      const { dropped, crashed } = spot.roller.step(seconds);
      for (const ball of dropped) falling.add(ball, spot);
      for (const ball of crashed)
        grains.shatter({ ...ball, x: ball.x + spot.x, y: ball.y + spot.y });
    }
    const shown = new Set<Ball>();
    for (const { x, top, roller, isFloor } of spots) {
      for (const ball of roller.balls) {
        shown.add(ball);
        // 바닥의 눈덩이는 쌓인 눈처럼 창 맨 아래에 붙어 있다.
        if (isFloor) showBall(ball, x + ball.x, ball.y + BALL_BOX / 2, true);
        else showBall(ball, x + ball.x - origin.x, top + ball.y - origin.y);
      }
    }
    for (const ball of falling.balls) {
      shown.add(ball);
      showBall(ball, ball.x - origin.x, ball.y + scrolled - origin.y);
    }
    for (const [ball, view] of views) {
      if (shown.has(ball)) continue;
      view.canvas.remove();
      views.delete(ball);
    }
  };

  let frame = 0;
  let last = 0;
  let turn = 0;
  let hasGrains = false;
  let field: Field | undefined;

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
    if (scrolled !== seen) {
      snowfall.scroll(scrolled - seen, floor);
      falling.scroll(scrolled - seen, height);
    }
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
        spot.roller.land(Math.random() * spot.pile.width, 32);
      }
    }
    snowfall.step(seconds, visible);
    stepBalls(seconds);
    grains.step(seconds);
    turn++;
    spots.forEach((spot, i) => {
      if (spot.pile.step(seconds)) spot.hasChanged = true;
      const wasVisible = spot.isVisible;
      spot.isVisible = visible.includes(spot);
      if (!spot.hasChanged || !spot.isVisible) return;
      // 쌓이는 변화는 아주 느려 네 프레임에 한 번, 화면에 들어올 때와 털리거나 굴릴 때는 바로 그린다.
      spot.settling -= seconds;
      const isBusy = spot.settling > 0 || spot.roller.balls.some(({ vx }) => vx !== 0);
      if (!wasVisible || isBusy || (turn + i) % 4 === 0) {
        drawPile(spot);
        spot.hasChanged = false;
      }
    });
    drawSky(sky, snowfall, sprites);
    if (grains.list.length > 0) {
      field = fieldFor(grains, field, width, height);
      drawGrains(front, grains, sprites, field);
    }
    if (hasGrains !== grains.list.length > 0) {
      if (hasGrains) field = undefined;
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

  const surfaceOf = (spot: Spot) => (spot.isFloor ? spot.y : spot.top - scrolled);
  /** 쌓인 눈의 윗면에서 slack 안쪽이면 true. */
  const isNear = (spot: Spot, x: number, y: number, above: number, below: number) => {
    const at = x - spot.x;
    const surface = surfaceOf(spot);
    if (at < 0 || at > spot.pile.width) return false;
    return y > surface - spot.pile.at(at) - above && y < surface + below;
  };

  const findBall = (x: number, y: number, reach: number) => {
    const flying = falling.find(x, y, reach);
    if (flying) return flying;
    for (const spot of spots) {
      const found = spot.roller.find(x - spot.x, y - surfaceOf(spot), reach);
      if (found) return found;
    }
    return undefined;
  };

  /** 아직 남아 있는 눈덩이면 흩뜨리고 true. */
  const breakBall = (ball: Ball) => {
    if (falling.remove(ball)) {
      grains.shatter(ball);
      return true;
    }
    const spot = spots.find(({ roller }) => roller.remove(ball));
    if (spot) grains.shatter({ ...ball, x: ball.x + spot.x, y: ball.y + surfaceOf(spot) });
    return spot !== undefined;
  };

  const press = ({ clientX: x, clientY: y, target }: PointerEvent, isTouch: boolean) => {
    const reach = isTouch ? 46 : 40;
    let isShaken = false;
    for (const spot of spots) {
      // 버튼과 링크는 어디를 눌러도 위에 쌓인 눈이 털린다.
      const isPressed =
        spot.element?.matches('a, button') &&
        target instanceof Node &&
        spot.element.contains(target) &&
        x >= spot.x &&
        x <= spot.x + spot.pile.width;
      if (!isNear(spot, x, y, 8, 6) && !isPressed) continue;
      spot.settling = 1;
      const at = x - spot.x;
      const fallen = spot.pile.shake(at, reach);
      grains.burst(x, spot.x, surfaceOf(spot), fallen, spot.isFloor ? 190 : 0);
      if (isPressed) {
        const above = spot.roller.balls.filter((ball) => Math.abs(ball.x - at) < reach);
        for (const ball of above) breakBall(ball);
      }
      isShaken = true;
    }
    // 눈이 쌓이는 카드와 버튼은 그 뒤로 내리는 눈을 가린다.
    if (isShaken || (target instanceof Element && target.closest('[data-snow]'))) return;
    const flake = snowfall.pick(x, y, isTouch ? 24 : 14);
    if (!flake) return;
    grains.puff(flake);
  };

  const roll = (spot: Spot, x: number, y: number, slack: number) =>
    spot.roller.move(x - spot.x, y - surfaceOf(spot), slack);
  const letGo = () => {
    for (const { roller } of spots) roller.leave();
  };

  let touch: Touch | undefined;
  let swiped = Number.NEGATIVE_INFINITY;

  const onDown = (event: PointerEvent) => {
    const { clientX: x, clientY: y } = event;
    letGo();
    if (event.pointerType !== 'touch') {
      const ball = findBall(x, y, 3);
      if (!ball || !breakBall(ball)) press(event, false);
      return;
    }
    // 두 손가락은 확대다.
    touch = undefined;
    swiped = Number.NEGATIVE_INFINITY;
    if (!event.isPrimary) return;
    const ball = findBall(x, y, 12);
    touch = { id: event.pointerId, x, y, ball, hasMoved: false, hasSwiped: false };
    if (x < SCREEN_EDGE || x > width - SCREEN_EDGE) return;
    const spot = spots.find(
      (spot) =>
        isNear(spot, x, y, TOUCH_SLACK, TOUCH_SLACK) ||
        (touch?.ball && spot.roller.balls.includes(touch.ball)),
    );
    if (!spot) return;
    touch.spot = spot;
    roll(spot, x, y, TOUCH_SLACK);
  };

  const onMove = (event: PointerEvent) => {
    const { clientX: x, clientY: y } = event;
    if (event.pointerType !== 'touch') {
      // 누른 채 움직이는 것은 글자 선택이다.
      if (event.buttons !== 0) letGo();
      else for (const spot of spots) roll(spot, x, y, MOUSE_SLACK);
      return;
    }
    if (touch?.id !== event.pointerId) return;
    const [dx, dy] = [Math.abs(x - touch.x), Math.abs(y - touch.y)];
    if (Math.hypot(dx, dy) >= TAP) touch.hasMoved = true;
    if (Math.max(dx, dy) > CLICK) touch.hasSwiped = true;
    // 옆으로 미는 동안 손가락은 위아래로도 흔들린다.
    if (touch.spot) roll(touch.spot, x, y, touch.hasMoved ? 3 * TOUCH_SLACK : TOUCH_SLACK);
  };

  // 터치는 스크롤이나 밀기가 아닌 것이 분명해진 뒤에 턴다.
  const onUp = (event: PointerEvent) => {
    if (event.pointerType !== 'touch' || touch?.id !== event.pointerId) return;
    const { hasMoved, hasSwiped, ball } = touch;
    if (hasSwiped) swiped = event.timeStamp;
    touch = undefined;
    letGo();
    if (hasMoved) return;
    if (!ball || !breakBall(ball)) press(event, true);
  };
  const onCancel = () => {
    touch = undefined;
    letGo();
  };

  // 브라우저는 세로 스크롤과 확대만 맡는다. 확대한 동안에는 옆으로도 움직여 볼 수 있어야 한다.
  const claimTouch = () => {
    const isZoomed = (window.visualViewport?.scale ?? 1) > 1.01;
    page.style.touchAction = isZoomed ? '' : 'pan-y pinch-zoom';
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
  window.addEventListener('pointerdown', onDown, { signal, passive: true });
  window.addEventListener('pointermove', onMove, { signal, passive: true });
  window.addEventListener('pointerup', onUp, { signal, passive: true });
  window.addEventListener('pointercancel', onCancel, { signal, passive: true });
  document.documentElement.addEventListener('pointerleave', letGo, { signal, passive: true });
  // 버튼 위에서 옆으로 밀고 뗀 것은 누른 것이 아니다.
  window.addEventListener(
    'click',
    (event) => {
      if (event.timeStamp - swiped > 300) return;
      event.preventDefault();
      event.stopPropagation();
    },
    { signal, capture: true },
  );
  window.visualViewport?.addEventListener('resize', claimTouch, { signal });
  claimTouch();
  document.addEventListener('visibilitychange', run, { signal });
  measure();
  run();

  return () => {
    stopping.abort();
    observer.disconnect();
    cancelAnimationFrame(frame);
    layer.replaceChildren();
    page.style.touchAction = '';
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

type Sprites = Record<'near' | 'mid' | 'far' | 'grain' | 'texture', HTMLCanvasElement>;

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
    texture: createTexture(),
  };
}

/** 눈덩이 표면의 옅은 결. 말린 눈의 겹과 군데군데 뭉친 알갱이다. */
function createTexture() {
  const size = BALL_BOX * 2;
  const canvas = document.createElement('canvas');
  canvas.width = canvas.height = size;
  const context = canvas.getContext('2d');
  if (!context) return canvas;
  context.translate(size / 2, size / 2);
  context.scale(2, 2);
  context.lineCap = 'round';
  for (let i = 0; i < 35; i++) {
    const from = i * 2.4;
    context.beginPath();
    context.arc(0, 0, 3 + i * 1.25, from, from + 0.8 + 0.5 * Math.sin(i * 1.7));
    context.lineWidth = 0.9 + 0.5 * Math.sin(i * 2.3);
    context.strokeStyle = 'rgb(132 160 194 / 0.17)';
    context.stroke();
  }
  context.fillStyle = 'rgb(126 154 190 / 0.2)';
  for (let i = 0; i < 1650; i++) {
    // 해바라기 씨처럼 고르게 놓고, 결이 진 쪽으로 갈수록 촘촘하게 남긴다.
    const angle = i * 2.39996 + 0.6 * Math.sin(i * 12.9);
    const radius = Math.sqrt(i / 1650) * (BALL_BOX / 2);
    if (Math.sin(angle + radius / 11) < Math.sin(i * 5.3) * 0.9) continue;
    const dot = 0.45 + 0.45 * Math.abs(Math.sin(i * 7.1));
    context.fillRect(Math.cos(angle) * radius, Math.sin(angle) * radius, dot, dot);
  }
  return canvas;
}

function drawBall({ context }: Drawing, { radius, angle, shape }: Ball, { texture }: Sprites) {
  const half = BALL_BOX / 2;
  context.clearRect(0, 0, BALL_BOX, BALL_BOX);
  context.save();
  context.translate(half, half);
  context.beginPath();
  for (let i = 0; i < 40; i++) {
    const at = (i / 40) * Math.PI * 2;
    const bump =
      0.035 * Math.sin(2 * at + shape) +
      0.025 * Math.sin(3 * at + shape * 2.3) +
      0.014 * Math.sin(7 * at + shape * 4.1);
    const away = radius * (1 + bump);
    context.lineTo(Math.cos(at + angle) * away, Math.sin(at + angle) * away);
  }
  context.closePath();
  // 빛은 굴러도 늘 왼쪽 위에서 온다.
  const light = context.createRadialGradient(
    -radius * 0.35,
    -radius * 0.45,
    radius * 0.2,
    -radius * 0.2,
    -radius * 0.25,
    radius * 1.35,
  );
  light.addColorStop(0, '#ffffff');
  light.addColorStop(0.55, '#f3f7fc');
  light.addColorStop(1, '#c3d4e8');
  context.fillStyle = light;
  context.fill();
  context.strokeStyle = 'rgb(140 168 201 / 0.55)';
  context.stroke();
  context.globalCompositeOperation = 'source-atop';
  context.rotate(angle);
  context.drawImage(texture, -half, -half, BALL_BOX, BALL_BOX);
  context.restore();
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

/** 흩날리는 눈을 그리는 캔버스의 자리. */
interface Field {
  x: number;
  y: number;
  width: number;
  height: number;
}

/** 캔버스가 작을수록 싸다. 눈발이 지금 자리를 벗어날 때만 둘레에 여유를 두고 새로 잡는다. */
function fieldFor({ list }: Grains, now: Field | undefined, width: number, height: number): Field {
  let [left, top, right, bottom] = [width, height, 0, 0];
  for (const { x, y } of list) {
    left = Math.min(left, x - 5);
    right = Math.max(right, x + 5);
    top = Math.min(top, y - 5);
    bottom = Math.max(bottom, y + 5);
  }
  [left, top] = [Math.max(0, left), Math.max(0, top)];
  [right, bottom] = [Math.min(width, right), Math.min(height, bottom)];
  const isInside =
    now &&
    left >= now.x &&
    top >= now.y &&
    right <= now.x + now.width &&
    bottom <= now.y + now.height;
  if (isInside) return now;
  const [x, y] = [Math.max(0, Math.floor(left - 80)), Math.max(0, Math.floor(top - 40))];
  return {
    x,
    y,
    width: Math.max(1, Math.min(width, right + 80) - x),
    height: Math.max(1, Math.min(height, bottom + 260) - y),
  };
}

function drawGrains(drawing: Drawing, { list }: Grains, { grain, mid }: Sprites, field: Field) {
  const { canvas, context } = drawing;
  resizeCanvas(drawing, field.width, field.height, 1.5);
  canvas.style.transform = `translate(${field.x}px, ${field.y}px)`;
  context.clearRect(0, 0, field.width, field.height);
  context.save();
  context.translate(-field.x, -field.y);
  for (const { x, y, radius, age, life, isFlake } of list) {
    const size = radius * 2.6;
    context.globalAlpha = Math.min(1, ((life - age) / life) * 2.2);
    context.drawImage(isFlake ? mid : grain, x - size / 2, y - size / 2, size, size);
  }
  context.restore();
}
