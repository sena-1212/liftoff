// 환경 변수의 이름과 값을 검사한다. 저장할 때 서버가 다시 검사한다.

/** 앱 하나의 이름과 값을 합친 상한(UTF-8 바이트). */
export const ENV_MAX_BYTES = 65_536;

/** 두 종류를 부르는 말. 화면 어디서나 이 이름으로 부른다. */
export const KINDS = {
  secret: {
    name: 'Secret',
    tab: 'Secrets',
    about: '비밀번호, API 키처럼 숨겨야 하는 값입니다.',
    inBuild: 'RUN --mount=type=secret,id=이름',
    buildNote:
      '값을 바꿨으면 ‘새로 빌드해서 배포’를, 이미 배포했으면 ‘다시 배포’를 눌러야 빌드에 반영됩니다.',
  },
  plain: {
    name: 'Variable',
    tab: 'Variables',
    about: '로그 수준, 주소처럼 숨기지 않아도 되는 값입니다.',
    inBuild: 'ARG 이름',
    buildNote: '빌드에 쓴 값은 이미지에 남을 수 있습니다.',
  },
} as const;

/** 환경 변수를 배포하는 두 방법. */
export const DEPLOY_WITH = { rebuild: '새로 빌드해서 배포', reuse: '빌드 없이 배포' } as const;

export const kindOf = (secret: boolean) => KINDS[secret ? 'secret' : 'plain'];

const BROWSER_PREFIXES = ['VITE_', 'NEXT_PUBLIC_', 'REACT_APP_'];

/** 브라우저 코드에 들어가는 이름이면 알릴 것. */
export function publicNote(name: string, secret: boolean): string | undefined {
  if (!BROWSER_PREFIXES.some((prefix) => name.startsWith(prefix))) return undefined;
  const what = '브라우저에 공개되어 누구나 볼 수 있는 값입니다.';
  return secret ? `${what} 보통 Variables에 추가합니다.` : what;
}

const bytes = new TextEncoder();
export const sizeOf = (name: string, value: string): number =>
  bytes.encode(name).length + bytes.encode(value).length;

export const ENV_ERRORS: Record<string, string> = {
  env_name_required: '이름을 입력해 주세요.',
  invalid_env_name: '영문, 숫자, 밑줄(_)만 쓸 수 있고 숫자로 시작할 수 없습니다.',
  reserved_env_name: 'LIFTOFF_로 시작하는 이름은 쓸 수 없습니다.',
  invalid_env_value: '사용할 수 없는 문자가 있습니다.',
  invalid_env_port: '1~65535 사이의 숫자를 입력해 주세요.',
  secret_env_port: 'PORT는 Variables에 추가해 주세요.',
  env_secret_to_plain: 'Secrets에 이미 있어 추가할 수 없습니다.',
  env_too_large: '이름과 값을 합쳐 64KB까지 저장할 수 있습니다.',
};

export function nameError(name: string): string | undefined {
  if (!name) return ENV_ERRORS.env_name_required;
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return ENV_ERRORS.invalid_env_name;
  if (name.startsWith('LIFTOFF_')) return ENV_ERRORS.reserved_env_name;
}

export function valueError(name: string, value: string): string | undefined {
  if (value.includes('\0')) return ENV_ERRORS.invalid_env_value;
  if (name === 'PORT' && !(/^\d{1,5}$/.test(value) && +value >= 1 && +value <= 65_535)) {
    return ENV_ERRORS.invalid_env_port;
  }
  if (sizeOf(name, value) > ENV_MAX_BYTES) return ENV_ERRORS.env_too_large;
}

/** 값 앞뒤의 공백이나 줄바꿈을 알린다. 넣은 그대로 저장한다. */
export function edgeNote(value: string): string | undefined {
  const what = (edge: string) => (/[\r\n]/.test(edge) ? '줄바꿈' : '공백');
  const start = /^\s+/.exec(value)?.[0];
  const end = /\s+$/.exec(value)?.[0];
  if (!start && !end) return undefined;
  const asIs = '그대로 저장됩니다.';
  if (start && start.length === value.length) return `값에 공백만 있습니다. ${asIs}`;
  if (start && end) {
    return what(start) === what(end)
      ? `값 앞뒤에 ${what(start)}이 있습니다. ${asIs}`
      : `값 앞에 ${what(start)}, 뒤에 ${what(end)}이 있습니다. ${asIs}`;
  }
  return start
    ? `값 앞에 ${what(start)}이 있습니다. ${asIs}`
    : `값 뒤에 ${what(end ?? '')}이 있습니다. ${asIs}`;
}
