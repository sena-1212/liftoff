import { describe, expect, test } from 'vitest';
import { edgeWarning, isPublicName, nameError, parseEnv, valueError } from './envText';

const read = (text: string) =>
  Object.fromEntries(parseEnv(text).entries.map(({ name, value }) => [name, value]));

// spec/user-onboarding-8-env-vars.md 기준 16.
describe('.env 읽기', () => {
  test.each([
    ['주석과 빈 줄은 읽지 않는다', '# 설명\n\nA=1\n  # 또 설명\nB=2', { A: '1', B: '2' }],
    ['값 뒤의 주석은 값이 아니다', 'A=1 # 설명', { A: '1' }],
    ['붙어 있는 #은 값이다', 'A=ab#cd', { A: 'ab#cd' }],
    ['따옴표 안의 #은 값이다', 'A="ab # cd" # 설명', { A: 'ab # cd' }],
    ['export를 뗀다', 'export A=1', { A: '1' }],
    ['따옴표를 벗긴다', `A="큰 것"\nB='작은 것'`, { A: '큰 것', B: '작은 것' }],
    ['따옴표 안의 앞뒤 공백은 남는다', 'A=" x "', { A: ' x ' }],
    ['따옴표가 없으면 앞뒤 공백을 뗀다', 'A =  x y  ', { A: 'x y' }],
    [
      '따옴표 안의 여러 줄을 잇는다',
      'KEY="-----BEGIN-----\nab=c\n\n-----END-----"\nB=2',
      { KEY: '-----BEGIN-----\nab=c\n\n-----END-----', B: '2' },
    ],
    ['큰따옴표 안의 \\n은 줄바꿈이다', 'A="a\\nb"', { A: 'a\nb' }],
    ['작은따옴표 안의 \\n은 그대로다', "A='a\\nb'", { A: 'a\\nb' }],
    ['따옴표 없는 \\n은 그대로다', 'A=a\\nb', { A: 'a\\nb' }],
    ['$이름은 바꾸지 않는다', 'A=1\nB=$A\nC="$A/x"', { A: '1', B: '$A', C: '$A/x' }],
    // biome-ignore lint/suspicious/noTemplateCurlyInString: `.env`에 적는 글이다.
    ['중괄호를 쓴 $이름도 바꾸지 않는다', 'B="${A}/x"', { B: '${A}/x' }],
    ['같은 이름은 마지막 것을 쓴다', 'A=1\nB=2\nA=3', { A: '3', B: '2' }],
    ['빈 값도 읽는다', 'A=\nB=""', { A: '', B: '' }],
    ['값 안의 =는 값이다', 'A=x=y==', { A: 'x=y==' }],
    ['Windows 줄바꿈과 BOM을 읽는다', '\uFEFFA=1\r\nB=2\r\n', { A: '1', B: '2' }],
  ])('%s', (_, text, expected) => {
    expect(read(text)).toEqual(expected);
    expect(parseEnv(text).rejected).toEqual([]);
  });

  test('읽지 못한 줄은 몇 번째 줄이 왜 빠졌는지 알리고, 나머지는 읽는다', () => {
    const { entries, rejected } = parseEnv('A=1\n아무 글\nB="닫지 않음\nC=3');
    expect(entries.map(({ name }) => name)).toEqual(['A', 'C']);
    expect(rejected).toEqual([
      { line: 2, text: '아무 글', why: '이름=값 형식이 아닙니다.' },
      { line: 3, text: 'B', why: '따옴표가 닫히지 않았습니다.' },
    ]);
  });
});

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
  ['값 ', '값 뒤에 공백이 있습니다.'],
  [' 값', '값 앞에 공백이 있습니다.'],
  ['값\n', '값 뒤에 줄바꿈이 있습니다.'],
  [' 값\n', '값 앞에 공백, 뒤에 줄바꿈이 있습니다.'],
])('값 %j의 앞뒤 공백 안내는 %s', (value, expected) => {
  expect(edgeWarning(value)).toBe(expected);
});

test('브라우저 코드에 들어가는 이름을 안다', () => {
  expect(['VITE_A', 'NEXT_PUBLIC_A', 'REACT_APP_A'].every(isPublicName)).toBe(true);
  expect(['A_VITE_', 'NEXT_A', 'vite_a', 'API_KEY'].some(isPublicName)).toBe(false);
});
