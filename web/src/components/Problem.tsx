import { Header } from './Header';
import { MainAction, Message } from './Message';
import { Runway } from './Runway';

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
    <>
      <title>{`${title} | Liftoff`}</title>
      <Header />
      <Runway>
        <div role="alert">
          <Message title={title} body={body} />
        </div>
        <MainAction label={actionLabel} isLoading={isLoading} onClick={onAction} />
      </Runway>
    </>
  );
}
