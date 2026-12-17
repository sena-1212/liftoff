/** 원의 반쪽이 떠오르는 모양. 브라우저 탭의 그림(public/favicon.svg)과 같다. */
export function Logo({ size }: { size: number }) {
  return (
    <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden="true">
      <path d="M11 6v16a8 8 0 0 1 0-16Z" fill="currentColor" />
      <path d="M13 2a8 8 0 0 1 0 16Z" style={{ fill: 'light-dark(#006aff, #5b9bff)' }} />
    </svg>
  );
}
