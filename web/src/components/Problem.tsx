import { Button } from '@astryxdesign/core/Button';
import { EntryPage, Tile } from './EntryPage';
import { Logo } from './Logo';

interface ProblemProps {
  title: string;
  actionLabel: string;
  isLoading?: boolean;
  onAction: () => void;
}

/** 화면 전체 오류. */
export function Problem({ title, actionLabel, isLoading, onAction }: ProblemProps) {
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
      >
        <Button label={actionLabel} size="lg" isLoading={isLoading} onClick={onAction} />
      </EntryPage>
    </div>
  );
}
