import { Button } from '@astryxdesign/core/Button';
import { VisuallyHidden } from '@astryxdesign/core/VisuallyHidden';
import { useQuery } from '@tanstack/react-query';
import { meQuery } from '../queries';
import { AppFrame } from './AppFrame';
import css from './Crashed.module.css';
import { Problem } from './Problem';

const TITLE = '페이지를 표시할 수 없습니다';
const reload = () => window.location.reload();

/** 화면 전체에 보이는 오류. */
export function Crashed() {
  return <Problem title={TITLE} actionLabel="새로고침" onAction={reload} />;
}

/** 화면 하나에서 난 오류. 로그인했으면 머리글과 탭을 남겨 다른 화면으로 갈 수 있게 한다. */
export function ScreenCrashed() {
  // 이미 읽은 내 정보만 쓴다.
  const { data: me } = useQuery({ ...meQuery, enabled: false });
  if (!me) return <Crashed />;
  return (
    <AppFrame me={me} title={TITLE}>
      <title>{`${TITLE} | Liftoff`}</title>
      <div role="alert" className={css.crashed}>
        <VisuallyHidden as="p">페이지를 새로고침해 주세요.</VisuallyHidden>
        <Button label="새로고침" onClick={reload} />
      </div>
    </AppFrame>
  );
}
