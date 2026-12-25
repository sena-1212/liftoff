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
import { type ReactNode, useRef, useState } from 'react';
import { ApiError, type AppDetail, type EnvChange, type EnvVar } from '../api';
import { EmptyState } from '../components/EmptyState';
import { Icon } from '../components/Icon';
import css from './Env.module.css';
import {
  checkDrafts,
  type DraftErrors,
  EnvFields,
  filled,
  findClashes,
  focusFirstError,
  isLong,
  newDraft,
  PublicNote,
  toSet,
  useFocusOnError,
  ValueInput,
  ValueText,
} from './EnvFields';
import { EnvNotes } from './EnvNotes';
import { envQuery, explainSave, useSaveEnv } from './envQueries';
import { ENV_ERRORS, isPublicName, kindOf, valueError } from './envText';
import { type MarkUnsaved, useLeaveGuard, useUnsaved } from './leaveGuard';

export interface EnvPanelProps {
  app: AppDetail;
  /** Secrets 탭이면 참, Variables 탭이면 거짓. */
  secret: boolean;
  /** 바꿀 수 없으면 보기만 한다. */
  canEdit: boolean;
  canDeploy: boolean;
  /** 저장한 뒤 서비스 중인 커밋을 새 값으로 배포한다. */
  onDeploy: () => void;
}

/** 앱 화면의 "Secrets" 탭과 "Variables" 탭. */
export function EnvPanel({ app, secret, canEdit, canDeploy, onDeploy }: EnvPanelProps) {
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
  // 종류는 탭과 제목이 말하므로 눈에는 "추가"만 보인다. 목록에서는 저장이나 배포보다 조용하게 둔다.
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
          <Add
            app={app}
            vars={vars}
            secret={secret}
            canDeploy={canDeploy}
            mark={mark}
            onDeploy={onDeploy}
            onClose={close}
          />
        ) : (
          !isEmpty && (
            <div className={css.head}>
              <h2 id="env">{kind.tab}</h2>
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
                canDeploy={canDeploy}
                isChanged={changed.includes(each.name)}
                animatedLayout={animatedLayout}
                mark={mark}
                onDeploy={onDeploy}
                onSaved={() => close([each.name])}
                onDeleted={() => close()}
              />
            ))}
          </ul>
        ) : (
          !isAdding && (
            <div className={css.empty}>
              <h2 id="env">{kind.name}이 없습니다</h2>
              {canEdit && (
                <>
                  <p>{kind.about}</p>
                  {addButton}
                </>
              )}
            </div>
          )
        )}
      </section>
      {dialog}
    </>
  );
}

/** 저장하고, 고른 대로 이어서 배포한다. */
function useSave({ app, onDeploy }: Pick<EnvPanelProps, 'app' | 'onDeploy'>) {
  const save = useSaveEnv(app);
  const toast = useToast();
  const [andDeploy, setAndDeploy] = useState(false);
  return {
    pending: save.isPending ? (andDeploy ? 'deploy' : 'save') : null,
    error: save.error,
    failure: save.error ? explainSave(save.error) : undefined,
    reset: save.reset,
    run: (
      change: EnvChange,
      deploys: boolean,
      onSaved: () => void,
      done = '환경 변수를 저장했습니다.',
      onFailed?: (error: Error) => void,
    ) => {
      if (save.isPending) return;
      setAndDeploy(deploys);
      // 저장하면 줄이 다른 탭으로 옮겨져 사라질 수 있어, 사라진 뒤에도 이어지게 한다.
      save.mutateAsync(change).then(
        () => {
          if (deploys) onDeploy();
          else toast({ body: done });
          onSaved();
          // 보낸 값을 요청의 기록에서 지운다.
          save.reset();
        },
        onFailed ?? (() => {}), // 실패는 failure로도 보인다.
      );
    },
  } as const;
}

interface ActionsProps {
  pending: 'save' | 'deploy' | null;
  canDeploy: boolean;
  isDisabled?: boolean;
  onSave: (deploys: boolean) => void;
  onCancel: () => void;
  children?: ReactNode;
}

function Actions({ pending, canDeploy, isDisabled, onSave, onCancel, children }: ActionsProps) {
  const isOff = isDisabled || pending !== null;
  return (
    <div className={css.actions}>
      {canDeploy && (
        <Button
          label="저장하고 배포"
          variant="primary"
          isLoading={pending === 'deploy'}
          isDisabled={isOff && pending !== 'deploy'}
          onClick={() => onSave(true)}
        />
      )}
      <Button
        label="저장"
        variant={canDeploy ? 'secondary' : 'primary'}
        isLoading={pending === 'save'}
        isDisabled={isOff && pending !== 'save'}
        onClick={() => onSave(false)}
      />
      <Button label="취소" variant="ghost" isDisabled={pending !== null} onClick={onCancel} />
      <p>저장만 하면 다음 배포부터 적용됩니다.</p>
      {children}
    </div>
  );
}

interface AddProps extends Omit<EnvPanelProps, 'canEdit'> {
  vars: EnvVar[];
  mark: MarkUnsaved;
  onClose: (names?: string[]) => void;
}

function Add({ app, vars, secret, canDeploy, mark, onDeploy, onClose }: AddProps) {
  const save = useSave({ app, onDeploy });
  const [drafts, setDrafts] = useState(() => [newDraft({ secret })]);
  const [errors, setErrors] = useState<DraftErrors>({});
  const box = useRef<HTMLDivElement>(null);
  const kind = kindOf(secret);
  useUnsaved(mark, 'add', filled(drafts).length > 0);

  // 서버가 거절한 변수가 있으면 그 칸에, 아니면 버튼 위에 보인다.
  const { failure } = save;
  const at = failure?.name && drafts.find((each) => each.name === failure.name);
  const shown =
    at && failure ? { ...errors, [at.key]: { [failure.field]: failure.message } } : errors;
  useFocusOnError(save.error, () => at && focusFirstError(box.current, drafts, shown));

  const send = (deploys: boolean) => {
    const all = filled(drafts);
    const [first] = drafts;
    const found =
      all.length === 0 && first
        ? { [first.key]: { name: ENV_ERRORS.env_name_required } }
        : checkDrafts(all, vars);
    setErrors(found);
    if (Object.keys(found).length > 0) return focusFirstError(box.current, drafts, found);
    save.run(
      { set: all.map(toSet) },
      deploys,
      () => onClose(all.map(({ name }) => name)),
      `${kind.name} ${all.length}개를 저장했습니다.`,
    );
  };

  return (
    <div className={css.add} ref={box}>
      <div className={css.addBody}>
        <h2 id="env">{kind.name} 추가</h2>
        <p className={css.about}>
          {kind.about}
          {!secret && ' 비밀번호, API 키는 Secrets에 추가해 주세요.'}
        </p>
        <EnvFields
          secret={secret}
          drafts={drafts}
          saved={vars}
          clashes={findClashes(drafts, vars)}
          onChange={(next) => {
            // 고친 줄의 오류만 지운다.
            const kept = drafts.filter((each) => next.includes(each)).map(({ key }) => key);
            setErrors((old) =>
              Object.fromEntries(Object.entries(old).filter(([key]) => kept.includes(+key))),
            );
            setDrafts(next);
            save.reset();
          }}
          errors={shown}
          isDisabled={save.pending !== null}
          hasAutoFocus
        />
        <EnvNotes secret={secret} name={drafts[0]?.name ?? ''} />
      </div>
      <div className={css.bar} data-long={isLong(drafts) || undefined}>
        {failure && !at && (
          <div role="alert">
            <Banner
              status="error"
              title={failure.name ? `${failure.name}: ${failure.message}` : failure.message}
            />
          </div>
        )}
        <Actions
          pending={save.pending}
          canDeploy={canDeploy}
          onSave={send}
          onCancel={() => onClose()}
        />
      </div>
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
  const { app, item, secret: wasSecret, canEdit, canDeploy, isChanged, animatedLayout } = props;
  const { mark, onDeploy, onSaved, onDeleted } = props;
  const { name, value: before = '' } = item;
  const save = useSave({ app, onDeploy });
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
  useFocusOnError(save.error, () => failure?.name && focusValue());
  useUnsaved(mark, name, value !== before || secret !== wasSecret);

  const summary = (
    <span className={css.summary}>
      <span className={css.name}>{name}</span>
      {isUnreadable ? (
        <span className={css.note}>저장된 값을 읽을 수 없습니다</span>
      ) : (
        !wasSecret && <ValueText value={before} />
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
  const send = (deploys: boolean) => {
    const wrong = valueError(name, value);
    setError(wrong);
    if (wrong) return focusValue();
    const set = { name, secret, ...((isHidden || typed !== undefined) && { value }) };
    save.run(
      { set: [set] },
      deploys,
      () => {
        setOpen(false);
        reset();
        onSaved();
      },
      secret === wasSecret ? undefined : 'Secrets로 옮겼습니다.',
      (failed) => {
        // 다른 화면에서 지웠거나 Secret으로 바꿔 이 줄이 사라진다.
        const code = failed instanceof ApiError ? failed.code : undefined;
        const why =
          code === 'env_secret_to_plain'
            ? `${name}: 다른 화면에서 Secret으로 변경했습니다.`
            : code === 'env_value_required' && `${name}: 다른 화면에서 삭제했습니다.`;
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
              isDisabled={save.pending !== null}
              error={error ?? (failure?.name && failure.message)}
            />
            {canEdit && (
              <>
                {isStale && (
                  <p className={css.replace}>
                    다른 화면에서 값이 바뀌었습니다. 저장하면 입력한 값으로 바뀝니다.
                    <span className={css.before}>
                      현재 값 <ValueText value={before} />
                    </span>
                  </p>
                )}
                {isHidden && value === '' && (
                  <p className={css.public}>
                    <Icon name="warning" />
                    비워 두면 빈 값으로 저장됩니다.
                  </p>
                )}
                {isPublicName(name) && <PublicNote isSecret={secret} />}
                {wasSecret && (
                  <p className={css.note}>
                    저장된 값은 볼 수 없습니다. Variable로 변경하려면 삭제 후 다시 추가해 주세요.
                  </p>
                )}
                {!wasSecret && name !== 'PORT' && (
                  <CheckboxInput
                    label="Secret으로 변경"
                    description={
                      secret
                        ? '저장하면 Secrets로 옮겨지고, 값을 다시 보거나 되돌릴 수 없습니다.'
                        : undefined
                    }
                    value={secret}
                    isDisabled={save.pending !== null}
                    onChange={setSecret}
                  />
                )}
                <EnvNotes secret={secret} name={name} isReplacing={wasSecret} />
                {failure && !failure.name && (
                  <div role="alert">
                    <Banner status="error" title={failure.message} />
                  </div>
                )}
                <Actions
                  pending={save.pending}
                  canDeploy={canDeploy}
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
                    isDisabled={save.pending !== null}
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
        description="삭제하면 되돌릴 수 없습니다. 다음 배포부터 적용됩니다."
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
        <Skeleton width={72} height={16} />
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
