import { Button } from '@astryxdesign/core/Button';
import { IconButton } from '@astryxdesign/core/IconButton';
import { TextArea } from '@astryxdesign/core/TextArea';
import { TextInput } from '@astryxdesign/core/TextInput';
import { type ClipboardEvent, useEffect, useEffectEvent, useRef, useState } from 'react';
import type { EnvSet, EnvVar } from '../api';
import { Icon } from '../components/Icon';
import css from './Env.module.css';
import {
  ENV_ERRORS,
  ENV_MAX_BYTES,
  type EnvRejected,
  edgeWarning,
  isPublicName,
  kindOf,
  nameError,
  parseEnv,
  sizeOf,
  valueError,
} from './envText';

/** 새로 넣는 변수 한 줄. */
export interface EnvDraft {
  key: number;
  name: string;
  value: string;
  secret: boolean;
}

let nextKey = 1;
export const newDraft = (from: Partial<EnvDraft> & Pick<EnvDraft, 'secret'>): EnvDraft => ({
  name: '',
  value: '',
  ...from,
  key: nextKey++,
});

/** 아무것도 적지 않은 줄은 없는 것으로 본다. */
export const filled = (drafts: EnvDraft[]): EnvDraft[] =>
  drafts.filter(({ name, value }) => name !== '' || value !== '');

export const toSet = (draft: EnvDraft): EnvSet => ({
  name: draft.name,
  value: draft.value,
  secret: draft.secret,
});

export type DraftErrors = Record<number, { name?: string; value?: string }>;

/** 이만큼 길면 저장 버튼을 화면 아래에 붙여 둔다. */
export const isLong = (drafts: EnvDraft[]): boolean => drafts.length > 6;

/** 저장하기 전에 모든 줄을 한 번에 검사한다. */
export function checkDrafts(drafts: EnvDraft[], saved: EnvVar[] = []): DraftErrors {
  const errors = findClashes(drafts, saved);
  let size = 0;
  for (const { key, name, value } of filled(drafts)) {
    const wrong = { name: nameError(name) ?? errors[key]?.name, value: valueError(name, value) };
    size += sizeOf(name, value);
    if (size > ENV_MAX_BYTES) wrong.value ??= ENV_ERRORS.env_too_large;
    if (wrong.name || wrong.value) errors[key] = wrong;
  }
  return errors;
}

/** 이 종류로 넣을 수 없는 이름을 찾는다. 같은 종류로 저장된 이름은 새 값으로 바꾸므로 괜찮다. */
export function findClashes(drafts: EnvDraft[], saved: EnvVar[] = []): DraftErrors {
  const errors: DraftErrors = {};
  const seen = new Map<string, boolean>();
  for (const { key, name, secret } of drafts) {
    if (!name) continue;
    const { tab } = kindOf(!secret);
    const above = seen.get(name);
    const wrong = saved.some((each) => each.name === name && each.secret !== secret)
      ? `${tab}에 이미 있는 이름입니다.`
      : name === 'PORT' && secret
        ? ENV_ERRORS.secret_env_port
        : above === secret
          ? ENV_ERRORS.env_name_repeated
          : above !== undefined && `${tab}에 같은 이름이 있습니다.`;
    if (wrong) errors[key] = { name: wrong };
    seen.set(name, secret);
  }
  return errors;
}

/** 처음 틀린 칸으로 옮긴다. */
export function focusFirstError(
  root: HTMLElement | null,
  drafts: EnvDraft[],
  errors: DraftErrors,
): void {
  const first = drafts.find(({ key }) => errors[key]);
  if (!first) return;
  const field = errors[first.key]?.name ? 'input' : 'textarea';
  root?.querySelector<HTMLElement>(`[data-draft="${first.key}"] ${field}`)?.focus();
}

/** 서버가 거절하면 그 칸으로 옮긴다. 보내는 동안 막아 둔 칸이 풀린 뒤에 부른다. */
export function useFocusOnError(error: Error | null, focus: () => void): void {
  const onError = useEffectEvent(focus);
  useEffect(() => {
    if (error) onError();
  }, [error]);
}

interface ValueInputProps {
  label: string;
  isLabelHidden?: boolean;
  value: string;
  onChange: (value: string) => void;
  error?: string;
  isDisabled?: boolean;
  isReadOnly?: boolean;
  placeholder?: string;
  hasAutoFocus?: boolean;
}

/** 줄 수에 맞춰 늘어나는 값 칸. */
export function ValueInput({ value, error, ...rest }: ValueInputProps) {
  const warning = rest.isReadOnly ? undefined : edgeWarning(value);
  const rows = Math.min(8, value.split('\n').length);
  return (
    <TextArea
      {...rest}
      containerClassName={css.value}
      width="100%"
      rows={rows}
      hasSpellCheck={false}
      autoCapitalize="none"
      autoComplete="off"
      value={value}
      status={
        error
          ? { type: 'error', message: error }
          : warning
            ? { type: 'warning', message: warning }
            : undefined
      }
      statusVariant="detached"
    />
  );
}

export function PublicNote({ isSecret }: { isSecret: boolean }) {
  return (
    <p className={css.public}>
      <Icon name="warning" />
      브라우저에 공개되어 누구나 볼 수 있는 값입니다.
      {isSecret && ' 보통 Variables에 추가합니다.'}
    </p>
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

/** 저장하면 이미 있는 변수의 값이 바뀐다는 것. */
function ReplaceNote({ saved, value }: { saved: EnvVar; value: string }) {
  if (saved.value === value) return <p className={css.replace}>현재 값과 같습니다.</p>;
  return (
    <p className={css.replace}>
      이미 있는 이름입니다. 저장하면 {value === '' ? '빈 값으로' : '값이'} 바뀝니다.
      {saved.value !== undefined && (
        <span className={css.before}>
          현재 값 <ValueText value={saved.value} />
        </span>
      )}
    </p>
  );
}

interface EnvFieldsProps {
  /** 새 줄의 종류. */
  secret: boolean;
  drafts: EnvDraft[];
  onChange: (drafts: EnvDraft[]) => void;
  errors: DraftErrors;
  /** 저장하지 않아도 바로 알릴 오류. */
  clashes: DraftErrors;
  /** 이미 저장된 변수. */
  saved?: EnvVar[];
  isDisabled?: boolean;
  hasAutoFocus?: boolean;
  /** 마지막 줄도 뺄 수 있다. */
  canBeEmpty?: boolean;
}

interface Pasted {
  count: number;
  rejected: EnvRejected[];
}

/** 이름과 값을 한 줄씩 적는 칸. 이름 칸에 `.env` 내용을 붙여 넣으면 줄마다 나눠 넣는다. */
export function EnvFields(props: EnvFieldsProps) {
  const { secret, drafts, onChange, errors, clashes, saved = [] } = props;
  const { isDisabled, hasAutoFocus, canBeEmpty } = props;
  const box = useRef<HTMLDivElement>(null);
  const added = useRef(hasAutoFocus ? drafts[0]?.key : undefined);
  const [pasted, setPasted] = useState<Pasted>();
  // 이름을 적는 동안에는 겹친다고 알리지 않는다. `PORT_NAME`을 적다가 `PORT`에서 걸리지 않게 한다.
  const [typing, setTyping] = useState<number>();
  useEffect(() => {
    if (added.current === undefined) return;
    box.current?.querySelector<HTMLElement>(`[data-draft="${added.current}"] input`)?.focus();
    added.current = undefined;
  });
  const edit = (key: number, change: Partial<EnvDraft>) =>
    onChange(drafts.map((each) => (each.key === key ? { ...each, ...change } : each)));
  const add = () => {
    const draft = newDraft({ secret });
    added.current = draft.key;
    onChange([...drafts, draft]);
  };
  const remove = (keys: number[]) => {
    const at = drafts.findIndex((each) => keys.includes(each.key));
    const rest = drafts.filter((each) => !keys.includes(each.key));
    const next = rest.length > 0 || canBeEmpty ? rest : [newDraft({ secret })];
    added.current = next[Math.min(at, next.length - 1)]?.key;
    onChange(next);
  };
  const paste = (event: ClipboardEvent, draft: EnvDraft) => {
    const input = event.target;
    if (!(input instanceof HTMLInputElement)) return;
    const text = event.clipboardData.getData('text');
    if (!/[=\r\n]/.test(text.trim())) return;
    event.preventDefault();
    const { entries, rejected } = parseEnv(text);
    setPasted({ count: entries.length, rejected });
    setTyping(undefined);
    if (entries.length === 0) return;
    const names = new Set(entries.map(({ name }) => name));
    const isAllSelected = input.selectionStart === 0 && input.selectionEnd === input.value.length;
    const fresh = entries.map(({ name, value }) => newDraft({ name, value, secret }));
    added.current = fresh[0]?.key;
    onChange(
      drafts.flatMap((each) => {
        // 이미 적은 줄은 남기고, 같은 이름만 방금 붙여 넣은 값으로 바꾼다.
        const isKept = !names.has(each.name);
        if (each.key !== draft.key) return isKept ? [each] : [];
        return isKept && !(each.value === '' && isAllSelected) ? [each, ...fresh] : fresh;
      }),
    );
  };
  const isBlank = !canBeEmpty && drafts.length === 1 && filled(drafts).length === 0;
  const blocked = drafts.filter(({ key }) => clashes[key] && key !== typing);

  return (
    <div className={css.fields} ref={box}>
      {pasted && <PasteResult {...pasted} />}
      {blocked.length > 1 && (
        <p className={css.blocked}>
          저장할 수 없는 이름이 {blocked.length}개 있습니다.
          <Button
            label={`${blocked.length}개 제외`}
            size="sm"
            isDisabled={isDisabled}
            onClick={() => remove(blocked.map(({ key }) => key))}
          />
        </p>
      )}
      {drafts.map((draft, i) => {
        const { key, name, value } = draft;
        const wrong = { ...(key !== typing && clashes[key]), ...errors[key] };
        const old = saved.find((each) => each.name === name && each.secret === secret);
        return (
          // biome-ignore lint/a11y/useSemanticElements: fieldset은 격자로 놓이지 않는 브라우저가 있다.
          <div
            key={key}
            className={css.draft}
            data-draft={key}
            data-first={i === 0 || undefined}
            role="group"
            aria-label={name || `${i + 1}번째 줄`}
            onPaste={(event) => paste(event, draft)}
            onBlur={() => setTyping(undefined)}
          >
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
                setTyping(key);
                edit(key, { name: next.trim() });
              }}
              status={wrong.name ? { type: 'error', message: wrong.name } : undefined}
              statusVariant="detached"
            />
            <ValueInput
              label="값"
              isDisabled={isDisabled}
              value={value}
              onChange={(next) => edit(key, { value: next })}
              error={wrong.value}
            />
            <div className={css.remove}>
              {!isBlank && (
                <IconButton
                  label={`${name || `${i + 1}번째 줄`} 제외`}
                  variant="ghost"
                  icon={<Icon name="close" />}
                  isDisabled={isDisabled}
                  onClick={() => remove([key])}
                />
              )}
            </div>
            {old && key !== typing && !wrong.name && <ReplaceNote saved={old} value={value} />}
            {isPublicName(name) && !wrong.name && <PublicNote isSecret={secret} />}
          </div>
        );
      })}
      <div className={css.more}>
        <IconButton
          label="입력 칸 추가"
          tooltip="입력 칸 추가"
          size="sm"
          icon={<Icon name="plus" />}
          isDisabled={isDisabled}
          onClick={add}
        />
        <p className={css.about}>이름 칸에 .env를 붙여 넣으면 한 번에 추가됩니다.</p>
      </div>
    </div>
  );
}

const SHOWN_REJECTED = 5;

/** 붙여 넣은 결과. 넣지 못한 줄은 몇 번째 줄이 왜 빠졌는지 보인다. */
function PasteResult({ count, rejected }: Pasted) {
  const [isAll, setAll] = useState(false);
  const shown = isAll ? rejected : rejected.slice(0, SHOWN_REJECTED);
  return (
    <div className={css.pasted} role="status">
      <p>
        {count > 0 ? `${count}개를 불러왔습니다.` : '추가할 환경 변수가 없습니다.'}
        {rejected.length > 0 && ` ${rejected.length}줄은 제외했습니다.`}
      </p>
      {shown.length > 0 && (
        <ul>
          {shown.map(({ line, text, why }) => (
            <li key={line}>
              <span>{line}번째 줄</span>
              <code>{text}</code>
              <span>{why}</span>
            </li>
          ))}
        </ul>
      )}
      {shown.length < rejected.length && (
        <div>
          <Button label="모두 보기" size="sm" onClick={() => setAll(true)} />
        </div>
      )}
    </div>
  );
}
