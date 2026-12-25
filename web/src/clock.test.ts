import { beforeEach, describe, expect, test, vi } from 'vitest';
import { serverNow, syncClock } from './clock';

/** 기기 시계. 초가 바뀌는 때와 어긋나게 둔다. */
const NOW = Date.parse('2026-12-21T06:00:00Z') + 400;
const date = (at: number) => new Date(at).toUTCString();

describe('서버 시각', () => {
  beforeEach(() => {
    vi.spyOn(Date, 'now').mockReturnValue(NOW);
    // 앞 시험에서 맞춘 것을 0으로 되돌린다.
    syncClock(date(0), 1000, 0);
  });

  test('시계가 맞으면 응답이 느려도 옮기지 않는다', () => {
    syncClock(date(NOW - 3000), NOW - 5000, NOW);
    syncClock(date(NOW), NOW - 100, NOW);
    expect(serverNow()).toBe(NOW);
  });

  test.each([600_000, -600_000])('서버 시계가 %i ms 다르면 1초 안으로 맞춘다', (ahead) => {
    for (const passed of [0, 300, 700]) {
      syncClock(date(NOW + passed + ahead), NOW + passed - 50, NOW + passed);
      expect(Math.abs(serverNow() - (NOW + ahead))).toBeLessThanOrEqual(1000);
    }
  });

  test('기기의 시계를 고치면 다음 응답에서 다시 맞춘다', () => {
    syncClock(date(NOW + 600_000), NOW - 50, NOW);
    syncClock(date(NOW), NOW - 50, NOW);
    expect(Math.abs(serverNow() - NOW)).toBeLessThanOrEqual(1000);
  });

  test.each([null, '', '어제'])('시각이 없거나 읽을 수 없으면(%s) 그대로 둔다', (header) => {
    syncClock(header, NOW - 50, NOW);
    expect(serverNow()).toBe(NOW);
  });
});
