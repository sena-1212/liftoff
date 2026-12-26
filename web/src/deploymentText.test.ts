import { describe, expect, test } from 'vitest';
import { reasonText, relativeTime } from './deploymentText';
import { app } from './test/server';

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

// spec/user-onboarding-9-auto-build.md 기준 19.
describe('Dockerfile이 없는 앱의 실패 안내', () => {
  const textOf = (code: string, detail?: { timeout_seconds: number }) =>
    reasonText(app('my-app', 'haneul-dev/my-app'), { status: 'failed', reason: { code, detail } })
      ?.body ?? '';

  test.each(['build_failed', 'build_timeout'])('%s는 Dockerfile을 고치라고 하지 않는다', (code) => {
    expect(textOf(code, { timeout_seconds: 900 })).toMatch(/푸시해 주세요/);
    expect(textOf(code, { timeout_seconds: 900 })).not.toContain('Dockerfile');
  });

  test('시작하지 못했으면 Dockerfile이 있을 때만 CMD와 ENTRYPOINT를 보라고 한다', () => {
    expect(textOf('start_failed')).toMatch(/^시작 명령을 확인.*Dockerfile이 있으면 CMD/);
  });

  test('전에 Dockerfile이 없어 실패한 기록은 추가하라고 하지 않는다', () => {
    expect(textOf('dockerfile_missing')).toBe('지금은 Dockerfile 없이도 배포할 수 있습니다.');
  });
});
