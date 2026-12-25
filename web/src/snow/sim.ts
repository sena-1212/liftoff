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

  /** 눈송이가 쌓인 눈에 완전히 묻혔으면 그 자리에 쌓고 true. */
  #touch(flake: Flake, ledges: readonly Ledge[]) {
    for (const { x, y, pile, isFloor } of ledges) {
      if (!isFloor && flake.depth < NEAR) continue;
      const at = flake.x - x;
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
export const flakeAmount = ({ radius }: Pick<Flake, 'radius'>) => 8 + 5 * radius;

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
