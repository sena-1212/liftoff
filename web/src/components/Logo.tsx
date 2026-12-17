export function Logo({ size }: { size: number }) {
  return (
    <svg viewBox="0 0 24 24" width={size} height={size} aria-hidden="true">
      <rect
        x="7"
        y="1.5"
        width="13"
        height="13"
        rx="3.5"
        fill="#ffc62e"
        transform="rotate(-10 13.5 8)"
      />
      <rect x="2" y="19" width="20" height="3.5" rx="1.75" fill="currentColor" />
    </svg>
  );
}
