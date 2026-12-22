import { describe, expect, test } from 'vitest';
import { relativeTime } from './deploymentText';

const NOW = Date.parse('2026-12-21T06:00:00Z');
const ago = (seconds: number) => new Date(NOW - seconds * 1000).toISOString();

const MINUTE = 60;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

describe('상대 시각', () => {
  test.each([
    ['0초 전', '방금', 0],
    ['59초 전', '방금', 59],
    ['기기의 시계가 늦어 미래인 시각', '방금', -30],
    ['1분 전', '1분 전', MINUTE],
    ['59분 59초 전', '59분 전', HOUR - 1],
    ['1시간 전', '1시간 전', HOUR],
    ['23시간 59분 전', '23시간 전', DAY - MINUTE],
    ['24시간 전', '1일 전', DAY],
    ['47시간 전', '1일 전', 2 * DAY - HOUR],
    ['48시간 전', '2일 전', 2 * DAY],
    ['29일 전', '29일 전', 29 * DAY],
    ['30일 전', '1개월 전', 30 * DAY],
    ['365일 전', '1년 전', 365 * DAY],
    ['3년 전', '3년 전', 3 * 365 * DAY],
  ])('%s는 "%s"로 보인다', (_, shown, seconds) => {
    expect(relativeTime(ago(seconds), NOW)).toBe(shown);
  });
});
