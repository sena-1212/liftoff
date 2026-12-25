import { useEffect, useState } from 'react';
import { serverNow } from '../clock';
import { formatTime, relativeTime } from '../deploymentText';

/** "8분 전". 목록을 다시 읽지 않는 화면에서도 시간이 지나면 바뀐다. */
export function Ago({ at }: { at: string }) {
  const [now, setNow] = useState(serverNow);
  useEffect(() => {
    const timer = setInterval(() => setNow(serverNow()), 30_000);
    return () => clearInterval(timer);
  }, []);
  return (
    <time dateTime={at} title={formatTime(at)}>
      {relativeTime(at, now)}
    </time>
  );
}
