import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { CheckboxInput } from '@astryxdesign/core/CheckboxInput';
import { Collapsible } from '@astryxdesign/core/Collapsible';
import { useAnimatedLayout } from '@astryxdesign/core/hooks';
import { Skeleton } from '@astryxdesign/core/Skeleton';
import { useToast } from '@astryxdesign/core/Toast';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { useQuery } from '@tanstack/react-query';
import { type ReactNode, useEffect, useEffectEvent, useRef, useState } from 'react';
import { ApiError, type AppDetail, type EnvChange, type EnvVar } from '../api';
import { EmptyState } from '../components/EmptyState';
import css from './Env.module.css';
import {
  checkInput,
  EMPTY_INPUT,
  EnvFields,
  type InputErrors,
  isBlank,
  ValueInput,
  ValueText,
} from './EnvFields';
import { EnvNotes } from './EnvNotes';
import { envQuery, explainSave, useSaveEnv } from './envQueries';
import { kindOf, publicNote, valueError } from './envText';
import { KindTip } from './KindTip';
import { type MarkUnsaved, useLeaveGuard, useUnsaved } from './leaveGuard';

export interface EnvPanelProps {
  app: AppDetail;
  /** Secrets 탭이면 참, Variables 탭이면 거짓. */
  secret: boolean;
  /** 바꿀 수 없으면 보기만 한다. */
  canEdit: boolean;
}

/** 앱 화면의 "Secrets" 탭과 "Variables" 탭. */
export function EnvPanel({ app, secret, canEdit }: EnvPanelProps) {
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

  const close = (names: string[] = []) => {
    setAdding(false);
    setChanged(names);
    // 누른 버튼이 사라지므로 초점을 목록으로 옮긴다.
    card.current?.focus({ preventScroll: true });
  };
  const isEmpty = mine.length === 0;
  const isAdding = adding && canEdit;
  // 종류는 탭이 말하므로 눈에는 "추가"만 보인다. 목록에서는 저장이나 배포보다 조용하게 둔다.
  const addButton = (
    <Button
      label={`${kind.name} 추가`}
      variant={isEmpty ? 'primary' : 'secondary'}
      size={isEmpty ? 'md' : 'sm'}
      onClick={() => setAdding(true)}
    >
      추가
    </Button>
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
      <section className={css.card} aria-labelledby="env" ref={card} tabIndex={-1}>
        {isAdding ? (
          <Add app={app} vars={vars} secret={secret} mark={mark} onClose={close} />
        ) : (
          !isEmpty && (
            <div className={css.head}>
              <VisuallyHidden as="h2" id="env">
                {kind.tab}
              </VisuallyHidden>
              <div className={css.columns} aria-hidden="true">
                <span>이름</span>
                {!secret && <span>값</span>}
              </div>
              {canEdit && addButton}
            </div>
          )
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
                onSaved={() => close([each.name])}
                onDeleted={() => close()}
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
              {canEdit && addButton}
            </div>
          )
        )}
      </section>
      {dialog}
    </>
  );
}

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
      // 저장하면 줄이 다른 탭으로 옮겨져 사라질 수 있어, 사라진 뒤에도 이어지게 한다.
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

interface ActionsProps {
  isSaving: boolean;
  isDisabled?: boolean;
  onSave: () => void;
  onCancel: () => void;
  children?: ReactNode;
}

function Actions({ isSaving, isDisabled, onSave, onCancel, children }: ActionsProps) {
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
      {children}
    </div>
  );
}

interface AddProps extends Omit<EnvPanelProps, 'canEdit'> {
  vars: EnvVar[];
  mark: MarkUnsaved;
  onClose: (names?: string[]) => void;
}

function Add({ app, vars, secret, mark, onClose }: AddProps) {
  const save = useSave(app);
  const [input, setInput] = useState(EMPTY_INPUT);
  const [errors, setErrors] = useState<InputErrors>();
  const { failure } = save;
  useUnsaved(mark, 'add', !isBlank(input));

  const send = () => {
    const wrong = checkInput(input, secret, vars);
    setErrors(wrong);
    if (wrong) return;
    save.run(
      { set: [{ ...input, secret }] },
      () => onClose([input.name]),
      `${input.name} 환경 변수를 저장했습니다.`,
      (failed) => {
        const { name, field, message } = explainSave(failed);
        if (name) setErrors({ [field]: message });
      },
    );
  };

  return (
    <div className={css.add}>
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
        verb="저장"
        isDisabled={save.isPending}
      />
      <EnvNotes secret={secret} name={input.name} />
      {failure && !failure.name && (
        <div role="alert">
          <Banner status="error" title={failure.message} />
        </div>
      )}
      <Actions isSaving={save.isPending} onSave={send} onCancel={() => onClose()} />
    </div>
  );
}

interface RowProps extends EnvPanelProps {
  item: EnvVar;
  /** 방금 저장했다. */
  isChanged: boolean;
  animatedLayout: ReturnType<typeof useAnimatedLayout>;
  mark: MarkUnsaved;
  onSaved: () => void;
  onDeleted: () => void;
}

function Row(props: RowProps) {
  const { app, item, secret: wasSecret, canEdit, isChanged, animatedLayout } = props;
  const { mark, onSaved, onDeleted } = props;
  const { name, value: before = '' } = item;
  const save = useSave(app);
  const remove = useSaveEnv(app);
  const toast = useToast();
  const [isOpen, setOpen] = useState(false);
  // 처음 펼칠 때 만들고, 접어도 남겨 접히는 움직임을 잇는다.
  const [hasFields, setFields] = useState(false);
  if (isOpen && !hasFields) setFields(true);
  const [isDeleting, setDeleting] = useState(false);
  const [typed, setTyped] = useState<string>();
  const [secret, setSecret] = useState(wasSecret);
  const [error, setError] = useState<string>();
  const value = typed ?? before;
  // 지금 값을 알 수 없으면, 비워 둔 것도 빈 값으로 바꾸는 것으로 본다.
  const isHidden = item.value === undefined;
  const isUnreadable = isHidden && !wasSecret;
  const isDirty = isHidden || secret || value !== before;
  /** 고치기 시작할 때의 값. */
  const [base, setBase] = useState<string>();
  const isStale = typed !== undefined && !isHidden && base !== before && typed !== before;
  const edit = useRef<HTMLDivElement>(null);
  const focusValue = () => edit.current?.querySelector('textarea')?.focus();
  const { failure } = save;
  // 보내는 동안 막아 둔 칸이 풀린 뒤에 옮긴다.
  const onError = useEffectEvent(() => failure?.name && focusValue());
  useEffect(() => {
    if (save.error) onError();
  }, [save.error]);
  useUnsaved(mark, name, value !== before || secret !== wasSecret);

  const summary = (
    <span className={css.summary}>
      <span className={css.name}>{name}</span>
      {isUnreadable ? (
        <span className={css.note}>저장된 값을 읽을 수 없습니다</span>
      ) : (
        // 펼치면 값 칸에 있다.
        !wasSecret && (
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
    setSecret(wasSecret);
    setError(undefined);
    save.reset();
  };
  const send = () => {
    const wrong = valueError(name, value);
    setError(wrong);
    if (wrong) return focusValue();
    const set = { name, secret, ...((isHidden || typed !== undefined) && { value }) };
    save.run(
      { set: [set] },
      () => {
        setOpen(false);
        reset();
        onSaved();
      },
      secret === wasSecret
        ? `${name} 환경 변수를 저장했습니다.`
        : `${name} 환경 변수를 Secret으로 변경했습니다.`,
      (failed) => {
        // 다른 화면에서 지웠거나 Secret으로 바꿔 이 줄이 사라진다.
        const code = failed instanceof ApiError ? failed.code : undefined;
        const why =
          code === 'env_secret_to_plain'
            ? `다른 화면에서 ${name} 환경 변수를 Secret으로 변경했습니다.`
            : code === 'env_value_required' && `다른 화면에서 ${name} 환경 변수를 삭제했습니다.`;
        if (why) toast({ type: 'error', isAutoHide: true, body: why });
      },
    );
  };
  const confirmDelete = () =>
    remove.mutateAsync({ unset: [name] }).then(
      () => {
        setDeleting(false);
        toast({ body: `${name} 환경 변수를 삭제했습니다.` });
        onDeleted();
      },
      (failed: Error) => {
        setDeleting(false);
        toast({
          type: 'error',
          isAutoHide: true,
          body: explainSave(failed).message.replace('저장하지', '삭제하지'),
        });
      },
    );

  return (
    <li {...row}>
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
              error={error ?? (failure?.name && failure.message)}
              notes={[
                isStale
                  ? '다른 화면에서 값이 바뀌었습니다. 저장하면 입력한 값으로 바뀝니다.'
                  : undefined,
                publicNote(name, secret),
              ]}
            />
            {canEdit && (
              <>
                {isHidden && (
                  <p className={css.note}>
                    {wasSecret && '저장된 값은 볼 수 없습니다. '}비워 두면 빈 값으로 저장됩니다.
                  </p>
                )}
                {!wasSecret && name !== 'PORT' && (
                  <div>
                    <CheckboxInput
                      label="Secret으로 변경"
                      value={secret}
                      isDisabled={save.isPending}
                      onChange={setSecret}
                    />
                    {/* 고를 때 아래가 밀리지 않게 자리를 둔다. */}
                    <p role="status" className={css.warning}>
                      <span aria-hidden={!secret}>
                        저장하면 값을 다시 보거나 되돌릴 수 없습니다.
                      </span>
                    </p>
                  </div>
                )}
                <EnvNotes secret={secret} name={name} isReplacing={wasSecret} />
                {failure && !failure.name && (
                  <div role="alert">
                    <Banner status="error" title={failure.message} />
                  </div>
                )}
                <Actions
                  isSaving={save.isPending}
                  isDisabled={!isDirty}
                  onSave={send}
                  onCancel={() => {
                    setOpen(false);
                    reset();
                  }}
                >
                  <Button
                    label="삭제"
                    variant="ghost"
                    className={css.delete}
                    isDisabled={save.isPending}
                    onClick={() => setDeleting(true)}
                  />
                </Actions>
              </>
            )}
          </div>
        )}
      </Collapsible>
      <AlertDialog
        isOpen={isDeleting}
        onOpenChange={setDeleting}
        title={`${name} 환경 변수를 삭제할까요?`}
        description="삭제하면 되돌릴 수 없습니다."
        cancelLabel="취소"
        actionLabel="삭제"
        actionVariant="destructive"
        isActionLoading={remove.isPending}
        onAction={confirmDelete}
      />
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
