import { IconButton } from '@astryxdesign/core/IconButton';
import { Tooltip } from '@astryxdesign/core/Tooltip';
import { Icon } from './Icon';
import css from './IconAction.module.css';

const ACTIONS = {
  add: { icon: 'plus', text: '추가' },
  delete: { icon: 'trash', text: '삭제' },
  refresh: { icon: 'refresh', text: '새로고침' },
} as const;

interface IconActionProps {
  action: keyof typeof ACTIONS;
  /** 추가하거나 삭제할 것의 이름. */
  target?: string;
  /** 이름이 나오는 쪽. 옆의 글이나 아이콘을 가리지 않는 쪽으로 둔다. */
  tip?: 'start' | 'above';
  isDisabled?: boolean;
  isLoading?: boolean;
  onClick: () => void;
}

/** `+`, 휴지통, 새로고침처럼 그림만 있는 버튼. 놓는 자리는 쓰는 화면이 정한다. */
export function IconAction(props: IconActionProps) {
  const { action, target, tip = 'start', isDisabled, isLoading, onClick } = props;
  const { icon, text } = ACTIONS[action];
  return (
    <Tooltip content={text} placement={tip}>
      <IconButton
        label={target ? `${target} ${text}` : text}
        icon={<Icon name={icon} />}
        variant="ghost"
        size="sm"
        className={css.action}
        data-action={action}
        isDisabled={isDisabled}
        isLoading={isLoading}
        onClick={onClick}
      />
    </Tooltip>
  );
}
