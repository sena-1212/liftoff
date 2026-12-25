import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { type ReactNode, useCallback, useEffect, useRef } from 'react';
import { useBlocker } from 'react-router';

export type MarkUnsaved = (key: string, isUnsaved: boolean) => void;

const UNSAVED = {
  title: '저장하지 않고 나갈까요?',
  description: '입력한 내용은 저장되지 않습니다.',
};

/** 저장하지 않은 입력이 있으면 화면을 나가기 전에 묻는다. 한 화면에서 한 번만 쓴다. */
export function useLeaveGuard(text = UNSAVED): { mark: MarkUnsaved; dialog: ReactNode } {
  const unsaved = useRef(new Set<string>());
  const mark = useCallback<MarkUnsaved>((key, isUnsaved) => {
    if (isUnsaved) unsaved.current.add(key);
    else unsaved.current.delete(key);
  }, []);
  const blocker = useBlocker(
    ({ currentLocation, nextLocation }) =>
      unsaved.current.size > 0 && currentLocation.pathname !== nextLocation.pathname,
  );
  useEffect(() => {
    const ask = (event: BeforeUnloadEvent) => {
      if (unsaved.current.size > 0) event.preventDefault();
    };
    window.addEventListener('beforeunload', ask);
    return () => window.removeEventListener('beforeunload', ask);
  }, []);
  const dialog = (
    <AlertDialog
      isOpen={blocker.state === 'blocked'}
      onOpenChange={(isOpen) => !isOpen && blocker.reset?.()}
      {...text}
      cancelLabel="계속 입력"
      actionLabel="나가기"
      actionVariant="destructive"
      onAction={() => blocker.proceed?.()}
    />
  );
  return { mark, dialog };
}

/** 이 입력이 저장되지 않았는지를 알린다. */
export function useUnsaved(mark: MarkUnsaved, key: string, isUnsaved: boolean): void {
  useEffect(() => {
    mark(key, isUnsaved);
    return () => mark(key, false);
  }, [mark, key, isUnsaved]);
}
