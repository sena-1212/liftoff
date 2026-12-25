import { IconButton } from '@astryxdesign/core/IconButton';
import { Tooltip } from '@astryxdesign/core/Tooltip';
import { Icon } from '../components/Icon';
import css from './Env.module.css';

const ACTIONS = {
  add: { icon: 'plus', text: '추가' },
  delete: { icon: 'trash', text: '삭제' },
} as const;

interface IconActionProps {
  action: keyof typeof ACTIONS;
  /** 추가하거나 삭제할 것의 이름. */
  target: string;
  isDisabled?: boolean;
  onClick: () => void;
}

/** 줄 오른쪽 끝의 `+`와 휴지통. */
export function IconAction({ action, target, isDisabled, onClick }: IconActionProps) {
  const { icon, text } = ACTIONS[action];
  return (
    // 위에 두면 바로 위 줄의 아이콘을 가린다.
    <Tooltip content={text} placement="start">
      <IconButton
        label={`${target} ${text}`}
        icon={<Icon name={icon} />}
        variant="ghost"
        size="sm"
        className={css.action}
        data-action={action}
        isDisabled={isDisabled}
        onClick={onClick}
      />
    </Tooltip>
  );
}
