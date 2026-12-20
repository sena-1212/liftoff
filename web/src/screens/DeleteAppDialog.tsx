import { TextInput } from '@astryxdesign/core/TextInput';
import { useToast } from '@astryxdesign/core/Toast';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { ApiError, type App, deleteApp } from '../api';
import { closeDialog, FormDialog } from '../components/FormDialog';
import { appsQuery, replaceApp } from '../queries';

interface DeleteAppDialogProps {
  app: App;
  isOpen: boolean;
  onOpenChange: (isOpen: boolean) => void;
  /** 삭제가 접수되어 대화상자가 닫힌 뒤. 초점을 돌려줄 메뉴가 사라지므로 다른 곳으로 옮긴다. */
  onDeleted: () => void;
}
/** 앱 이름을 그대로 입력해야 삭제할 수 있다. */
export function DeleteAppDialog({ app, isOpen, onOpenChange, onDeleted }: DeleteAppDialogProps) {
  const toast = useToast();
  const client = useQueryClient();
  const [name, setName] = useState('');
  const dialog = useRef<HTMLDialogElement>(null);
  const close = () => {
    onOpenChange(false);
    setName('');
  };

  const remove = useMutation({
    mutationFn: () => deleteApp(app),
    onSuccess: async (deleted) => {
      // 뒤이은 목록 조회가 실패해도 삭제 중으로 보이고, 삭제 중인 앱이므로 계속 다시 읽는다.
      // 삭제 전에 출발한 조회가 늦게 도착해 이 상태를 덮지 않게 먼저 멈춘다.
      await client.cancelQueries({ queryKey: appsQuery.queryKey });
      client.setQueryData(appsQuery.queryKey, (apps) => replaceApp(apps, deleted));
      // 초점은 화면 제목으로 옮기므로, 접수된 것은 알림으로 따로 알린다.
      toast({ body: `${app.name} 앱을 삭제하고 있습니다.` });
      await closeDialog(dialog.current, close);
      onDeleted();
    },
    onError: (error) => {
      close();
      const code = error instanceof ApiError ? error.code : undefined;
      toast({
        type: 'error',
        isAutoHide: true,
        body:
          code === 'app_taken_down'
            ? '관리자가 앱을 일시 중지해 삭제할 수 없습니다.'
            : code === 'app_not_found'
              ? '앱을 찾을 수 없습니다.'
              : `${app.name} 앱을 삭제하지 못했습니다. 다시 시도해 주세요.`,
      });
    },
    // 상태가 바뀐 것을 보이려고, 성공해도 실패해도 목록을 다시 읽는다.
    onSettled: () => client.invalidateQueries({ queryKey: ['apps'] }),
  });

  return (
    <FormDialog
      dialogRef={dialog}
      title="앱 삭제"
      isOpen={isOpen}
      onOpenChange={(open) => (open ? onOpenChange(true) : close())}
      submitLabel="삭제"
      submitVariant="destructive"
      isSubmitDisabled={name !== app.name}
      isSubmitting={remove.isPending}
      onSubmit={() => remove.mutate()}
    >
      <p>
        삭제하면 앱 주소가 더 이상 응답하지 않고, 컨테이너와 이미지가 삭제됩니다. 되돌릴 수
        없습니다.
      </p>
      <TextInput
        label={`삭제하려면 앱 이름(${app.name})을 입력해 주세요.`}
        width="100%"
        autoComplete="off"
        hasSpellCheck={false}
        autoCapitalize="none"
        value={name}
        onChange={setName}
      />
    </FormDialog>
  );
}
