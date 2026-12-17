import { Button } from '@astryxdesign/core/Button';
import { EntryPage, Tile } from './EntryPage';
import { Logo } from './Logo';

interface ProblemProps {
  title: string;
  body: string;
  actionLabel: string;
  isLoading?: boolean;
  onAction: () => void;
}

/** 무엇을 보여 줄지 알 수 없을 때의 화면 전체 오류. */
export function Problem({ title, body, actionLabel, isLoading, onAction }: ProblemProps) {
  return (
    <div role="alert">
      <title>{`${title} | Liftoff`}</title>
      <EntryPage
        mark={
          <Tile>
            <Logo size={26} />
          </Tile>
        }
        title={title}
        body={body}
      >
        <Button label={actionLabel} size="lg" isLoading={isLoading} onClick={onAction} />
      </EntryPage>
    </div>
  );
}
