import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { useState } from 'react';
import { IconAction } from '../components/IconAction';

interface DeleteButtonProps {
  /** 지울 변수의 이름. */
  name: string;
  /** 지우면 무엇을 잃는지. */
  description: string;
  isDisabled?: boolean;
  isDeleting?: boolean;
  /** 확인한 뒤에 부른다. 끝나면 창을 닫는다. */
  onDelete: () => void | Promise<void>;
}

/** 줄 끝의 휴지통. 누르면 지우기 전에 한 번 묻는다. */
export function DeleteButton(props: DeleteButtonProps) {
  const { name, description, isDisabled, isDeleting, onDelete } = props;
  const [isAsking, setAsking] = useState(false);
  return (
    <>
      <IconAction
        action="delete"
        target={name}
        isDisabled={isDisabled}
        onClick={() => setAsking(true)}
      />
      <AlertDialog
        isOpen={isAsking}
        onOpenChange={setAsking}
        title={`${name} 환경 변수를 삭제할까요?`}
        description={description}
        cancelLabel="취소"
        actionLabel="삭제"
        actionVariant="destructive"
        isActionLoading={isDeleting}
        onAction={async () => {
          await onDelete();
          setAsking(false);
        }}
      />
    </>
  );
}
