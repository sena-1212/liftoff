import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Collapsible } from '@astryxdesign/core/Collapsible';
import { useAnimatedLayout } from '@astryxdesign/core/hooks';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useToast } from '@astryxdesign/core/Toast';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { useQuery } from '@tanstack/react-query';
import { useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from 'react';
import { ApiError, type AppDetail, type EnvChange, type EnvVar, isOutcomeUnknown } from '../api';
import { EmptyState } from '../components/EmptyState';
import { IconAction } from '../components/IconAction';
import { DeleteButton } from './DeleteButton';
import css from './Env.module.css';
import {
  checkInput,
  EMPTY_INPUT,
  EnvFields,
  EnvName,
  type InputErrors,
  isBlank,
  ValueInput,
  ValueText,
} from './EnvFields';
import { envQuery, explainSave, isApplied, useSaveEnv } from './envQueries';
import { kindOf, publicNote, valueError } from './envText';
import { KindTip } from './KindTip';
import { type MarkUnsaved, useLeaveGuard, useUnsaved } from './leaveGuard';

export interface EnvPanelProps {
  app: AppDetail;
  /** Secrets 탭이면 참, Variables 탭이면 거짓. */
  secret: boolean;
  /** 바꿀 수 없으면 보기만 한다. */
  canEdit: boolean;
  /** 저장하거나 삭제했다. */
  onChanged: () => void;
}

/** 앱 화면의 "Secrets" 탭과 "Variables" 탭. */
export function EnvPanel({ app, secret, canEdit, onChanged }: EnvPanelProps) {
  const env = useQuery(envQuery(app));
  const [adding, setAdding] = useState(false);
  const [changed, setChanged] = useState<string[]>([]);
  const card = useRef<HTMLElement>(null);
  const { mark, dialog } = useLeaveGuard();
  const animatedLayout = useAnimatedLayout({ containerRef: card });
  const vars = env.data;
  const mine = vars?.filter((each) => each.secret === secret) ?? [];
  const kind = kindOf(secret);
  const retry = (
    <Button label="다시 시도" size="sm" isLoading={env.isFetching} onClick={() => env.refetch()} />
  );

  if (!vars) {
    return env.errorUpdatedAt > 0 ? (
      <div role="alert">
        <EmptyState title="환경 변수를 불러오지 못했습니다" action={retry} />
      </div>
    ) : (
      <LoadingCard />
    );
  }

  const settle: Settle = (box, { name, isCancel } = {}) => {
    setChanged(name === undefined ? [] : [name]);
    if (!isCancel) onChanged();
    // 누른 버튼이 사라지면 초점을 목록으로 옮긴다. 그사이 다른 칸으로 옮겨 갔으면 그대로 둔다.
    const active = document.activeElement;
    if (!active || active === document.body || box?.contains(active)) {
      card.current?.focus({ preventScroll: true });
    }
  };
  const isEmpty = mine.length === 0;
  const isAdding = adding && canEdit;
  const addButton = canEdit && (
    <IconAction action="add" target={kind.name} onClick={() => setAdding(true)} />
  );

  return (
    <>
      {env.isRefetchError && (
        <div role="alert">
          <Banner
            status="warning"
            title="환경 변수를 새로 불러오지 못했습니다"
            description="이전에 불러온 내용입니다."
            endContent={retry}
          />
        </div>
      )}
      <section
        className={css.card}
        aria-labelledby="env"
        data-editable={canEdit || undefined}
        ref={card}
        tabIndex={-1}
      >
        {isAdding ? (
          <Add
            app={app}
            vars={vars}
            secret={secret}
            mark={mark}
            onSettled={(...args) => {
              setAdding(false);
              settle(...args);
            }}
          />
        ) : (
          <div className={css.head}>
            {!isEmpty && (
              <>
                <VisuallyHidden as="h2" id="env">
                  {kind.tab}
                </VisuallyHidden>
                <div className={css.columns} aria-hidden="true">
                  <span>이름</span>
                  {!secret && <span>값</span>}
                </div>
              </>
            )}
            {addButton}
          </div>
        )}
        {!isEmpty ? (
          <ul className={css.list}>
            {mine.map((each) => (
              <Row
                key={each.name}
                app={app}
                item={each}
                secret={secret}
                canEdit={canEdit}
                isChanged={changed.includes(each.name)}
                animatedLayout={animatedLayout}
                mark={mark}
                onSettled={settle}
                onGone={() => card.current?.focus({ preventScroll: true })}
              />
            ))}
          </ul>
        ) : (
          !isAdding && (
            <div className={css.empty}>
              <div className={css.title}>
                <h2 id="env">{kind.name}이 없습니다</h2>
                <KindTip secret={secret} />
              </div>
            </div>
          )
        )}
      </section>
      {dialog}
    </>
  );
}

/** 칸에서 하던 일이 끝났다. `name`은 방금 저장한 변수다. */
type Settle = (box: HTMLElement | null, how?: { name?: string; isCancel?: boolean }) => void;

function useSave(app: AppDetail) {
  const save = useSaveEnv(app);
  const toast = useToast();
  return {
    isPending: save.isPending,
    error: save.error,
    failure: save.error ? explainSave(save.error) : undefined,
    reset: save.reset,
    run: (
      change: EnvChange,
      onSaved: () => void,
      done: string,
      onFailed?: (error: Error) => void,
    ) => {
      if (save.isPending) return;
      // 다른 화면에서 지웠으면 줄이 사라질 수 있어, 사라진 뒤에도 이어지게 한다.
      save.mutateAsync(change).then(
        () => {
          toast({ body: done });
          onSaved();
          // 보낸 값을 요청의 기록에서 지운다.
          save.reset();
        },
        onFailed ?? (() => {}), // 실패는 failure로도 보인다.
      );
    },
  };
}

/** 칸에 보이지 않는 실패의 이유. */
function Failure({ error }: { error: Error }) {
  const { name, message } = explainSave(error);
  return (
    !name && (
      <div role="alert">
        <Banner status={isOutcomeUnknown(error) ? 'warning' : 'error'} title={message} />
      </div>
    )
  );
}

interface ActionsProps {
  isSaving: boolean;
  isDisabled?: boolean;
  onSave: () => void;
  onCancel: () => void;
}

function Actions({ isSaving, isDisabled, onSave, onCancel }: ActionsProps) {
  return (
    <div className={css.actions}>
      <Button
        label="저장"
        variant="primary"
        isLoading={isSaving}
        isDisabled={isDisabled}
        onClick={onSave}
      />
      <Button label="취소" variant="ghost" isDisabled={isSaving} onClick={onCancel} />
    </div>
  );
}

interface AddProps extends Omit<EnvPanelProps, 'canEdit' | 'onChanged'> {
  vars: EnvVar[];
  mark: MarkUnsaved;
  onSettled: Settle;
}

function Add({ app, vars, secret, mark, onSettled }: AddProps) {
  const save = useSave(app);
  const [input, setInput] = useState(EMPTY_INPUT);
  const [errors, setErrors] = useState<InputErrors>();
  const box = useRef<HTMLDivElement>(null);
  // 변수 이름과 겹치지 않는 열쇠를 쓴다.
  useUnsaved(mark, '+', !isBlank(input));

  const send = () => {
    const wrong = checkInput(input, secret, vars);
    setErrors(wrong);
    if (wrong) return;
    save.run(
      { set: [{ ...input, secret }] },
      () => onSettled(box.current, { name: input.name }),
      `${input.name} 환경 변수를 저장했습니다.`,
      (failed) => {
        const { name, field, message } = explainSave(failed);
        if (name) setErrors({ [field]: message });
      },
    );
  };

  return (
    <div className={css.add} ref={box}>
      <div className={css.title}>
        <h2 id="env">{kindOf(secret).name} 추가</h2>
        <KindTip secret={secret} />
      </div>
      <EnvFields
        secret={secret}
        input={input}
        onChange={(next) => {
          setInput(next);
          setErrors(undefined);
          save.reset();
        }}
        errors={errors}
        saved={vars}
        isDisabled={save.isPending}
      />
      {save.error && !isApplied(vars, { set: [{ ...input, secret }] }) && (
        <Failure error={save.error} />
      )}
      <Actions
        isSaving={save.isPending}
        onSave={send}
        onCancel={() => onSettled(box.current, { isCancel: true })}
      />
    </div>
  );
}

interface RowProps extends Omit<EnvPanelProps, 'onChanged'> {
  item: EnvVar;
  /** 방금 저장했다. */
  isChanged: boolean;
  animatedLayout: ReturnType<typeof useAnimatedLayout>;
  mark: MarkUnsaved;
  onSettled: Settle;
  /** 초점이 있던 줄이 사라진다. */
  onGone: () => void;
}

function Row(props: RowProps) {
  const { app, item, secret, canEdit, isChanged, animatedLayout } = props;
  const { mark, onSettled, onGone } = props;
  const { name, value: before = '' } = item;
  const save = useSave(app);
  const remove = useSaveEnv(app);
  const toast = useToast();
  const [isOpen, setOpen] = useState(false);
  // 처음 펼칠 때 만들고, 접어도 남겨 접히는 움직임을 잇는다.
  const [hasFields, setFields] = useState(false);
  if (isOpen && !hasFields) setFields(true);
  const [typed, setTyped] = useState<string>();
  const [error, setError] = useState<string>();
  // 바꿀 수 없게 되면 적던 것이 저장된 값처럼 보이지 않게 서버의 값을 보인다.
  const value = canEdit ? (typed ?? before) : before;
  // 지금 값을 알 수 없으면, 비워 둔 것도 빈 값으로 바꾸는 것으로 본다.
  const isHidden = item.value === undefined;
  const isUnreadable = isHidden && !secret;
  const isDirty = isHidden || value !== before;
  /** 고치기 시작할 때의 값. */
  const [base, setBase] = useState<string>();
  const isStale = typed !== undefined && !isHidden && base !== before && typed !== before;
  const box = useRef<HTMLLIElement>(null);
  const edit = useRef<HTMLDivElement>(null);
  const focusValue = () => edit.current?.querySelector('textarea')?.focus();
  const { failure } = save;
  // 보내는 동안 막아 둔 칸이 풀린 뒤에 옮긴다.
  const onError = useEffectEvent(() => failure?.name && focusValue());
  useEffect(() => {
    if (save.error) onError();
  }, [save.error]);
  useUnsaved(mark, name, value !== before);
  // 삭제의 결과를 몰랐다가 뒤늦게 사라질 때도 키보드로 이어 갈 수 있게 한다.
  const leave = useEffectEvent((row: HTMLElement) => {
    if (row.contains(document.activeElement)) onGone();
  });
  useLayoutEffect(() => {
    const row = box.current;
    return () => {
      if (row) leave(row);
    };
  }, []);

  const summary = (
    <span className={css.summary}>
      <EnvName name={name} secret={secret} />
      {isUnreadable ? (
        <span className={css.note}>저장된 값을 읽을 수 없습니다</span>
      ) : (
        // 펼치면 값 칸에 있다.
        !secret && (
          <span className={css.saved} aria-hidden={isOpen || undefined}>
            <ValueText value={before} />
          </span>
        )
      )}
    </span>
  );
  const row = { className: css.row, 'data-changed': isChanged || undefined };
  // 볼 수 있는 값이 더 없으면 펼치지 않는다.
  if (!canEdit && isHidden) {
    return (
      <li {...row}>
        <div className={css.plain}>{summary}</div>
      </li>
    );
  }

  const reset = () => {
    setTyped(undefined);
    setError(undefined);
    save.reset();
  };
  const send = () => {
    const wrong = valueError(name, value);
    setError(wrong);
    if (wrong) return focusValue();
    save.run(
      { set: [{ name, value, secret }] },
      () => {
        setOpen(false);
        reset();
        onSettled(box.current, { name });
      },
      `${name} 환경 변수를 저장했습니다.`,
      (failed) => {
        // 다른 화면에서 지우고 Secrets에 넣어 이 줄이 사라진다.
        if (failed instanceof ApiError && failed.code === 'env_secret_to_plain') {
          toast({
            type: 'error',
            isAutoHide: true,
            body: `다른 화면에서 ${name} 환경 변수를 Secrets에 추가했습니다.`,
          });
        }
      },
    );
  };
  const deleteIt = () =>
    remove.mutateAsync({ unset: [name] }).then(
      () => {
        toast({ body: `${name} 환경 변수를 삭제했습니다.` });
        onSettled(box.current);
      },
      (failed: Error) => {
        toast({
          type: 'error',
          isAutoHide: true,
          body: explainSave(failed, 'delete').message,
        });
      },
    );

  return (
    <li {...row} ref={box}>
      <Collapsible
        trigger={summary}
        isOpen={isOpen}
        onOpenChange={setOpen}
        animatedLayout={animatedLayout}
      >
        {hasFields && (
          <div className={css.edit} ref={edit}>
            <ValueInput
              label={isHidden ? '새 값' : '값'}
              value={value}
              onChange={(next) => {
                if (typed === undefined) setBase(before);
                setTyped(next);
                setError(undefined);
                save.reset();
              }}
              isReadOnly={!canEdit}
              isDisabled={save.isPending}
              error={canEdit ? (error ?? (failure?.name && failure.message)) : undefined}
              notes={[
                isStale
                  ? '다른 화면에서 값이 바뀌었습니다. 저장하면 입력한 값으로 바뀝니다.'
                  : undefined,
                publicNote(name, secret),
              ]}
            />
            {canEdit && (
              <>
                {isHidden && <p className={css.note}>비워 두면 빈 값으로 저장됩니다.</p>}
                {/* 뒤늦게 저장된 것이 보이면 더 알릴 것이 없다. */}
                {save.error && isDirty && <Failure error={save.error} />}
                <Actions
                  isSaving={save.isPending}
                  isDisabled={!isDirty}
                  onSave={send}
                  onCancel={() => {
                    setOpen(false);
                    reset();
                  }}
                />
              </>
            )}
          </div>
        )}
      </Collapsible>
      {canEdit && (
        <DeleteButton
          name={name}
          description="삭제하면 되돌릴 수 없습니다."
          isDisabled={save.isPending}
          isDeleting={remove.isPending}
          onDelete={deleteIt}
        />
      )}
    </li>
  );
}

function LoadingCard() {
  return (
    <div className={`${css.card} ${css.loading}`}>
      <VisuallyHidden as="p" role="status">
        불러오는 중
      </VisuallyHidden>
      <div className={css.head}>
        <Skeleton width={48} height={14} />
      </div>
      <ul className={css.list}>
        {[0, 1, 2].map((i) => (
          <li key={i} className={css.row}>
            <div className={css.plain}>
              <span className={css.summary}>
                <Skeleton width={140} height={14} index={i} />
                <Skeleton width={180} height={14} index={i} />
              </span>
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}
