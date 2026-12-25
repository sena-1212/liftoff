import { describe, expect, test } from 'vitest';
import { isWinter } from './season';
import {
  type Ball,
  Falling,
  Grains,
  type Ledge,
  Pace,
  Pile,
  type Random,
  Roller,
  Snowfall,
} from './sim';

/** 늘 같은 순서로 나오는 난수(mulberry32). */
function seeded(seed: number): Random {
  let state = seed;
  return () => {
    state = (state + 0x6d2b79f5) | 0;
    let t = Math.imul(state ^ (state >>> 15), 1 | state);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const highest = (pile: Pile) => Math.max(...pile.shown);
const settle = (pile: Pile, seconds = 3) => {
  for (let i = 0; i < seconds * 60; i++) pile.step(1 / 60);
};
function covered(width = 400, limit = 14) {
  const random = seeded(1);
  const pile = new Pile({ width, limit, random });
  for (let i = 0; i < 4000; i++) pile.land(random() * width, 20);
  settle(pile);
  return pile;
}

test('12월, 1월, 2월에만 겨울이다', () => {
  const months = Array.from({ length: 12 }, (_, month) => month + 1);
  expect(months.filter((month) => isWinter(new Date(2026, month - 1, 15)))).toEqual([1, 2, 12]);
  expect(isWinter(new Date(2026, 10, 30, 23, 59))).toBe(false);
  expect(isWinter(new Date(2026, 11, 1))).toBe(true);
  expect(isWinter(new Date(2027, 1, 28, 23, 59))).toBe(true);
  expect(isWinter(new Date(2027, 2, 1))).toBe(false);
});

describe('쌓이기', () => {
  test('내리는 눈이 컴포넌트의 윗면과 화면 맨 아래에 쌓인다', () => {
    const random = seeded(2);
    const card = new Pile({ width: 300, limit: 14, random });
    const floor = new Pile({ width: 800, limit: 30, open: true, random });
    const snowfall = new Snowfall(800, 600, 90, random);
    const ledges = [
      { x: 250, y: 300, pile: card },
      { x: 0, y: 600, pile: floor, isFloor: true },
    ];
    expect([highest(card), highest(floor)]).toEqual([0, 0]);
    for (let i = 0; i < 60 * 60; i++) {
      snowfall.step(1 / 60, ledges);
      card.step(1 / 60);
      floor.step(1 / 60);
    }
    expect(highest(card)).toBeGreaterThan(3);
    expect(highest(floor)).toBeGreaterThan(3);
  });

  test('떨어진 자리부터 쌓이고, 한 번에 튀어오르지 않는다', () => {
    const pile = new Pile({ width: 400, limit: 14, random: seeded(3) });
    pile.land(200, 20);
    pile.step(1 / 60);
    const first = pile.at(200);
    settle(pile);
    expect(pile.at(200)).toBeGreaterThan(first * 5);
    expect(pile.at(100)).toBe(0);
    expect(pile.at(300)).toBe(0);
  });

  test('아무리 내려도 한도를 넘지 않고, 높이는 고르지 않으며 양 끝은 낮다', () => {
    const pile = covered();
    expect(highest(pile)).toBeLessThanOrEqual(14);
    expect(highest(pile)).toBeGreaterThan(9);
    const middle = [...pile.shown].slice(15, -15);
    expect(Math.max(...middle) - Math.min(...middle)).toBeGreaterThan(1);
    expect(pile.at(0)).toBe(0);
    expect(pile.at(400)).toBe(0);
  });

  test('폭이 바뀌어도 쌓인 눈이 남고 한도를 지킨다', () => {
    const pile = covered();
    pile.resize(250);
    settle(pile);
    expect(pile.at(125)).toBeGreaterThan(5);
    expect(highest(pile)).toBeLessThanOrEqual(14);
    expect(pile.at(300)).toBe(0);
  });
});

describe('털기', () => {
  test('누른 곳 둘레만 털리고, 먼 곳은 그대로다', () => {
    const pile = covered();
    const before = pile.shown.slice();
    pile.shake(200, 40);
    settle(pile, 0.5);
    expect(pile.at(200)).toBeLessThan(0.5);
    // 무너져 내리는 바로 옆을 빼고 비교한다.
    for (const x of [40, 80, 120, 280, 320, 360]) {
      expect(pile.at(x)).toBeCloseTo(before[x / 4] ?? 0, 1);
    }
  });

  test('한 프레임에 사라지지 않고 이어서 꺼진다', () => {
    const pile = covered();
    let last = pile.at(200);
    pile.shake(200, 40);
    for (let i = 0; i < 20; i++) {
      pile.step(1 / 60);
      const now = pile.at(200);
      expect(now).toBeLessThan(last);
      expect(now).toBeGreaterThan(last * 0.75);
      last = now;
    }
  });

  test('떨어져 나온 눈은 누른 곳에서 나와 아래로 떨어지다 사라진다', () => {
    const grains = new Grains(seeded(4));
    grains.burst(300, 100, 500, covered().shake(200, 40));
    expect(grains.list.length).toBeGreaterThan(20);
    for (const { x, y } of grains.list) {
      expect(Math.abs(x - 300)).toBeLessThanOrEqual(44);
      expect(y).toBeGreaterThanOrEqual(500 - 14);
      expect(y).toBeLessThanOrEqual(500);
    }
    for (let i = 0; i < 45; i++) grains.step(1 / 60);
    const middle = grains.list.reduce((sum, { y }) => sum + y, 0) / grains.list.length;
    expect(middle).toBeGreaterThan(510);
    for (let i = 0; i < 120; i++) grains.step(1 / 60);
    expect(grains.list).toHaveLength(0);
  });

  test('턴 자리에 다시 눈이 오면 다시 쌓인다', () => {
    const pile = covered();
    pile.shake(200, 40);
    settle(pile);
    const random = seeded(5);
    for (let i = 0; i < 400; i++) pile.land(random() * 400, 20);
    settle(pile);
    expect(pile.at(200)).toBeGreaterThan(5);
  });
});

describe('내리기', () => {
  test('처음부터 화면 전체에 흩어져 있고, 한꺼번에 나타나지 않는다', () => {
    const { flakes } = new Snowfall(1000, 800, 400, seeded(6));
    const quarters = [0, 1, 2, 3].map(
      (part) => flakes.filter(({ y }) => y >= part * 200 && y < (part + 1) * 200).length,
    );
    for (const count of quarters) expect(count).toBeGreaterThan(60);
    const shownAfter = (seconds: number) => flakes.filter(({ age }) => age + seconds > 0).length;
    expect(shownAfter(0)).toBe(0);
    expect(shownAfter(1.25)).toBeGreaterThan(120);
    expect(shownAfter(1.25)).toBeLessThan(280);
  });

  test('가까운 눈은 크고 빠르고 또렷하며, 속도와 흔들림은 눈송이마다 다르다', () => {
    const { flakes } = new Snowfall(1000, 800, 400, seeded(7));
    const average = (list: typeof flakes, of: 'radius' | 'speed' | 'opacity') =>
      list.reduce((sum, flake) => sum + flake[of], 0) / list.length;
    const far = flakes.filter(({ depth }) => depth < 0.3);
    const near = flakes.filter(({ depth }) => depth > 0.7);
    for (const of of ['radius', 'speed', 'opacity'] as const) {
      expect(average(near, of)).toBeGreaterThan(average(far, of) * 1.3);
    }
    for (const of of ['speed', 'pace', 'phase'] as const) {
      expect(new Set(flakes.map((flake) => flake[of])).size).toBe(400);
    }
  });

  test('60Hz, 120Hz, 늦은 프레임에서 같은 시간에 같은 만큼 움직인다', () => {
    const fall = (steps: number[]) => {
      const snowfall = new Snowfall(1000, 100_000, 100, seeded(8));
      for (const seconds of steps) snowfall.step(seconds, []);
      return snowfall.flakes;
    };
    const smooth = fall(Array(240).fill(1 / 120));
    const others = [
      fall(Array(120).fill(1 / 60)),
      fall(Array.from({ length: 40 }, (_, i) => (i % 2 ? 0.08 : 0.02))),
    ];
    for (const flakes of others) {
      flakes.forEach((flake, i) => {
        expect(Math.abs(flake.y - (smooth[i]?.y ?? 0))).toBeLessThan(1);
        expect(Math.abs(flake.x - (smooth[i]?.x ?? 0))).toBeLessThan(1);
      });
    }
  });

  test('가장 느린 눈도 매 프레임 조금씩 내려온다', () => {
    const snowfall = new Snowfall(1000, 100_000, 100, seeded(9));
    for (let i = 0; i < 300; i++) {
      const before = snowfall.flakes.map(({ y }) => y);
      snowfall.step(1 / 120, []);
      snowfall.flakes.forEach(({ y }, at) => {
        const moved = y - (before[at] ?? 0);
        expect(moved).toBeGreaterThan(0.05);
        expect(moved).toBeLessThan(1.2);
      });
    }
  });

  test.each([
    ['아래', 1],
    ['위', -1],
  ])('%s로 스크롤해도 눈이 줄지 않고, 바닥에 한꺼번에 쌓이지 않는다', (_, direction) => {
    const run = (distance: number) => {
      const random = seeded(12);
      const pile = new Pile({ width: 1440, limit: 30, open: true, random });
      const floor = { x: 0, y: 900, pile, isFloor: true };
      const snowfall = new Snowfall(1440, 900, 240, random);
      for (let i = 0; i < 13 * 60; i++) {
        if (i >= 10 * 60) snowfall.scroll(distance, floor);
        snowfall.step(1 / 60, [floor]);
        pile.step(1 / 60);
      }
      const seen = snowfall.flakes.filter(
        ({ x, y }) => x > 0 && x < 1440 && y > 0 && y < 900,
      ).length;
      return { seen, depth: pile.shown.reduce((sum, h) => sum + h, 0) / pile.shown.length };
    };
    const still = run(0);
    const scrolled = run(20 * direction);
    expect(scrolled.seen).toBeGreaterThan(still.seen * 0.8);
    expect(scrolled.depth).toBeLessThan(still.depth + 3);
  });

  test('눈송이 수를 줄이면 보이던 눈이 사라지지 않고 땅에 닿은 것부터 줄어든다', () => {
    const snowfall = new Snowfall(800, 600, 100, seeded(10));
    snowfall.count = 40;
    snowfall.step(1 / 60, []);
    expect(snowfall.flakes.length).toBeGreaterThan(90);
    for (let i = 0; i < 60 * 60; i++) snowfall.step(1 / 60, []);
    expect(snowfall.flakes).toHaveLength(40);
  });

  test('누른 곳에서 가장 가까운 눈송이 하나만 사라지고 위에서 새 눈이 내린다', () => {
    const snowfall = new Snowfall(1000, 800, 200, seeded(13));
    for (let i = 0; i < 180; i++) snowfall.step(1 / 60, []);
    const before = [...snowfall.flakes];
    const target = before.find(({ y }) => y > 300 && y < 500);
    if (!target) throw new Error('no flake');
    expect(snowfall.pick(target.x + 3, target.y - 3, 14)).toBe(target);
    expect(snowfall.flakes).toHaveLength(200);
    const [added, ...more] = snowfall.flakes.filter((flake) => !before.includes(flake));
    expect(more).toEqual([]);
    expect(added?.y).toBeLessThan(0);
  });

  test('가까이에 보이는 눈송이가 없으면 아무것도 사라지지 않는다', () => {
    const snowfall = new Snowfall(1000, 800, 200, seeded(14));
    const before = [...snowfall.flakes];
    // 아직 나타나지 않은 눈송이는 그 자리를 눌러도 그대로다.
    for (const flake of before) flake.age = -1;
    for (const { x, y } of before) expect(snowfall.pick(x, y, 14)).toBeUndefined();
    for (const flake of before) flake.age = 2;
    expect(snowfall.pick(5000, 5000, 14)).toBeUndefined();
    expect(snowfall.flakes).toEqual(before);
  });

  test('흩어진 눈송이는 그 근처에서 1초 안에 사라진다', () => {
    const grains = new Grains(seeded(15));
    grains.puff({ x: 300, y: 200, radius: 3 });
    expect(grains.list.length).toBeGreaterThan(3);
    for (let i = 0; i < 60; i++) {
      grains.step(1 / 60);
      for (const { x, y } of grains.list) expect(Math.hypot(x - 300, y - 200)).toBeLessThan(80);
    }
    expect(grains.list).toEqual([]);
  });

  test('프레임이 계속 늦을 때만 눈송이를 줄이라고 한다', () => {
    const signals = (frames: number[]) => {
      const pace = new Pace();
      return frames.filter((seconds) => pace.isTooSlow(seconds)).length;
    };
    expect(signals(Array(600).fill(1 / 60))).toBe(0);
    expect(signals([...Array(300).fill(1 / 60), 0.4, ...Array(300).fill(1 / 60)])).toBe(0);
    expect(signals(Array(120).fill(1 / 30))).toBe(1);
  });
});

/** 눈이 가득 쌓인 폭 1000의 카드와 그 위의 눈덩이들. */
function snowyCard({ walled = false, most = 5, snow = 20 } = {}) {
  const pile = covered(1000, snow);
  const roller = new Roller({ pile, largest: 31, most, corner: 10, walled, random: seeded(20) });
  return { pile, roller };
}
type Off = ReturnType<Roller['step']>;
/** 마우스를 눈 위에서 from에서 to로 seconds 동안 옮긴다. */
function sweep(roller: Roller, from: number, to: number, seconds = 1, y = -5, toY = y) {
  const off: Off = { dropped: [], crashed: [] };
  const steps = Math.round(seconds * 60);
  for (let i = 0; i <= steps; i++) {
    const part = i / steps;
    roller.move(from + (to - from) * part, y + (toY - y) * part, 8);
    const { dropped, crashed } = roller.step(1 / 60);
    off.dropped.push(...dropped);
    off.crashed.push(...crashed);
  }
  return off;
}
/** 마우스가 떠난 뒤 seconds가 지난다. */
function rest(roller: Roller, seconds = 5) {
  roller.leave();
  const off: Off = { dropped: [], crashed: [] };
  for (let i = 0; i < seconds * 60; i++) {
    const { dropped, crashed } = roller.step(1 / 60);
    off.dropped.push(...dropped);
    off.crashed.push(...crashed);
  }
  return off;
}
function only(balls: Ball[]) {
  const [ball, ...more] = balls;
  if (!ball || more.length > 0) throw new Error(`${balls.length} balls`);
  return ball;
}

describe('굴리기', () => {
  test.each([
    ['오른쪽', 300, 500, 1],
    ['왼쪽', 500, 300, -1],
  ])('%s으로 움직이면 눈덩이가 그쪽으로 구르고, 지나간 자리만 얇아진다', (_, from, to, way) => {
    const { pile, roller } = snowyCard();
    const before = pile.shown.slice();
    sweep(roller, from, to);
    const ball = only(roller.balls);
    expect((ball.x - from) * way).toBeGreaterThan(150);
    expect(ball.angle * way).toBeGreaterThan(0);
    expect(pile.at(400)).toBeLessThan((before[100] ?? 0) * 0.5);
    for (const x of [100, 200, 600, 800]) expect(pile.at(x)).toBeCloseTo(before[x / 4] ?? 0, 0);
  });

  test('모은 만큼 커지되 갈수록 천천히 커지고, 한도를 넘지 않는다', () => {
    const { roller } = snowyCard();
    const sizes = [100, 200, 300, 400].map((x) => {
      sweep(roller, x, x + 100);
      return only(roller.balls).radius;
    });
    const [a = 0, b = 0, c = 0, d = 0] = sizes;
    expect(a).toBeGreaterThan(8);
    expect(b - a).toBeGreaterThan(c - b);
    expect(c - b).toBeGreaterThan(d - c);
    expect(d).toBeGreaterThan(c);
    for (let i = 0; i < 6; i++) sweep(roller, i % 2 ? 100 : 800, i % 2 ? 800 : 100);
    expect(only(roller.balls).radius).toBeLessThanOrEqual(31);
  });

  test('200px 굴리면 상한의 85% 안팎까지 커진다', () => {
    const { roller } = snowyCard();
    sweep(roller, 300, 500);
    const { radius } = only(roller.balls);
    expect(radius / 31).toBeGreaterThan(0.8);
    expect(radius / 31).toBeLessThan(0.95);
  });

  test('구른 거리만큼 회전하고, 방향을 바꾸면 반대로 구른다', () => {
    const { roller } = snowyCard();
    // 다 커져 크기가 바뀌지 않는 눈덩이로 본다.
    for (let i = 0; i < 8; i++) sweep(roller, i % 2 ? 800 : 150, i % 2 ? 150 : 800);
    const ball = only(roller.balls);
    const start = { x: ball.x, angle: ball.angle };
    sweep(roller, 150, 500);
    const middle = { x: ball.x, angle: ball.angle };
    expect((middle.x - start.x) / ball.radius).toBeCloseTo(middle.angle - start.angle, 1);
    sweep(roller, 500, 300);
    expect(ball.x).toBeLessThan(middle.x - 100);
    expect((ball.x - middle.x) / ball.radius).toBeCloseTo(ball.angle - middle.angle, 1);
  });

  test('마우스가 떠나면 천천히 멈춰 그 자리에 남고, 다시 밀면 이어서 구른다', () => {
    const { roller } = snowyCard();
    sweep(roller, 200, 400, 0.5);
    const ball = only(roller.balls);
    const [left, speed] = [ball.x, ball.vx];
    roller.leave();
    roller.step(1 / 60);
    expect(ball.vx).toBeGreaterThan(speed * 0.8);
    rest(roller);
    expect(ball.vx).toBe(0);
    expect(ball.x).toBeGreaterThan(left + 20);
    const stopped = ball.x;
    rest(roller);
    expect(ball.x).toBe(stopped);
    sweep(roller, stopped - 20, stopped + 150);
    expect(only(roller.balls)).toBe(ball);
    expect(ball.x).toBeGreaterThan(stopped + 100);
  });

  test('다른 곳에서 굴리면 새로 생겨 여러 개가 남고, 개수에는 한도가 있다', () => {
    const { roller } = snowyCard({ most: 3 });
    for (const x of [100, 350, 600, 850]) {
      sweep(roller, x, x + 60);
      rest(roller);
    }
    expect(roller.balls).toHaveLength(3);
  });

  test('다른 눈덩이에 닿으면 겹치지 않고 함께 밀려간다', () => {
    const { roller } = snowyCard();
    sweep(roller, 500, 560);
    rest(roller);
    const still = only(roller.balls);
    const x = still.x;
    sweep(roller, 150, 700, 1.5);
    const [left, right] = roller.balls;
    if (!left || !right) throw new Error('no pair');
    expect(right).toBe(still);
    expect(right.x).toBeGreaterThan(x + 50);
    expect(right.x - left.x).toBeGreaterThan((left.radius + right.radius) * 0.85);
  });

  test('위아래로 지나가기만 하거나, 눈이 거의 없으면 생기지 않는다', () => {
    const { roller } = snowyCard();
    sweep(roller, 400, 403, 0.3, -40, 20);
    sweep(roller, 400, 415, 0.3, 8, -40);
    expect(roller.balls).toEqual([]);
    const bare = snowyCard({ snow: 1 }).roller;
    sweep(bare, 300, 600);
    expect(bare.balls).toEqual([]);
  });

  test('눈에서 떨어진 곳을 지나가면 아무 일도 없다', () => {
    const { roller, pile } = snowyCard();
    const before = pile.shown.slice();
    sweep(roller, 300, 600, 1, -80);
    sweep(roller, 300, 600, 1, 60);
    expect(roller.balls).toEqual([]);
    expect(pile.shown).toEqual(before);
  });

  test('폭이 바뀌어도 눈덩이가 같은 비율의 자리에 남는다', () => {
    const { roller, pile } = snowyCard();
    sweep(roller, 400, 500);
    rest(roller);
    const ball = only(roller.balls);
    const part = ball.x / 1000;
    roller.resize(500);
    expect(pile.width).toBe(500);
    expect(ball.x / 500).toBeCloseTo(part);
    expect(rest(roller)).toEqual({ dropped: [], crashed: [] });
    expect(ball.y).toBeCloseTo(-pile.at(ball.x) - ball.radius * 0.92, 0);
  });

  test('프레임 간격이 달라도 비슷한 자리까지 구르고 비슷하게 커진다', () => {
    const run = (hz: number) => {
      const { roller } = snowyCard();
      for (let i = 0; i <= hz; i++) {
        roller.move(200 + (300 * i) / hz, -5, 8);
        roller.step(1 / hz);
      }
      roller.leave();
      for (let i = 0; i < hz * 5; i++) roller.step(1 / hz);
      return only(roller.balls);
    };
    const [slow, normal, fast] = [run(30), run(60), run(144)];
    for (const other of [slow, fast]) {
      expect(Math.abs(other.x - normal.x)).toBeLessThan(25);
      expect(Math.abs(other.radius - normal.radius)).toBeLessThan(1.5);
    }
  });
});

describe('눈덩이에 쌓이기', () => {
  const LARGEST = 31;
  /** 눈덩이를 (화면의) 자리마다 하나씩 놓은, 눈이 쌓인 윗면. 윗면의 왼쪽 끝은 (100, 400)이다. */
  function withBalls(at: { x: number; radius: number }[], { isFloor = false, width = 1000 } = {}) {
    const pile = covered(width);
    const corner = isFloor ? 0 : 10;
    const roller = new Roller({ pile, largest: LARGEST, most: 10, corner, walled: isFloor });
    for (const { x, radius } of at) {
      const y = -pile.at(x) - radius * 0.92;
      roller.balls.push({ x, y, vx: 0, vy: 0, radius, angle: 0, shape: 0 });
    }
    return { pile, roller, ledge: { x: 100, y: 400, pile, roller, isFloor } };
  }
  /** x에서 똑바로 떨어지는 눈송이 하나만 있는 하늘. 땅에 닿으면 다시 내리지 않는다. */
  function flakeAt(x: number, depth = 0.6) {
    const snowfall = new Snowfall(1200, 800, 1, seeded(30));
    snowfall.wind = () => 0;
    snowfall.count = 0;
    const [flake] = snowfall.flakes;
    if (!flake) throw new Error('no flake');
    Object.assign(flake, { x, y: 250, depth, radius: 1 + 3 * depth, speed: 50, sway: 0, age: 2 });
    return { snowfall, flake };
  }
  /** 눈송이가 없어질 때까지 진행하고, 없어진 높이를 돌려준다. */
  function drop({ snowfall, flake }: ReturnType<typeof flakeAt>, ledge: Ledge) {
    for (let i = 0; i < 60 * 30; i++) {
      snowfall.step(1 / 60, [ledge]);
      if (snowfall.flakes.length === 0) return flake.y;
    }
    throw new Error('never landed');
  }
  /** 화면에 내리는 만큼의 눈이 seconds 동안 온다. 프레임마다 확인한다. */
  function snow(
    { roller, pile, ledge }: ReturnType<typeof withBalls>,
    seconds: number,
    check?: () => void,
  ) {
    const snowfall = new Snowfall(1200, 900, 200, seeded(31));
    const off: Off = { dropped: [], crashed: [] };
    for (let i = 0; i < seconds * 60; i++) {
      snowfall.step(1 / 60, [ledge]);
      const { dropped, crashed } = roller.step(1 / 60);
      off.dropped.push(...dropped);
      off.crashed.push(...crashed);
      pile.step(1 / 60);
      check?.();
    }
    return off;
  }

  test.each([
    ['카드', 0.6, false],
    ['카드(먼 눈송이)', 0.1, false],
    ['바닥', 0.6, true],
    ['바닥(먼 눈송이)', 0.1, true],
  ])(
    '%s의 눈덩이 윗면에 닿은 눈송이는 거기서 사라지고, 눈덩이가 조금 커진다',
    (_, depth, isFloor) => {
      const { roller, ledge } = withBalls([{ x: 500, radius: 15 }], { isFloor });
      const ball = only(roller.balls);
      const top = 400 + ball.y - 15;
      const y = drop(flakeAt(605, depth), ledge);
      expect(y).toBeGreaterThan(top);
      expect(y).toBeLessThan(top + 10);
      rest(roller, 3);
      expect(ball.radius).toBeGreaterThan(15.1);
      expect(ball.radius).toBeLessThan(17);
    },
  );

  test('굴러가는 눈덩이도 닿은 눈송이만큼 커진다', () => {
    const { roller, ledge } = withBalls([{ x: 400, radius: 15 }]);
    const ball = only(roller.balls);
    const { snowfall, flake } = flakeAt(560);
    flake.y = 400 + ball.y - 20;
    ball.vx = 200;
    const twin = withBalls([{ x: 400, radius: 15 }]).roller;
    only(twin.balls).vx = 200;
    for (let i = 0; i < 180; i++) {
      snowfall.step(1 / 60, [ledge]);
      roller.step(1 / 60);
      twin.step(1 / 60);
    }
    expect(snowfall.flakes).toEqual([]);
    expect(ball.radius).toBeGreaterThan(only(twin.balls).radius + 0.1);
  });

  test('눈송이 하나에 튀지 않고 이어서 커지며, 눈 위에 붙어 있다', () => {
    const scene = withBalls([{ x: 500, radius: 8 }]);
    const ball = only(scene.roller.balls);
    let last = ball.radius;
    snow(scene, 60, () => {
      expect(ball.radius - last).toBeLessThan(0.12);
      expect(ball.radius).toBeGreaterThanOrEqual(last);
      last = ball.radius;
      const bottom = ball.y + ball.radius * 0.92;
      expect(Math.abs(bottom + scene.pile.at(ball.x))).toBeLessThan(0.7);
    });
    expect(ball.radius).toBeGreaterThan(9);
  });

  test('몇 초 만에 다 커지지 않고, 1분이면 커진 것이 보이며, 몇 분이면 거의 다 커진다', () => {
    const scene = withBalls([{ x: 500, radius: 16 }]);
    const ball = only(scene.roller.balls);
    snow(scene, 10);
    expect(ball.radius).toBeLessThan(19);
    snow(scene, 50);
    expect(ball.radius).toBeGreaterThan(18);
    expect(ball.radius).toBeLessThan(27);
    snow(scene, 240);
    expect(ball.radius).toBeGreaterThan(LARGEST * 0.85);
  });

  test('아무리 오래 맞아도 상한을 넘지 않는다', () => {
    const scene = withBalls([{ x: 500, radius: 25 }]);
    const ball = only(scene.roller.balls);
    snow(scene, 1200, () => expect(ball.radius).toBeLessThanOrEqual(LARGEST));
    expect(ball.radius).toBeGreaterThan(LARGEST * 0.95);
  });

  test.each([
    ['왼쪽', 590, -1],
    ['오른쪽', 610, 1],
  ])('다 커도 눈송이는 윗면에서 사라지고, 그 눈은 닿은 %s 옆에 쌓인다', (_, x, way) => {
    const { pile, roller, ledge } = withBalls([{ x: 500, radius: LARGEST }]);
    const ball = only(roller.balls);
    pile.scoop(400, 600);
    settle(pile);
    const beside = (side: number) => pile.at(500 + side * (LARGEST + 10));
    const [near, far] = [beside(way), beside(-way)];
    const y = drop(flakeAt(x), ledge);
    expect(y).toBeLessThan(400 + ball.y);
    rest(roller, 3);
    settle(pile);
    expect(ball.radius).toBe(LARGEST);
    expect(beside(way)).toBeGreaterThan(near + 0.3);
    expect(beside(-way)).toBeCloseTo(far, 1);
  });

  test('눈덩이가 없는 곳에 쌓이는 양은 그대로다', () => {
    const run = (at: { x: number; radius: number }[]) => {
      const { pile, roller, ledge } = withBalls(at);
      pile.scoop(0, 1000);
      const snowfall = new Snowfall(1200, 800, 900, seeded(34));
      // 다시 내리지 않게 해 두 번 모두 같은 눈송이가 같은 길로 내린다.
      snowfall.count = 0;
      for (let i = 0; i < 60 * 40; i++) {
        snowfall.step(1 / 60, [ledge]);
        roller.step(1 / 60);
        pile.step(1 / 60);
      }
      return pile.shown;
    };
    const [bare, balled] = [run([]), run([{ x: 500, radius: 20 }])];
    expect(Math.max(...bare.map((h, i) => h - (balled[i] ?? 0)))).toBeGreaterThan(0.5);
    expect(Math.max(...bare)).toBeGreaterThan(3);
    for (let i = 0; i < bare.length; i++) {
      if (Math.abs(i * 4 - 500) > 100) expect(balled[i]).toBeCloseTo(bare[i] ?? 0, 5);
    }
  });

  test.each([
    ['카드', false],
    ['바닥', true],
  ])(
    '%s의 붙어 있는 눈덩이와 끝에 있는 눈덩이는 커져도 겹치거나 저절로 떨어지지 않는다',
    (_, isFloor) => {
      const at = [12, 50, 80, 500, 988].map((x) => ({ x, radius: 11 }));
      const scene = withBalls(at, { isFloor });
      const { balls } = scene.roller;
      const off = snow(scene, 400, () => {
        balls.slice(1).forEach((right, i) => {
          const left = balls[i];
          if (!left) return;
          expect(right.x - left.x).toBeGreaterThan((left.radius + right.radius) * 0.85);
        });
        if (!isFloor) return;
        for (const { x, radius } of balls) {
          expect(x - radius).toBeGreaterThan(-0.01);
          expect(x + radius).toBeLessThan(1000.01);
        }
      });
      expect(off).toEqual({ dropped: [], crashed: [] });
      expect(balls).toHaveLength(5);
      for (const { radius } of balls) expect(radius).toBeGreaterThan(20);
    },
  );

  test('화면 밖에 있는 동안 온 눈도 눈덩이 위에서는 눈덩이에 쌓인다', () => {
    const { pile, roller } = withBalls([{ x: 500, radius: 15 }]);
    pile.scoop(0, 1000);
    settle(pile);
    const under = pile.at(500);
    roller.land(505, 32);
    roller.land(800, 32);
    rest(roller, 3);
    settle(pile);
    expect(only(roller.balls).radius).toBeGreaterThan(15.1);
    expect(pile.at(500)).toBeCloseTo(under, 1);
    expect(pile.at(800)).toBeGreaterThan(under + 0.5);
  });
});

describe('떨어지기', () => {
  const ledge = (x: number, y: number, width: number, height: number): Ledge => ({
    x,
    y,
    height,
    corner: 10,
    pile: new Pile({ width, limit: 14, random: seeded(21) }),
  });
  const floor = (width = 1400): Ledge => ({
    x: 0,
    y: 900,
    isFloor: true,
    pile: new Pile({ width, limit: 30, open: true, random: seeded(22) }),
  });
  const card = () => ledge(200, 200, 600, 100);
  /** 카드의 오른쪽 끝에 막 닿은 눈덩이. */
  const toppling = (vx: number, radius = 15): Ball => ({
    x: 591,
    y: -radius,
    vx,
    vy: 0,
    radius,
    angle: 0,
    shape: 0,
  });
  /** 부딪힐 때까지의 자리를 모은다. */
  function fall(from: Ledge, ledges: Ledge[], vx = 100, width = 1400) {
    const falling = new Falling();
    const ball = toppling(vx);
    falling.add(ball, from);
    const path: { x: number; y: number }[] = [];
    for (let i = 0; i < 300; i++) {
      const crashed = falling.step(1 / 60, ledges, width);
      path.push({ x: ball.x, y: ball.y });
      if (crashed.length === 0) continue;
      expect(crashed).toEqual([ball]);
      expect([...falling.balls]).toEqual([]);
      return { ball, path };
    }
    throw new Error('never crashed');
  }

  test('카드 끝까지 굴러간 눈덩이는 구르던 속도로 떨어져 나온다', () => {
    const { roller } = snowyCard();
    const { dropped, crashed } = sweep(roller, 700, 1000, 0.6);
    const { dropped: later } = rest(roller);
    expect(crashed).toEqual([]);
    const ball = only([...dropped, ...later]);
    expect(ball.vx).toBeGreaterThan(100);
    expect(roller.balls).toEqual([]);
    const from = ledge(100, 200, 1000, 100);
    const falling = new Falling();
    const speed = ball.vx;
    falling.add(ball, from);
    falling.step(1 / 60, [from], 1400);
    expect(ball.vx).toBeGreaterThan(speed * 0.8);
  });

  test('카드의 모서리를 뚫지 않고 넘어 점점 빨리 떨어져, 맨 아래의 눈에서 부딪힌다', () => {
    const from = card();
    const { ball, path } = fall(from, [from, floor()], 20);
    for (const { x, y } of path) if (y > 215 && y < 290) expect(x).toBeGreaterThan(800 + 13);
    const drops = path.slice(1).map(({ y }, i) => y - (path[i]?.y ?? 0));
    expect(drops.at(-2)).toBeGreaterThan((drops[5] ?? 0) * 3);
    expect(ball.y + ball.radius).toBeGreaterThan(890);
    expect(ball.y + ball.radius).toBeLessThan(912);
  });

  test.each([
    ['윗면', () => ledge(700, 500, 400, 100), [0, 1400], [470, 502]],
    ['옆면', () => ledge(860, 150, 300, 700), [840, 850], [0, 900]],
  ] as const)('다른 컴포넌트의 %s에 부딪힌다', (_, other, x, y) => {
    const from = card();
    const { ball } = fall(from, [from, other(), floor()], 200);
    expect(ball.x).toBeGreaterThan(x[0]);
    expect(ball.x).toBeLessThan(x[1]);
    expect(ball.y).toBeGreaterThan(y[0]);
    expect(ball.y).toBeLessThan(y[1]);
  });

  test('창의 벽에 부딪힌다', () => {
    const from = card();
    const { ball } = fall(from, [from, floor(900)], 500, 900);
    expect(ball.x + ball.radius).toBeGreaterThan(895);
    expect(ball.x + ball.radius).toBeLessThan(907);
    expect(ball.y).toBeLessThan(800);
  });

  test('떨어지는 동안 컴포넌트가 옮겨 가면 옮긴 자리에서 부딪힌다', () => {
    const from = card();
    const other = ledge(700, 700, 400, 100);
    const falling = new Falling();
    const ball = toppling(100);
    falling.add(ball, from);
    for (let i = 0; i < 20; i++) falling.step(1 / 60, [from, other, floor()], 1400);
    // 아래로 스크롤하면 눈덩이도 컴포넌트도 함께 올라간다.
    const y = ball.y;
    falling.scroll(150, 900);
    from.y -= 150;
    other.y -= 150;
    expect(ball.y).toBe(y - 150);
    let crashed: Ball[] = [];
    while (crashed.length === 0) crashed = falling.step(1 / 60, [from, other, floor()], 1400);
    expect(ball.y + ball.radius).toBeGreaterThan(535);
    expect(ball.y + ball.radius).toBeLessThan(565);
  });

  test.each([1000, -1000])('스크롤(%s)로 화면 밖에 나가면 부딪히지 않고 없어진다', (distance) => {
    const from = card();
    const falling = new Falling();
    falling.add(toppling(100), from);
    falling.scroll(distance, 900);
    expect([...falling.balls]).toEqual([]);
    expect(falling.step(1 / 60, [from, floor()], 1400)).toEqual([]);
  });

  test.each([
    ['오른쪽', 1000, 1],
    ['왼쪽', 0, -1],
  ])('바닥에서 구르던 눈덩이는 %s 벽에 부딪힌다', (_, wall, way) => {
    const { roller } = snowyCard({ walled: true });
    const { dropped, crashed } = sweep(roller, wall - 250 * way, wall, 0.5);
    const later = rest(roller);
    expect([...dropped, ...later.dropped]).toEqual([]);
    const ball = only([...crashed, ...later.crashed]);
    expect(Math.abs(ball.x - wall)).toBeLessThan(ball.radius);
    expect(roller.balls).toEqual([]);
  });
});

describe('흩어지기', () => {
  test('누른 자리에서 가장 가까운 눈덩이를 찾고, 뺀 것은 남지 않는다', () => {
    const { roller } = snowyCard();
    sweep(roller, 300, 360);
    rest(roller);
    const first = only(roller.balls);
    sweep(roller, 700, 640);
    rest(roller);
    expect(roller.find(first.x + 3, first.y - 3, 3)).toBe(first);
    expect(roller.find(first.x, first.y - 60, 3)).toBeUndefined();
    expect(roller.remove(first)).toBe(true);
    expect(roller.remove(first)).toBe(false);
    expect(roller.balls).toHaveLength(1);
  });

  test('눈덩이는 그 자리에서 크기에 맞는 양의 눈발로 흩어져 떨어지다 사라진다', () => {
    const pieces = [8, 16, 24].map((radius) => {
      const grains = new Grains(seeded(23));
      grains.shatter({ x: 300, y: 200, vx: 0, vy: 0, radius, angle: 0, shape: 0 });
      const count = grains.list.length;
      for (const { x, y } of grains.list) {
        expect(Math.hypot(x - 300, y - 200)).toBeLessThanOrEqual(radius);
      }
      for (let i = 0; i < 45; i++) grains.step(1 / 60);
      const middle = grains.list.reduce((sum, { y }) => sum + y, 0) / grains.list.length;
      expect(middle).toBeGreaterThan(210);
      for (let i = 0; i < 120; i++) grains.step(1 / 60);
      expect(grains.list).toEqual([]);
      return count;
    });
    const [small = 0, middle = 0, large = 0] = pieces;
    expect(small).toBeGreaterThan(10);
    expect(middle).toBeGreaterThan(small * 1.5);
    expect(large).toBeGreaterThan(middle * 1.5);
  });

  test('다 큰 눈덩이를 이어서 부숴도 둘 다 눈발이 흩어진다', () => {
    const grains = new Grains(seeded(5));
    const ball = { y: 200, vx: 0, vy: 0, radius: 42, angle: 0, shape: 0 };
    grains.shatter({ ...ball, x: 100 });
    for (let i = 0; i < 18; i++) grains.step(1 / 60);
    const before = grains.list.length;
    grains.shatter({ ...ball, x: 700 });
    expect(before).toBeGreaterThan(100);
    expect(grains.list.length - before).toBeGreaterThan(100);
  });
});
