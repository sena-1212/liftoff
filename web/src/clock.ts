// 서버가 적은 시각과 견줄 지금 시각. 기기의 시계가 틀려도 지난 시간이 맞게 한다.

/** 서버 시계가 기기 시계보다 빠른 만큼(ms). */
let ahead = 0;

/** 응답의 `Date`에 시계를 맞춘다. 초 단위로 온 시각이라 어긋난 것이 확실한 만큼만 옮긴다. */
export function syncClock(date: string | null, sentAt: number, receivedAt: number): void {
  const at = date === null ? Number.NaN : Date.parse(date);
  if (Number.isNaN(at)) return;
  ahead = Math.min(Math.max(ahead, at - receivedAt), at + 1000 - sentAt);
}

export const serverNow = (): number => Date.now() + ahead;
