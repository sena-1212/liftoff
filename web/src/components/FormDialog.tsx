import { Button } from '@astryxdesign/core/Button';
import { Dialog, DialogHeader } from '@astryxdesign/core/Dialog';
import type { FormEvent, ReactNode, Ref } from 'react';
import css from './FormDialog.module.css';

interface FormDialogProps {
  title: string;
  isOpen: boolean;
  onOpenChange: (isOpen: boolean) => void;
  submitLabel: string;
  /** 되돌릴 수 없는 작업이면 `destructive`. */
  submitVariant?: 'primary' | 'destructive';
  isSubmitDisabled?: boolean;
  isSubmitting?: boolean;
  onSubmit: () => void;
  dialogRef?: Ref<HTMLDialogElement>;
  children: ReactNode;
}

/** 입력을 받아 한 가지 일을 하는 대화상자. 바깥을 눌러도 닫히지 않아 쓰던 입력을 잃지 않는다. */
export function FormDialog({
  title,
  isOpen,
  onOpenChange,
  submitLabel,
  submitVariant = 'primary',
  isSubmitDisabled,
  isSubmitting,
  onSubmit,
  dialogRef,
  children,
}: FormDialogProps) {
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!isSubmitDisabled && !isSubmitting) onSubmit();
  };
  return (
    <Dialog
      ref={dialogRef}
      isOpen={isOpen}
      onOpenChange={onOpenChange}
      purpose="form"
      width={440}
      padding={0}
    >
      <div className={css.header}>
        <DialogHeader title={title} onOpenChange={onOpenChange} />
      </div>
      <form className={css.form} onSubmit={submit}>
        {children}
        <div className={css.actions}>
          <Button label="취소" onClick={() => onOpenChange(false)} />
          <Button
            type="submit"
            label={submitLabel}
            variant={submitVariant}
            isDisabled={isSubmitDisabled}
            isLoading={isSubmitting}
          />
        </div>
      </form>
    </Dialog>
  );
}

/** 대화상자를 닫고, 닫히는 것이 끝날 때까지 기다린다. 닫히기 전에는 바깥에 초점을 줄 수 없다. */
export async function closeDialog(dialog: HTMLDialogElement | null, close: () => void) {
  const closed =
    dialog?.open &&
    new Promise((resolve) => dialog.addEventListener('close', resolve, { once: true }));
  close();
  await closed;
}
