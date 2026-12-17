/** 판 하나가 떠오르는 모양. 브라우저 탭의 그림(public/favicon.svg)과 같다. */
export function Logo({ size }: { size: number }) {
  const top = 'light-dark(#006aff, #5b9bff)';
  return (
    <svg
      viewBox="0 0 24 24"
      width={size}
      height={size}
      fill="none"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path
        d="M12 3.4 20.8 8.2 12 13 3.2 8.2Z"
        strokeWidth="1.8"
        style={{ fill: top, stroke: top }}
      />
      <path d="M3.2 14.6 12 19.4l8.8-4.8" strokeWidth="3" stroke="currentColor" />
    </svg>
  );
}
