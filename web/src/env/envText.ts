// 환경 변수의 이름과 값을 검사하고 `.env` 내용을 읽는다. 저장할 때 서버가 다시 검사한다.

/** 앱 하나의 이름과 값을 합친 상한(UTF-8 바이트). */
export const ENV_MAX_BYTES = 65_536;

/** 두 종류를 부르는 말. 화면 어디서나 이 이름으로 부른다. */
export const KINDS = {
  secret: {
    name: 'Secret',
    tab: 'Secrets',
    about: '비밀번호, API 키처럼 숨겨야 하는 값입니다. 저장하면 다시 볼 수 없습니다.',
  },
  plain: {
    name: 'Variable',
    tab: 'Variables',
    about: '로그 수준, 주소처럼 숨기지 않아도 되는 값입니다.',
  },
} as const;

export const kindOf = (secret: boolean) => KINDS[secret ? 'secret' : 'plain'];

const BROWSER_PREFIXES = ['VITE_', 'NEXT_PUBLIC_', 'REACT_APP_'];

/** 브라우저 코드에 들어가 누구나 볼 수 있는 이름인지. */
export const isPublicName = (name: string): boolean =>
  BROWSER_PREFIXES.some((prefix) => name.startsWith(prefix));

const bytes = new TextEncoder();
export const sizeOf = (name: string, value: string): number =>
  bytes.encode(name).length + bytes.encode(value).length;

export const ENV_ERRORS: Record<string, string> = {
  env_name_required: '이름을 입력해 주세요.',
  invalid_env_name: '영문, 숫자, 밑줄(_)만 쓸 수 있고 숫자로 시작할 수 없습니다.',
  reserved_env_name: 'LIFTOFF_로 시작하는 이름은 쓸 수 없습니다.',
  env_name_repeated: '중복된 이름입니다.',
  invalid_env_value: '사용할 수 없는 문자가 있습니다.',
  invalid_env_port: '1~65535 사이의 숫자를 입력해 주세요.',
  secret_env_port: 'PORT는 Variables에 추가해 주세요.',
  env_secret_to_plain: 'Secrets에 이미 있는 이름입니다.',
  env_value_required: '값을 입력해 주세요.',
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
export function edgeWarning(value: string): string | undefined {
  const what = (edge: string) => (/[\r\n]/.test(edge) ? '줄바꿈' : '공백');
  const start = /^\s+/.exec(value)?.[0];
  const end = /\s+$/.exec(value)?.[0];
  if (!start && !end) return undefined;
  if (start && start.length === value.length) return '값에 공백만 있습니다.';
  if (start && end) {
    return what(start) === what(end)
      ? `값 앞뒤에 ${what(start)}이 있습니다.`
      : `값 앞에 ${what(start)}, 뒤에 ${what(end)}이 있습니다.`;
  }
  return start ? `값 앞에 ${what(start)}이 있습니다.` : `값 뒤에 ${what(end ?? '')}이 있습니다.`;
}

export interface EnvEntry {
  name: string;
  value: string;
  line: number;
}

export interface EnvRejected {
  line: number;
  /** 이름을 읽었으면 이름, 아니면 그 줄의 앞부분. */
  text: string;
  why: string;
}

const QUOTES = ['"', "'", '`'];

/** `.env` 내용을 읽는다. `$이름`은 바꾸지 않고, 같은 이름은 마지막 것을 쓴다. */
export function parseEnv(text: string): { entries: EnvEntry[]; rejected: EnvRejected[] } {
  const lines = text.replace(/^\uFEFF/, '').split(/\r\n|\n|\r/);
  const entries = new Map<string, EnvEntry>();
  const rejected: EnvRejected[] = [];
  for (let at = 0; at < lines.length; at++) {
    const line = at + 1;
    const source = (lines[at] ?? '').trim();
    if (!source || source.startsWith('#')) continue;
    const equals = source.indexOf('=');
    if (equals < 0) {
      // 값이 섞여 있을 수 있어 앞부분만 보인다.
      const text = source.length > 24 ? `${source.slice(0, 24)}…` : source;
      rejected.push({ line, text, why: '이름=값 형식이 아닙니다.' });
      continue;
    }
    const name = source
      .slice(0, equals)
      .replace(/^export\s+/, '')
      .trim();
    let value = source.slice(equals + 1).trimStart();
    const quote = QUOTES.find((each) => value.startsWith(each));
    if (quote) {
      // 닫는 따옴표가 나올 때까지 뒤의 줄을 잇는다. 이을 때는 줄 앞뒤의 공백도 그대로 둔다.
      const first = lines[at] ?? '';
      let body = first.slice(first.indexOf(quote, first.indexOf('=')) + 1);
      let close = closing(body, quote);
      let end = at;
      while (close < 0 && end + 1 < lines.length) {
        body += `\n${lines[++end]}`;
        close = closing(body, quote);
      }
      if (close < 0) {
        rejected.push({ line, text: name, why: '따옴표가 닫히지 않았습니다.' });
        continue;
      }
      at = end;
      value = body.slice(0, close);
      if (quote === '"') {
        value = value.replace(/\\([nr"\\])/g, (_, each) =>
          each === 'n' ? '\n' : each === 'r' ? '\r' : each,
        );
      }
    } else {
      value = value.replace(/(^|\s)#.*$/, '').trimEnd();
    }
    const why = nameError(name) ?? valueError(name, value);
    if (why) {
      rejected.push({ line, text: name || source, why });
      continue;
    }
    entries.delete(name);
    entries.set(name, { name, value, line });
  }
  return { entries: [...entries.values()].sort((a, b) => a.line - b.line), rejected };
}

function closing(text: string, quote: string): number {
  for (let i = 0; i < text.length; i++) {
    if (quote === '"' && text[i] === '\\') i++;
    else if (text[i] === quote) return i;
  }
  return -1;
}
