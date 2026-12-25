import { AlertDialog } from '@astryxdesign/core/AlertDialog';
import { IconButton } from '@astryxdesign/core/IconButton';
import { Tooltip } from '@astryxdesign/core/Tooltip';
import { useState } from 'react';
import { Icon } from '../components/Icon';
import css from './Env.module.css';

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
      {/* 위에 두면 바로 위의 "추가"나 다른 줄의 휴지통을 가린다. */}
      <Tooltip content="삭제" placement="start">
        <IconButton
          label={`${name} 삭제`}
          icon={<Icon name="trash" />}
          variant="ghost"
          size="sm"
          className={css.trash}
          isDisabled={isDisabled}
          onClick={() => setAsking(true)}
        />
      </Tooltip>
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
