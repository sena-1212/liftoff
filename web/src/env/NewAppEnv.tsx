import { Button } from '@astryxdesign/core/Button';
import { useRef } from 'react';
import { flushSync } from 'react-dom';
import { IconAction } from '../components/IconAction';
import { DeleteButton } from './DeleteButton';
import css from './Env.module.css';
import {
  checkInput,
  EMPTY_INPUT,
  EnvFields,
  type EnvInput,
  EnvName,
  type InputErrors,
  isBlank,
  ValueText,
} from './EnvFields';
import type { SaveFailure } from './envQueries';
import { KINDS } from './envText';
import { KindTip } from './KindTip';

type Kind = keyof typeof KINDS;
const KIND_KEYS: Kind[] = ['secret', 'plain'];

/** 앱을 만들 때 함께 넣을 환경 변수. */
export interface NewEnv {
  added: (EnvInput & { secret: boolean })[];
  /** 종류마다 열어 둔 칸에 적은 것. */
  inputs: Partial<Record<Kind, EnvInput>>;
  /** 마지막으로 넣지 못한 이유. */
  refused?: { kind: Kind; errors: InputErrors };
}

export const NO_ENV: NewEnv = { added: [], inputs: {} };

export const hasInput = ({ added, inputs }: NewEnv): boolean =>
  added.length > 0 || Object.values(inputs).some((input) => !isBlank(input));

/** 적은 것을 목록에 넣는다. 같은 이름이 있으면 값을 바꾼다. */
function add({ added, inputs }: NewEnv, kind: Kind): NewEnv {
  const { [kind]: input = EMPTY_INPUT, ...rest } = inputs;
  const secret = kind === 'secret';
  const errors = checkInput(input, secret, added);
  if (errors) return { added, inputs, refused: { kind, errors } };
  const item = { ...input, secret };
  const isIn = added.some(({ name }) => name === item.name);
  return {
    added: isIn ? added.map((each) => (each.name === item.name ? item : each)) : [...added, item],
    inputs: rest,
  };
}

/** "저장"을 누르지 않고 적어 둔 것까지 넣는다. 넣지 못한 것이 있으면 거기서 멈춘다. */
export function addAll(env: NewEnv): NewEnv {
  let next: NewEnv = { added: env.added, inputs: env.inputs };
  for (const kind of KIND_KEYS) {
    const input = next.inputs[kind];
    if (input && !isBlank(input) && !next.refused) next = add(next, kind);
  }
  return next;
}

/** 서버가 거절한 변수를 고칠 수 있게 칸으로 되돌린다. */
export function takeBack(env: NewEnv, { name, field, message }: SaveFailure): NewEnv {
  const item = env.added.find((each) => each.name === name);
  if (!item) return env;
  const kind = item.secret ? 'secret' : 'plain';
  return {
    added: env.added.filter((each) => each !== item),
    inputs: { ...env.inputs, [kind]: { name: item.name, value: item.value } },
    refused: { kind, errors: { [field]: message } },
  };
}

interface NewAppEnvProps {
  env: NewEnv;
  onChange: (env: NewEnv) => void;
  isDisabled: boolean;
}

/** 앱 화면의 두 탭처럼 종류마다 나눠 하나씩 넣는다. */
export function NewAppEnv({ env, onChange, isDisabled }: NewAppEnvProps) {
  const { added, inputs, refused } = env;
  const sections = useRef<Partial<Record<Kind, HTMLElement | null>>>({});
  /** 누른 버튼이 사라지면 그 종류의 `+`나 이름 칸으로 초점을 옮긴다. */
  const changeAndFocus = (next: NewEnv, kind: Kind) => {
    flushSync(() => onChange(next));
    if (next.refused) return;
    sections.current[kind]?.querySelector<HTMLElement>('input, [data-action="add"]')?.focus();
  };
  return KIND_KEYS.map((kind) => {
    const { name: kindName, tab } = KINDS[kind];
    const secret = kind === 'secret';
    const input = inputs[kind];
    const mine = added.filter((each) => each.secret === secret);
    const set = (next: EnvInput) => onChange({ added, inputs: { ...inputs, [kind]: next } });
    return (
      <section
        key={kind}
        className={css.kind}
        aria-label={tab}
        ref={(section) => {
          sections.current[kind] = section;
        }}
      >
        <div className={css.kindHead}>
          <h3>{tab}</h3>
          <KindTip secret={secret} />
          {!input && (
            <IconAction
              action="add"
              target={kindName}
              isDisabled={isDisabled}
              onClick={() => set(EMPTY_INPUT)}
            />
          )}
        </div>
        {input && (
          <div className={css.kindInput}>
            <EnvFields
              secret={secret}
              input={input}
              onChange={set}
              errors={refused?.kind === kind ? refused.errors : undefined}
              saved={added}
              isDisabled={isDisabled}
            />
            <div className={css.actions}>
              <Button
                label={`${kindName} 저장`}
                isDisabled={isDisabled}
                onClick={() => changeAndFocus(add(env, kind), kind)}
              >
                저장
              </Button>
              <Button
                label="취소"
                variant="ghost"
                isDisabled={isDisabled}
                onClick={() => {
                  const { [kind]: _, ...rest } = inputs;
                  changeAndFocus({ added, inputs: rest }, kind);
                }}
              />
            </div>
          </div>
        )}
        {mine.length > 0 && (
          <ul className={css.list} aria-label={`추가한 ${tab}`}>
            {mine.map((each) => (
              <li key={each.name} className={css.row}>
                <div className={css.plain}>
                  <span className={css.summary}>
                    <EnvName name={each.name} secret={secret} />
                    {!secret && (
                      <span className={css.saved}>
                        <ValueText value={each.value} />
                      </span>
                    )}
                  </span>
                </div>
                <DeleteButton
                  name={each.name}
                  description="입력한 값이 사라집니다."
                  isDisabled={isDisabled}
                  onDelete={() =>
                    changeAndFocus({ added: added.filter((other) => other !== each), inputs }, kind)
                  }
                />
              </li>
            ))}
          </ul>
        )}
      </section>
    );
  });
}
