import { describe, expect, test } from 'vitest';
import { isWinter } from './season';
import { Grains, Pace, Pile, type Random, Snowfall } from './sim';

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
