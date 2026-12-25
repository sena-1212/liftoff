import { useToast } from '@astryxdesign/core/Toast';

/** 클립보드에 복사하고 결과를 알린다. `what`은 조사를 붙인 대상이다. */
export function useCopy(what: string) {
  const toast = useToast();
  return async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast({ body: `${what} 복사했습니다.` });
    } catch {
      toast({
        type: 'error',
        isAutoHide: true,
        body: `${what} 복사하지 못했습니다. 다시 시도해 주세요.`,
      });
    }
  };
}
