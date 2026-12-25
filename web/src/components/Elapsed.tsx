import { useEffect, useState } from 'react';
import { serverNow } from '../clock';
import { sinceStart } from '../deploymentText';

/** 시작한 뒤 지난 시간. 이 글자만 1초마다 다시 그리고, 스크린 리더는 읽지 않는다. */
export function Elapsed({ since }: { since: string }) {
  const [now, setNow] = useState(serverNow);
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout>;
    const start = Date.parse(since);
    const tick = () => {
      const at = serverNow();
      setNow(at);
      // 다음 초가 되는 때에 맞춰 건너뛰는 초가 없게 한다.
      timer = setTimeout(tick, 1000 - ((((at - start) % 1000) + 1000) % 1000));
    };
    tick();
    return () => clearTimeout(timer);
  }, [since]);
  return <span aria-hidden="true">{sinceStart(since, now)}</span>;
}
