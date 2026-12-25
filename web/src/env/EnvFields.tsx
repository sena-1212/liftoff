import { TextArea } from '@astryxdesign/core/TextArea';
import { TextInput } from '@astryxdesign/core/TextInput';
import { type KeyboardEvent, useEffect, useRef, useState } from 'react';
import type { EnvVar } from '../api';
import { Icon } from '../components/Icon';
import css from './Env.module.css';
import {
  ENV_ERRORS,
  ENV_MAX_BYTES,
  edgeNote,
  kindOf,
  nameError,
  publicNote,
  sizeOf,
  valueError,
} from './envText';

/** 새로 넣으려고 적는 변수. */
export interface EnvInput {
  name: string;
  value: string;
}

export interface InputErrors {
  name?: string;
  value?: string;
}

export const EMPTY_INPUT: EnvInput = { name: '', value: '' };

export const isBlank = ({ name, value }: EnvInput): boolean => name === '' && value === '';

/** 넣기 전에 검사한다. `saved`는 이미 넣은 두 종류의 변수 전체다. */
export function checkInput(
  { name, value }: EnvInput,
  secret: boolean,
  saved: EnvVar[],
): InputErrors | undefined {
  const others = saved.filter((each) => each.name !== name);
  const size = others.reduce((sum, each) => sum + sizeOf(each.name, each.value ?? ''), 0);
  const errors = {
    name: nameError(name) ?? kindError(name, secret, saved),
    value:
      valueError(name, value) ??
      (size + sizeOf(name, value) > ENV_MAX_BYTES ? ENV_ERRORS.env_too_large : undefined),
  };
  return errors.name || errors.value ? errors : undefined;
}

/** 이 종류로 넣을 수 없는 이름이면 그 이유. */
function kindError(name: string, secret: boolean, saved: EnvVar[]): string | undefined {
  if (saved.some((each) => each.name === name && each.secret !== secret)) {
    return `${kindOf(!secret).tab}에 이미 있어 추가할 수 없습니다.`;
  }
  return name === 'PORT' && secret ? ENV_ERRORS.secret_env_port : undefined;
}

/** 칸 아래의 상자에 보일 것. 오류가 없을 때만 안내를 보인다. */
const statusOf = (error: string | undefined, notes: (string | undefined)[]) => {
  const note = notes.filter(Boolean).join(' ');
  if (error) return { type: 'error', message: error } as const;
  return note ? ({ type: 'warning', message: note } as const) : undefined;
};

interface ValueInputProps {
  label: string;
  value: string;
  onChange: (value: string) => void;
  error?: string;
  /** 저장을 막지 않는 안내. */
  notes?: (string | undefined)[];
  isDisabled?: boolean;
  isReadOnly?: boolean;
}

/** 줄 수에 맞춰 늘어나는 값 칸. */
export function ValueInput({ value, error, notes = [], ...rest }: ValueInputProps) {
  return (
    <TextArea
      {...rest}
      containerClassName={css.value}
      width="100%"
      rows={Math.min(8, value.split('\n').length)}
      hasSpellCheck={false}
      autoCapitalize="none"
      autoComplete="off"
      value={value}
      status={statusOf(error, rest.isReadOnly ? [] : [...notes, edgeNote(value)])}
      statusVariant="detached"
    />
  );
}

/** 목록에 보이는 이름. Secret이면 앞에 자물쇠를 둔다. */
export function EnvName({ name, secret }: { name: string; secret: boolean }) {
  return (
    <span className={css.name}>
      {secret && <Icon name="lock" />}
      {name}
    </span>
  );
}

/** 값을 한 줄로 줄여 보인다. */
export function ValueText({ value }: { value: string }) {
  if (value === '') return <span className={css.note}>빈 값</span>;
  const lines = value.split('\n').length;
  return (
    <span className={css.line} title={value}>
      <code>{value.trimStart().split('\n')[0]}</code>
      {lines > 1 && <span className={css.note}>{lines}줄</span>}
    </span>
  );
}

interface EnvFieldsProps {
  secret: boolean;
  input: EnvInput;
  onChange: (input: EnvInput) => void;
  /** 넣지 못한 이유. 새로 생기면 그 칸으로 초점을 옮긴다. */
  errors?: InputErrors;
  /** 이미 넣은 두 종류의 변수 전체. */
  saved: EnvVar[];
  /** 누를 버튼의 이름. */
  verb: '저장' | '추가';
  isDisabled: boolean;
}

const TYPING_PAUSE = 400;

/** 변수 하나의 이름 칸과 값 칸. */
export function EnvFields(props: EnvFieldsProps) {
  const { secret, input, onChange, errors, saved, verb, isDisabled } = props;
  const { name, value } = input;
  const box = useRef<HTMLDivElement>(null);
  // 이름은 적기를 멈추면 검사한다. 칸을 떠날 때 알리면 누르려던 버튼이 밀려 눌리지 않는다.
  const [isTyping, setTyping] = useState(false);
  useEffect(() => {
    if (!isTyping || !name) return;
    const timer = setTimeout(() => setTyping(false), TYPING_PAUSE);
    return () => clearTimeout(timer);
  }, [isTyping, name]);
  useEffect(() => box.current?.querySelector('input')?.focus(), []);
  useEffect(() => {
    if (!errors || isDisabled) return;
    box.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [errors, isDisabled]);

  const isChecked = !isTyping && name !== '';
  const wrongName =
    errors?.name ?? (isChecked ? (nameError(name) ?? kindError(name, secret, saved)) : undefined);
  const old = isChecked ? saved.find((each) => each.name === name) : undefined;
  const replaces =
    old &&
    (old.value === value
      ? '현재 값과 같습니다.'
      : `이미 있는 이름입니다. ${verb}하면 ${value === '' ? '빈 값으로' : '값이'} 바뀝니다.`);
  // 앱 만들기에서 Enter로 바로 배포하지 않고 값 칸으로 간다.
  const goToValue = (event: KeyboardEvent) => {
    if (event.key !== 'Enter' || event.nativeEvent.isComposing) return;
    if (!(event.target instanceof HTMLInputElement)) return;
    event.preventDefault();
    box.current?.querySelector('textarea')?.focus();
  };

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: 안의 이름 칸에서 누른 Enter만 받는다.
    <div className={css.fields} ref={box} onKeyDown={goToValue}>
      <TextInput
        label="이름"
        containerClassName={css.nameInput}
        width="100%"
        autoComplete="off"
        hasSpellCheck={false}
        autoCapitalize="none"
        isDisabled={isDisabled}
        value={name}
        onChange={(next) => {
          setTyping(true);
          onChange({ name: next.trim(), value });
        }}
        status={statusOf(wrongName, [replaces, publicNote(name, secret)])}
        statusVariant="detached"
      />
      <ValueInput
        label="값"
        isDisabled={isDisabled}
        value={value}
        onChange={(next) => onChange({ name, value: next })}
        error={errors?.value}
      />
    </div>
  );
}
