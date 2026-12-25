/** 눈의 계산. 화면을 모르고, 길이는 px, 시간은 초로 받는다. */
export type Random = () => number;

/** 쌓인 눈의 높이를 재는 간격. */
export const COLUMN = 4;

const between = (random: Random, min: number, max: number) => min + (max - min) * random();

interface PileOptions {
  width: number;
  /** 가장 높이 쌓일 수 있는 높이. */
  limit: number;
  /** 화면 맨 아래처럼 양 끝이 잘려 보이는 곳이면 true. 아니면 가장자리로 갈수록 낮아진다. */
  open?: boolean;
  random?: Random;
}

/** 한 곳에 쌓인 눈. 왼쪽 끝이 x = 0이다. */
export class Pile {
  readonly limit: number;
  width: number;
  /** 지금 보이는 높이. 쌓이거나 털린 높이(#goal)를 부드럽게 따라간다. */
  shown: Float32Array;
  #goal: Float32Array;
  #most: Float32Array;
  #isOpen: boolean;
  #bumps: number[];
  #isMoving = false;

  constructor({ width, limit, open = false, random = Math.random }: PileOptions) {
    this.limit = limit;
    this.width = width;
    this.#isOpen = open;
    this.#bumps = [0, 1, 2].map(() => random() * Math.PI * 2);
    this.shown = new Float32Array(Math.ceil(width / COLUMN) + 1);
    this.#goal = this.shown.slice();
    this.#most = this.#measure();
  }

  /** x에 쌓인 높이. */
  at(x: number) {
    if (x < 0 || x > this.width) return 0;
    const left = Math.floor(x / COLUMN);
    const from = this.shown[left] ?? 0;
    return from + ((this.shown[left + 1] ?? from) - from) * (x / COLUMN - left);
  }

  /** x에 눈송이가 내려앉는다. 한도에 가까울수록 덜 높아진다. */
  land(x: number, amount: number) {
    const spread = 20;
    const first = Math.max(0, Math.floor((x - spread * 2.5) / COLUMN));
    const last = Math.min(this.#goal.length - 1, Math.ceil((x + spread * 2.5) / COLUMN));
    for (let i = first; i <= last; i++) {
      const most = this.#most[i] ?? 0;
      const goal = this.#goal[i] ?? 0;
      if (goal >= most) continue;
      const share = Math.exp(-(((i * COLUMN - x) / spread) ** 2));
      this.#goal[i] = Math.min(most, goal + (amount / spread) * share * (1 - goal / most));
    }
    this.#isMoving = true;
  }

  /** x에서 reach 안의 눈을 턴다. 떨어질 눈의 자리와 두께를 돌려준다. */
  shake(x: number, reach: number) {
    const fallen: { x: number; height: number }[] = [];
    const first = Math.max(0, Math.ceil((x - reach) / COLUMN));
    const last = Math.min(this.#goal.length - 1, Math.floor((x + reach) / COLUMN));
    for (let i = first; i <= last; i++) {
      const far = Math.abs(i * COLUMN - x) / reach;
      const left = far < 0.55 ? 0 : ((far - 0.55) / 0.45) ** 2;
      const height = Math.min(this.#goal[i] ?? 0, this.shown[i] ?? 0) * (1 - left);
      this.#goal[i] = (this.#goal[i] ?? 0) * left;
      if (height > 0.4) fallen.push({ x: i * COLUMN, height });
    }
    this.#isMoving = true;
    return fallen;
  }

  /** from과 to 사이의 눈을 얇은 층만 남기고 걷는다. 걷은 넓이를 돌려준다. */
  scoop(from: number, to: number) {
    const last = Math.min(this.#goal.length, Math.max(from, to) / COLUMN);
    let area = 0;
    for (let i = Math.max(0, Math.ceil(Math.min(from, to) / COLUMN)); i < last; i++) {
      const thin = (this.#most[i] ?? 0) * 0.13;
      const shown = this.shown[i] ?? 0;
      area += Math.max(0, shown - thin) * COLUMN;
      this.#goal[i] = Math.min(thin, this.#goal[i] ?? 0);
      this.shown[i] = Math.min(thin, shown);
    }
    if (area > 0) this.#isMoving = true;
    return area;
  }

  /** 보이는 모양이 바뀌었으면 true. */
  step(seconds: number) {
    if (!this.#isMoving) return false;
    this.#slump(seconds);
    const rise = 1 - Math.exp(-2.5 * seconds);
    const fall = 1 - Math.exp(-11 * seconds);
    let most = 0;
    for (let i = 0; i < this.shown.length; i++) {
      const gap = (this.#goal[i] ?? 0) - (this.shown[i] ?? 0);
      most = Math.max(most, Math.abs(gap));
      this.shown[i] = (this.shown[i] ?? 0) + gap * (gap > 0 ? rise : fall);
    }
    if (most < 0.01) this.#isMoving = false;
    return true;
  }

  /** 폭이 바뀌어도 쌓인 눈을 이어 간다. */
  resize(width: number) {
    if (width === this.width) return;
    const { shown: old, width: oldWidth } = this;
    const goal = this.#goal;
    this.width = width;
    this.shown = new Float32Array(Math.ceil(width / COLUMN) + 1);
    this.#goal = this.shown.slice();
    this.#most = this.#measure();
    for (let i = 0; i < this.shown.length; i++) {
      const from = Math.round((Math.min(1, (i * COLUMN) / width) * oldWidth) / COLUMN);
      const most = this.#most[i] ?? 0;
      this.shown[i] = Math.min(most, old[from] ?? 0);
      this.#goal[i] = Math.min(most, goal[from] ?? 0);
    }
    this.#isMoving = true;
  }

  /** 자리마다 다른 한도. 눈이 가득 쌓여도 윗면이 평평하지 않게 한다. */
  #measure() {
    const [a = 0, b = 0, c = 0] = this.#bumps;
    const edge = Math.min(this.limit * 2.4, this.width / 2);
    return Float32Array.from({ length: Math.ceil(this.width / COLUMN) + 1 }, (_, i) => {
      const x = Math.min(this.width, i * COLUMN);
      const wave =
        0.45 * Math.sin(x / 71 + a) + 0.35 * Math.sin(x / 29 + b) + 0.2 * Math.sin(x / 13 + c);
      const near = Math.min(1, Math.min(x, this.width - x) / edge);
      const round = this.#isOpen ? 1 : Math.sqrt(1 - (1 - near) ** 2);
      return this.limit * (0.78 + 0.22 * wave) * round;
    });
  }

  /** 옆보다 너무 높은 곳은 무너져 내린다. */
  #slump(seconds: number) {
    const steep = COLUMN * 0.45;
    const part = Math.min(0.25, seconds * 3);
    for (let i = 1; i < this.#goal.length; i++) {
      const left = this.#goal[i - 1] ?? 0;
      const right = this.#goal[i] ?? 0;
      const extra = Math.abs(left - right) - steep;
      if (extra <= 0) continue;
      const [high, low] = left > right ? [i - 1, i] : [i, i - 1];
      const room = (this.#most[low] ?? 0) - (this.#goal[low] ?? 0);
      const moved = Math.min(extra * part, Math.max(0, room));
      this.#goal[high] = (this.#goal[high] ?? 0) - moved;
      this.#goal[low] = (this.#goal[low] ?? 0) + moved;
    }
  }
}

export interface Flake {
  x: number;
  y: number;
  /** 0은 가장 먼 눈, 1은 가장 가까운 눈. */
  depth: number;
  radius: number;
  speed: number;
  opacity: number;
  sway: number;
  pace: number;
  phase: number;
  /** 태어난 뒤 지난 시간. 음수면 아직 보이지 않는다. */
  age: number;
}

/** 눈이 내려앉을 윗면. 좌표는 화면 기준이다. */
export interface Ledge {
  x: number;
  y: number;
  pile: Pile;
  isFloor?: boolean;
  /** 떨어지는 눈덩이가 부딪히는 몸통의 높이와 모서리의 둥근 정도. */
  height?: number;
  corner?: number;
  /** 이 윗면의 눈덩이들. 내리는 눈이 여기에도 쌓인다. */
  roller?: Roller;
}

const MARGIN = 24;
/** 이보다 먼 눈은 카드 앞이 아니라 뒤로 지나간다. */
const NEAR = 0.3;

/** 하늘에서 내리는 눈. 처음부터 화면 전체에 흩어져 있고 조금씩 나타난다. */
export class Snowfall {
  readonly flakes: Flake[];
  width: number;
  height: number;
  /** 눈송이 수. 줄이면 넘치는 눈송이는 땅에 닿은 뒤 다시 내리지 않는다. */
  count: number;
  #random: Random;
  #time: number;

  constructor(width: number, height: number, count: number, random: Random = Math.random) {
    this.width = width;
    this.height = height;
    this.count = count;
    this.#random = random;
    this.#time = random() * 1000;
    this.flakes = Array.from({ length: count }, () => this.#create());
  }

  /** 바람의 세기. 주기가 다른 물결을 겹쳐 되풀이되는 느낌이 없게 한다. */
  wind(y: number) {
    const t = this.#time;
    return 13 * Math.sin(t / 7.3) + 9 * Math.sin(t / 3.1 + 1.3) + 6 * Math.sin(t / 4.7 + y / 260);
  }

  step(seconds: number, ledges: readonly Ledge[]) {
    this.#time += seconds;
    for (let i = this.flakes.length - 1; i >= 0; i--) {
      const flake = this.flakes[i];
      if (!flake) continue;
      flake.age += seconds;
      const before = flake.phase;
      flake.phase += flake.pace * seconds;
      const { phase, pace, speed, sway, depth } = flake;
      // 흔들림은 앞뒤 위상의 차이로 구해, 프레임 간격이 달라도 같은 길을 간다.
      const bob = (Math.cos(before * 1.7) - Math.cos(phase * 1.7)) / (1.7 * pace);
      flake.y += speed * (seconds + 0.14 * bob);
      flake.x +=
        this.wind(flake.y) * (0.35 + 0.65 * depth) * seconds +
        sway * (Math.sin(phase) - Math.sin(before));
      if (flake.x < -MARGIN) flake.x += this.width + 2 * MARGIN;
      else if (flake.x > this.width + MARGIN) flake.x -= this.width + 2 * MARGIN;
      if (this.#touch(flake, ledges)) this.#renew(i);
    }
  }

  /** (x, y)에서 reach 안에 보이는 가장 가까운 눈송이를 없애고 돌려준다. */
  pick(x: number, y: number, reach: number): Flake | undefined {
    let nearest = -1;
    let least = reach;
    this.flakes.forEach((flake, i) => {
      const distance = Math.hypot(flake.x - x, flake.y - y) - flake.radius;
      if (flake.age <= 0 || distance > least) return;
      nearest = i;
      least = distance;
    });
    const picked = this.flakes[nearest];
    if (picked) this.#renew(nearest);
    return picked;
  }

  /**
   * 스크롤한 만큼 눈도 밀린다. 가까운 눈일수록 화면의 글과 비슷하게 움직인다.
   * 벗어난 눈은 바닥에 쌓인 눈의 윗면까지를 한 바퀴로 보아 반대쪽에서 서서히 나타난다.
   */
  scroll(distance: number, floor?: Ledge) {
    for (const flake of this.flakes) {
      const bottom = floor ? floor.y - floor.pile.at(flake.x - floor.x) : this.height + MARGIN;
      const span = bottom + MARGIN;
      const y = flake.y - distance * (0.2 + 0.6 * flake.depth) + MARGIN;
      const turns = Math.floor(y / span);
      flake.y = y - turns * span - MARGIN;
      if (turns !== 0) flake.age = Math.min(flake.age, 0);
    }
  }

  resize(width: number, height: number, count: number) {
    for (const flake of this.flakes) {
      flake.x *= width / this.width;
      flake.y *= height / this.height;
    }
    this.width = width;
    this.height = height;
    this.count = count;
    while (this.flakes.length < count) this.flakes.push(this.#create());
  }

  /** 사라진 눈송이 대신 위에서 새로 내린다. 수가 넘치면 없애기만 한다. */
  #renew(i: number) {
    if (this.flakes.length > this.count) this.flakes.splice(i, 1);
    else this.flakes[i] = this.#create(-MARGIN * this.#random() - 8);
  }

  /** 눈송이가 눈덩이나 쌓인 눈에 완전히 묻혔으면 그 자리에 쌓고 true. */
  #touch(flake: Flake, ledges: readonly Ledge[]) {
    for (const { x, y, pile, isFloor, roller } of ledges) {
      const at = flake.x - x;
      const isBehind = !isFloor && flake.depth < NEAR;
      const ball = roller?.under(at, flake.y - y, flake.radius);
      if (ball) {
        const amount = flakeAmount(flake);
        // 눈덩이가 없었으면 아래에 쌓였을 만큼만 옆에 쌓는다.
        const spill = isBehind ? 0 : amount * (isFloor ? 3 : 1);
        if (flake.age > 0) roller?.feed(ball, at, amount, spill);
        return true;
      }
      if (isBehind) continue;
      if (at < 0 || at > pile.width) continue;
      const deep = flake.y - flake.radius - (y - pile.at(at));
      if (deep < 0 || (!isFloor && deep > 16)) continue;
      if (flake.age > 0) pile.land(at, flakeAmount(flake) * (isFloor ? 3 : 1));
      return true;
    }
    return flake.y > this.height + 2 * MARGIN;
  }

  #create(y?: number): Flake {
    const random = this.#random;
    // 먼 눈이 많고 가까운 눈은 드물다.
    const depth = random() ** 1.7;
    return {
      x: between(random, -MARGIN, this.width + MARGIN),
      y: y ?? between(random, -MARGIN, this.height),
      depth,
      radius: (0.9 + 3.1 * depth) * between(random, 0.85, 1.15),
      speed: (20 + 62 * depth) * between(random, 0.82, 1.18),
      opacity: (0.66 + 0.32 * depth) * between(random, 0.88, 1),
      sway: (3 + 11 * depth) * between(random, 0.5, 1.5),
      pace: between(random, 0.5, 1.5),
      phase: random() * Math.PI * 2,
      age: y === undefined ? between(random, -2.5, 0) : 1,
    };
  }
}

/** 눈송이 하나가 쌓는 눈의 양. */
export const flakeAmount = ({ radius }: Pick<Flake, 'radius'>) => 14 + 8.5 * radius;

/** 굴려서 뭉친 눈. (x, y)는 가운데다. */
export interface Ball {
  x: number;
  y: number;
  vx: number;
  vy: number;
  radius: number;
  /** 구른 각도(라디안). */
  angle: number;
  /** 울퉁불퉁한 모양을 정하는 값. */
  shape: number;
  /** 맞았지만 아직 크기에 더하지 않은 눈의 넓이. */
  fresh?: number;
}

const SMALLEST = 8;
/** 바닥에 살짝 파묻히는 정도. */
const SEAT = 0.92;
/** 이만큼 옆으로 움직여야 굴리려는 것으로 본다. */
const NUDGE = 10;
const FASTEST = 1500;
/** 내린 눈의 양(Pile.land의 amount)을 눈덩이 단면의 넓이로 바꾼다. 쌓인 눈에 더해지는 넓이와 같다. */
const GROWTH = Math.sqrt(Math.PI);
/** 닿은 두 눈덩이의 간격. 반지름의 합에 대한 비율이다. */
const CONTACT = 0.92;

const clamp = (value: number, min: number, max: number) => Math.min(max, Math.max(min, value));

/** (x, y)에서 reach 안에 있는 가장 가까운 눈덩이. */
function nearest(balls: Iterable<Ball>, x: number, y: number, reach: number) {
  let found: Ball | undefined;
  let least = reach;
  for (const ball of balls) {
    const distance = Math.hypot(ball.x - x, ball.y - y) - ball.radius;
    if (distance > least) continue;
    found = ball;
    least = distance;
  }
  return found;
}

interface RollerOptions {
  pile: Pile;
  /** 눈덩이가 커질 수 있는 반지름과 한 곳에 남을 수 있는 수. 좁은 곳에는 100px에 하나씩만 남는다. */
  largest: number;
  most: number;
  /** 둥근 모서리에 닿으면 떨어지기 시작한다. */
  corner?: number;
  /** 양 끝이 창의 벽이면 true. 떨어지지 않고 부딪힌다. */
  walled?: boolean;
  random?: Random;
}

/** 쌓인 눈 하나의 위에서 구르는 눈덩이들. x는 눈의 왼쪽 끝, y는 눈이 쌓인 면에서 잰다(위가 음수). */
export class Roller {
  /** 왼쪽부터 늘어선다. 굴러도 서로 앞지르지 않는다. */
  readonly balls: Ball[] = [];
  readonly #options: RollerOptions;
  readonly #random: Random;
  #held: Ball | undefined;
  /** 한 번에 이어진 움직임. way는 가는 방향, turn은 그 방향으로 가장 멀리 간 자리다. */
  #stroke:
    | { fromX: number; fromY: number; x: number; way: number; turn: number; idle: number }
    | undefined;

  constructor(options: RollerOptions) {
    this.#options = options;
    this.#random = options.random ?? Math.random;
  }

  /** 손이 (x, y)로 왔다. slack은 눈의 위아래로 벗어나도 되는 거리다. */
  move(x: number, y: number, slack: number) {
    const { pile } = this.#options;
    const under = this.#held ?? this.balls.find((ball) => Math.abs(ball.x - x) < ball.radius);
    const high = Math.max(pile.at(x), under ? under.radius - under.y : 0);
    if (x < 0 || x > pile.width || y < -high - slack || y > slack) return this.leave();

    this.#stroke ??= { fromX: x, fromY: y, x, way: 0, turn: x, idle: 0 };
    const stroke = this.#stroke;
    stroke.x = x;
    stroke.idle = 0;
    if (this.#held) {
      // 손떨림에 앞뒤가 바뀌지 않게 조금 되돌아온 뒤에 방향을 바꾼다.
      if ((x - stroke.turn) * stroke.way > 0) stroke.turn = x;
      else if (Math.abs(x - stroke.turn) > 4) {
        stroke.way = -stroke.way;
        stroke.turn = x;
      }
      return;
    }
    const across = x - stroke.fromX;
    if (Math.abs(across) < NUDGE || Math.abs(across) < 1.5 * Math.abs(y - stroke.fromY)) return;
    stroke.way = Math.sign(across);
    stroke.turn = x;
    this.#held = this.#grab(stroke.fromX, x) ?? this.#form(stroke.fromX, x);
    if (this.#held) return;
    stroke.fromX = x;
    stroke.fromY = y;
  }

  /** 손이 떠났다. 구르던 눈덩이는 그 속도로 조금 더 구른다. */
  leave() {
    if (this.#held) this.#held.vx = clamp(this.#held.vx, -600, 600);
    this.#held = undefined;
    this.#stroke = undefined;
  }

  /** 끝에서 떨어지는 눈덩이와 벽에 부딪힌 눈덩이를 빼서 돌려준다. */
  step(seconds: number) {
    const dropped: Ball[] = [];
    const crashed: Ball[] = [];
    const { pile, largest, corner = 0, walled } = this.#options;
    const stroke = this.#stroke;
    if (stroke) {
      stroke.idle += seconds;
      if (!this.#held && stroke.idle > 0.3) this.#stroke = undefined;
    }
    const before = this.balls.map(({ x }) => x);
    for (const ball of this.balls) {
      if (ball === this.#held && stroke) {
        const gap = stroke.x + stroke.way * ball.radius * 0.4 - ball.x;
        const speed = clamp(gap * Math.min(14, 1 / seconds), -FASTEST, FASTEST);
        ball.vx += (speed - ball.vx) * (1 - Math.exp(-24 * seconds));
      } else {
        const speed = Math.abs(ball.vx) * Math.exp(-1.6 * seconds) - 45 * seconds;
        ball.vx = Math.sign(ball.vx) * Math.max(0, speed);
      }
      ball.x += ball.vx * seconds;
      this.#swell(ball, seconds);
    }
    this.#separate();
    this.balls.forEach((ball, i) => {
      const from = before[i] ?? ball.x;
      // 커질수록 덜 붙고, 다 커지면 눈을 눌러 다지기만 한다.
      // 바로 뒤도 다시 걷어, 앞의 눈이 무너져 자국이 울퉁불퉁해지지 않게 한다.
      const back = 12 * Math.sign(ball.x - from);
      // 옆이 커져 밀려난 것은 구른 것이 아니라 눈을 걷지 않는다.
      const scooped = ball.vx === 0 ? 0 : pile.scoop(from - back, ball.x);
      const taken = scooped * (1 - (ball.radius / largest) ** 4);
      ball.radius = Math.min(largest, Math.sqrt(ball.radius ** 2 + taken / Math.PI));
      ball.angle += (ball.x - from) / ball.radius;
      const rest = -pile.at(clamp(ball.x, 0, pile.width)) - ball.radius * SEAT;
      ball.y += (rest - ball.y) * (1 - Math.exp(-16 * seconds));

      const isOff = walled
        ? ball.x < ball.radius || ball.x > pile.width - ball.radius
        : ball.x < corner || ball.x > pile.width - corner;
      if (isOff) (walled ? crashed : dropped).push(ball);
    });
    for (const ball of [...dropped, ...crashed]) this.remove(ball);
    return { dropped, crashed };
  }

  find(x: number, y: number, reach: number) {
    return nearest(this.balls, x, y, reach);
  }

  /** (x, y)의 눈송이가 윗면에 묻힌 눈덩이. */
  under(x: number, y: number, radius: number) {
    return this.balls.find((ball) => {
      const half = Math.sqrt(ball.radius ** 2 - (x - ball.x) ** 2);
      return y - radius >= ball.y - half && y <= ball.y + half;
    });
  }

  /** x에 닿은 눈이 눈덩이에 쌓인다. 커질수록 덜 붙고, 붙지 못한 만큼 spill이 옆으로 흘러 쌓인다. */
  feed(ball: Ball, x: number, amount: number, spill = amount) {
    const { pile, largest } = this.#options;
    const loose = this.#room() > 0 ? (ball.radius / largest) ** 4 : 1;
    ball.fresh = (ball.fresh ?? 0) + amount * GROWTH * (1 - loose);
    const beside = ball.x + (x < ball.x ? -1 : 1) * (ball.radius + 8);
    if (spill > 0) pile.land(beside, spill * loose);
  }

  /** 눈송이를 그리지 않는 화면 밖에서 x에 눈이 온다. */
  land(x: number, amount: number) {
    const ball = this.balls.find((ball) => Math.abs(ball.x - x) < ball.radius);
    if (ball) this.feed(ball, x, amount);
    else this.#options.pile.land(x, amount);
  }

  /** 있던 눈덩이면 빼고 true. */
  remove(ball: Ball) {
    const at = this.balls.indexOf(ball);
    if (at < 0) return false;
    this.balls.splice(at, 1);
    if (ball === this.#held) this.leave();
    return true;
  }

  /** 쌓인 눈의 폭과 함께 바꾼다. 눈덩이는 같은 비율의 자리에 남는다. */
  resize(width: number) {
    const { pile } = this.#options;
    const ratio = width / pile.width;
    pile.resize(width);
    if (ratio === 1) return;
    this.leave();
    for (const ball of this.balls) ball.x *= ratio;
  }

  /** from에서 to로 가는 길에 닿는 눈덩이. */
  #grab(from: number, to: number) {
    const touched = this.balls.filter(
      ({ x, radius }) => x + radius + 4 > Math.min(from, to) && x - radius - 4 < Math.max(from, to),
    );
    return from < to ? touched[0] : touched.at(-1);
  }

  /** from의 눈을 뭉친다. 눈이 얇거나, 곧 닿을 눈덩이가 있으면 만들지 않는다. */
  #form(from: number, to: number) {
    const { pile, most, corner = 0, walled } = this.#options;
    const way = Math.sign(to - from);
    const edge = walled ? SMALLEST + 2 : corner + 2;
    const isAhead = this.balls.some(({ x, radius }) => {
      const gap = (x - to) * way - radius;
      return gap > 0 && gap < 36;
    });
    const depth = (pile.at(from) + pile.at((from + to) / 2) + pile.at(to)) / 3;
    const isThin = depth < Math.max(2.2, pile.limit * 0.16);
    const room = clamp(Math.floor(pile.width / 100), 1, most);
    if (isAhead || isThin || this.balls.length >= room) return undefined;
    if (from < edge || from > pile.width - edge) return undefined;
    const ball: Ball = {
      x: from,
      y: -pile.at(from) - SMALLEST * SEAT,
      vx: 0,
      vy: 0,
      radius: SMALLEST,
      angle: 0,
      shape: this.#random() * Math.PI * 2,
    };
    const at = this.balls.findIndex(({ x }) => x > from);
    this.balls.splice(at < 0 ? this.balls.length : at, 0, ball);
    return ball;
  }

  /** 눈덩이를 모두 붙여 놓았을 때 남는 폭. */
  #room() {
    const { pile, corner = 0, walled } = this.#options;
    let room = pile.width - 2 * corner;
    this.balls.forEach(({ radius }, i) => {
      const next = this.balls[i + 1];
      if (next) room -= (radius + next.radius) * CONTACT;
      if (walled && i === 0) room -= radius;
      if (walled && !next) room -= radius;
    });
    return room;
  }

  /** 맞은 눈만큼 부드럽게 커진다. 옆 눈덩이를 밀어낼 자리가 있는 만큼만 커진다. */
  #swell(ball: Ball, seconds: number) {
    if (!ball.fresh) return;
    const added = ball.fresh * (1 - Math.exp(-2.5 * seconds));
    ball.fresh = ball.fresh < 0.01 ? 0 : ball.fresh - added;
    const most = Math.min(this.#options.largest, ball.radius + Math.max(0, this.#room()) / 2);
    ball.radius = Math.max(
      ball.radius,
      Math.min(most, Math.sqrt(ball.radius ** 2 + added / Math.PI)),
    );
  }

  /** 닿은 눈덩이는 겹치지 않게 밀려나고 같은 속도로 함께 구른다. */
  #separate() {
    const { pile, corner = 0, walled } = this.#options;
    const isRoomy = this.#room() >= 0;
    const heft = (ball: Ball) => ball.radius ** 2 * (ball === this.#held ? 20 : 1);
    for (let turn = 0; turn < 4; turn++) {
      for (let i = 1; i < this.balls.length; i++) {
        const left = this.balls[i - 1];
        const right = this.balls[i];
        if (!left || !right) continue;
        const overlap = (left.radius + right.radius) * CONTACT - (right.x - left.x);
        if (overlap <= 0) continue;
        const share = heft(left) / (heft(left) + heft(right));
        left.x -= overlap * (1 - share);
        right.x += overlap * share;
        if (left.vx <= right.vx) continue;
        left.vx = right.vx = left.vx * share + right.vx * (1 - share);
      }
      if (!isRoomy) continue;
      // 멈춘 눈덩이는 커지거나 밀려도 끝에서 저절로 떨어지지 않는다.
      for (const ball of this.balls) {
        const edge = walled ? ball.radius : corner;
        if (ball.vx === 0) ball.x = clamp(ball.x, edge, pile.width - edge);
      }
    }
  }
}

/** 둥근 모서리의 몸통에서 (x, y)까지의 거리와 밀어낼 방향. 안쪽이면 거리가 0 이하다. */
function apart({ x: left, y: top, pile, height = 0, corner = 0 }: Ledge, x: number, y: number) {
  const round = Math.min(corner, height / 2, pile.width / 2);
  const dx = x - clamp(x, left + round, left + pile.width - round);
  const dy = y - clamp(y, top + round, top + height - round);
  const length = Math.hypot(dx, dy);
  return { distance: length - round, dx: dx / (length || 1), dy: dy / (length || 1) };
}

/** 끝에서 떨어지는 눈덩이들. 좌표는 화면 기준이다. */
export class Falling {
  /** 눈덩이와 그것이 떨어져 나온 곳. */
  readonly #from = new Map<Ball, Ledge>();

  get balls(): Iterable<Ball> {
    return this.#from.keys();
  }

  /** ledge 위에서 구르던 눈덩이가 떨어지기 시작한다. */
  add(ball: Ball, ledge: Ledge) {
    const way = ball.x < ledge.pile.width / 2 ? -1 : 1;
    ball.vx = way * Math.max(40, Math.abs(ball.vx));
    ball.vy = 0;
    ball.x += ledge.x;
    ball.y += ledge.y;
    this.#from.set(ball, ledge);
  }

  /** 무언가에 부딪힌 눈덩이를 빼서 돌려준다. */
  step(seconds: number, ledges: readonly Ledge[], width: number) {
    const crashed: Ball[] = [];
    for (const [ball, from] of this.#from) {
      const farthest = Math.max(Math.abs(ball.vx), Math.abs(ball.vy) + 1300 * seconds) * seconds;
      const parts = Math.ceil(farthest / 5) || 1;
      for (let i = 0; i < parts; i++) {
        this.#fly(ball, from, seconds / parts);
        if (!this.#hits(ball, from, ledges, width)) continue;
        this.#from.delete(ball);
        crashed.push(ball);
        break;
      }
    }
    return crashed;
  }

  /** 스크롤한 만큼 컴포넌트와 함께 밀린다. 화면 밖으로 나가면 없어진다. */
  scroll(distance: number, height: number) {
    for (const ball of this.#from.keys()) {
      ball.y -= distance;
      if (ball.y < -ball.radius || ball.y > height) this.#from.delete(ball);
    }
  }

  find(x: number, y: number, reach: number) {
    return nearest(this.balls, x, y, reach);
  }

  /** 있던 눈덩이면 빼고 true. */
  remove(ball: Ball) {
    return this.#from.delete(ball);
  }

  #fly(ball: Ball, from: Ledge, seconds: number) {
    ball.vy += 1300 * seconds;
    ball.x += ball.vx * seconds;
    ball.y += ball.vy * seconds;
    ball.angle += (ball.vx / ball.radius) * seconds;
    // 떨어져 나온 곳의 모서리는 뚫지 않고 타고 넘는다.
    const { distance, dx, dy } = apart(from, ball.x, ball.y);
    const deep = ball.radius * SEAT - distance;
    if (deep <= 0 || distance <= 0) return;
    ball.x += dx * deep;
    ball.y += dy * deep;
    const inward = Math.min(0, ball.vx * dx + ball.vy * dy);
    ball.vx -= inward * dx;
    ball.vy -= inward * dy;
  }

  #hits(ball: Ball, from: Ledge, ledges: readonly Ledge[], width: number) {
    const reach = ball.radius * SEAT;
    if (ball.x < reach || ball.x > width - reach) return true;
    return ledges.some((ledge) => {
      const { x, y, pile, isFloor } = ledge;
      if (isFloor) return ball.y + reach > y - pile.at(ball.x - x);
      const { distance } = apart(ledge, ball.x, ball.y);
      // 배치가 바뀌어 떨어져 나온 곳과 겹쳤을 때만 그곳에도 부딪힌다.
      if (ledge === from) return distance <= 0;
      const snow = ball.y < y ? pile.at(ball.x - x) : 0;
      return distance < reach + snow;
    });
  }
}

export interface Grain {
  x: number;
  y: number;
  vx: number;
  vy: number;
  radius: number;
  age: number;
  life: number;
  phase: number;
  /** 쌓인 눈이 아니라 내리던 눈송이의 조각이다. */
  isFlake?: boolean;
}

const MAX_GRAINS = 360;

/** 털려서 흩날리는 눈. */
export class Grains {
  list: Grain[] = [];
  #random: Random;

  constructor(random: Random = Math.random) {
    this.#random = random;
  }

  /** x를 누를 때 (left, base)에 쌓여 있던 눈이 떨어져 나온다. lift만큼 위로 튀어 오른다. */
  burst(
    x: number,
    left: number,
    base: number,
    fallen: readonly { x: number; height: number }[],
    lift = 0,
  ) {
    const random = this.#random;
    for (const spot of fallen) {
      const pieces = Math.min(7, 1 + Math.floor((spot.height / 2.4) * between(random, 0.6, 1.4)));
      for (let i = 0; i < pieces && this.list.length < MAX_GRAINS; i++) {
        const clump = random() < 0.22;
        const at = left + spot.x + between(random, -COLUMN, COLUMN);
        this.list.push({
          x: at,
          y: base - spot.height * random(),
          vx: (at - x) * between(random, 0.4, 2) + between(random, -30, 30),
          vy: (clump ? between(random, -50, 10) : between(random, -130, -10)) - lift * random(),
          radius: clump ? between(random, 1.8, 3) : between(random, 0.6, 1.7),
          age: 0,
          life: between(random, 0.9, 1.9),
          phase: random() * Math.PI * 2,
        });
      }
    }
  }

  /** 눈송이 하나가 그 자리에서 부서져 고운 가루로 흩어진다. */
  puff({ x, y, radius }: Pick<Flake, 'x' | 'y' | 'radius'>) {
    const random = this.#random;
    const pieces = Math.round(6 + radius * 2);
    for (let i = 0; i < pieces && this.list.length < MAX_GRAINS; i++) {
      const angle = random() * Math.PI * 2;
      const away = Math.sqrt(random());
      // 가운데의 큰 조각은 제자리에서 녹고, 바깥의 작은 조각은 멀리 날린다.
      const push = away * (30 + radius * 14) * between(random, 0.4, 1.3);
      this.list.push({
        x: x + Math.cos(angle) * away * radius,
        y: y + Math.sin(angle) * away * radius,
        vx: Math.cos(angle) * push,
        vy: Math.sin(angle) * push - 25,
        radius: between(random, 0.7, 0.9) + radius * 0.3 * (1 - away),
        age: 0,
        life: between(random, 0.35, 0.95),
        phase: random() * Math.PI * 2,
        isFlake: true,
      });
    }
  }

  /** 눈덩이가 부서져 흩어진다. 클수록 많이 나온다. */
  shatter({ x, y, radius, vx }: Ball) {
    const random = this.#random;
    // 하나가 MAX_GRAINS를 다 쓰지 않게 한다.
    const pieces = Math.min(210, Math.round(8 + radius ** 2 * 0.2));
    for (let i = 0; i < pieces && this.list.length < MAX_GRAINS; i++) {
      const angle = random() * Math.PI * 2;
      const away = Math.sqrt(random()) * radius;
      const clump = random() < 0.25;
      const across = Math.cos(angle) * away;
      this.list.push({
        x: x + across,
        y: y + Math.sin(angle) * away,
        vx: across * between(random, 1, 6) + between(random, -30, 30) + vx * 0.2,
        vy: clump ? between(random, -90, 10) : between(random, -190, -10),
        radius: clump ? between(random, 1.8, 3.2) : between(random, 0.6, 1.8),
        age: 0,
        life: between(random, 0.8, 1.7),
        phase: random() * Math.PI * 2,
      });
    }
  }

  step(seconds: number) {
    for (const grain of this.list) {
      // 작은 가루는 공기에 밀려 천천히, 덩어리는 빠르게 떨어진다.
      const drag = Math.exp((-7 / grain.radius) * seconds);
      grain.age += seconds;
      grain.vx = grain.vx * drag + 26 * Math.sin(grain.age * 5 + grain.phase) * seconds;
      grain.vy = grain.vy * drag + 420 * seconds;
      grain.x += grain.vx * seconds;
      grain.y += grain.vy * seconds;
    }
    this.list = this.list.filter((grain) => grain.age < grain.life);
  }
}

/** 화면이 계속 느리면 눈송이를 줄이라고 알린다. */
export class Pace {
  #frames = 0;
  #slow = 0;
  #slowSeconds = 0;

  /** 프레임 사이의 시간을 받는다. 60프레임씩 보아 두 번 이어 절반 넘게 늦으면 true. */
  isTooSlow(seconds: number) {
    this.#frames++;
    if (seconds > 0.024) this.#slow++;
    if (this.#frames < 60) return false;
    this.#slowSeconds = this.#slow > 30 ? this.#slowSeconds + 1 : 0;
    this.#frames = 0;
    this.#slow = 0;
    if (this.#slowSeconds < 2) return false;
    this.#slowSeconds = 0;
    return true;
  }
}
