import { describe, expect, test } from 'vitest';
import { edgeNote, nameError, publicNote, valueError } from './envText';

// 기준의 번호는 spec/user-onboarding-8-env-vars.md의 것이다.

// 기준 15.
describe('넣을 수 없는 이름과 값', () => {
  test.each(['', '1A', 'A-B', 'A B', '한글', 'LIFTOFF_X'])('이름 %j은 넣을 수 없다', (name) => {
    expect(nameError(name)).toBeTruthy();
  });
  test.each(['A', '_a1', 'liftoff_x', 'LIFTOFF'])('이름 %s는 넣을 수 있다', (name) => {
    expect(nameError(name)).toBeUndefined();
  });
  test.each(['', '0', '65536', '80a', '+80', '8 0'])('PORT는 %j일 수 없다', (value) => {
    expect(valueError('PORT', value)).toBeTruthy();
  });
  test('값에는 NUL만 넣을 수 없고, 이름과 합쳐 UTF-8로 65,536바이트까지다', () => {
    expect(valueError('PORT', '65535')).toBeUndefined();
    expect(valueError('A', 'a\0b')).toBeTruthy();
    expect(valueError('A', '')).toBeUndefined();
    expect(valueError('A', ' \n값\t')).toBeUndefined();
    expect(valueError('A', 'x'.repeat(65_535))).toBeUndefined();
    expect(valueError('A', '가'.repeat(21_846))).toBeTruthy();
  });
});

// 기준 19.
test.each([
  ['값', undefined],
  ['', undefined],
  ['값 ', '값 뒤에 공백이 있습니다. 그대로 저장됩니다.'],
  [' 값', '값 앞에 공백이 있습니다. 그대로 저장됩니다.'],
  [' 값 ', '값 앞뒤에 공백이 있습니다. 그대로 저장됩니다.'],
  ['  ', '값에 공백만 있습니다. 그대로 저장됩니다.'],
  ['값\n', '값 뒤에 줄바꿈이 있습니다. 그대로 저장됩니다.'],
  [' 값\n', '값 앞에 공백, 뒤에 줄바꿈이 있습니다. 그대로 저장됩니다.'],
])('값 %j의 앞뒤 공백 안내는 %s', (value, expected) => {
  expect(edgeNote(value)).toBe(expected);
});

test('브라우저 코드에 들어가는 이름이면 알린다', () => {
  for (const name of ['VITE_A', 'NEXT_PUBLIC_A', 'REACT_APP_A']) {
    expect(publicNote(name, false)).toMatch(/누구나 볼 수 있는/);
    expect(publicNote(name, true)).toMatch(/보통 Variables에 추가/);
  }
  for (const name of ['A_VITE_', 'NEXT_A', 'vite_a', 'API_KEY']) {
    expect(publicNote(name, true)).toBeUndefined();
  }
});
