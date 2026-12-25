const PATHS = {
  app: (
    <>
      <rect x="2" y="2.5" width="12" height="4.6" rx="1.2" />
      <rect x="2" y="8.9" width="12" height="4.6" rx="1.2" />
      <path d="M4.6 4.8h.01M4.6 11.2h.01" />
    </>
  ),
  branch: (
    <>
      <circle cx="4.5" cy="3.8" r="1.6" />
      <circle cx="4.5" cy="12.2" r="1.6" />
      <circle cx="11.5" cy="5.3" r="1.6" />
      <path d="M4.5 5.4v5.2M11.5 6.9c0 2.4-3.4 2-5.6 3.6" />
    </>
  ),
  check: <path d="m3.2 8.4 3.2 3.2 6.4-7" />,
  clock: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 4.8V8l2.2 1.4" />
    </>
  ),
  commit: (
    <>
      <circle cx="8" cy="8" r="2.6" />
      <path d="M1.5 8h3.9M10.6 8h3.9" />
    </>
  ),
  deploy: (
    <path d="M4.6 11.8A3 3 0 0 1 4.3 5.9a4 4 0 0 1 7.7 1 2.5 2.5 0 0 1-.4 4.9M8 13.5V8M5.9 10 8 7.9l2.1 2.1" />
  ),
  globe: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M2 8h12M8 2c2 1.8 2.8 3.8 2.8 6S10 12.2 8 14c-2-1.8-2.8-3.8-2.8-6S6 3.8 8 2Z" />
    </>
  ),
  lock: (
    <>
      <rect x="3" y="7" width="10" height="6.8" rx="1.4" />
      <path d="M5.3 7V5a2.7 2.7 0 0 1 5.4 0v2" />
    </>
  ),
  monitor: (
    <>
      <rect x="2" y="2.8" width="12" height="8.4" rx="1.4" />
      <path d="M8 11.2v2.3M5.5 13.5h5" />
    </>
  ),
  moon: <path d="M13.4 9.6A5.8 5.8 0 0 1 6.4 2.6a5.8 5.8 0 1 0 7 7Z" />,
  plus: <path d="M8 3.4v9.2M3.4 8h9.2" />,
  pulse: <path d="M1.5 8.5h2.8l1.9-5 3.4 9 1.9-4h3" />,
  refresh: <path d="M14 8a6 6 0 1 1-6-6c1.68 0 3.3.67 4.5 1.83L14 5.33M14 2v3.33h-3.33" />,
  search: (
    <>
      <circle cx="7" cy="7" r="4.6" />
      <path d="m10.4 10.4 3.4 3.4" />
    </>
  ),
  sun: (
    <>
      <circle cx="8" cy="8" r="2.8" />
      <path d="M8 1.6v1.2M8 13.2v1.2M1.6 8h1.2M13.2 8h1.2M3.5 3.5l.8.8M11.7 11.7l.8.8M12.5 3.5l-.8.8M4.3 11.7l-.8.8" />
    </>
  ),
  trash: (
    <>
      <path d="M2.6 4.4h10.8M6 4.2V3.1c0-.5.4-.9.9-.9h2.2c.5 0 .9.4.9.9v1.1" />
      <path d="m3.9 4.6.6 8c0 .7.5 1.2 1.2 1.2h4.6c.7 0 1.2-.5 1.2-1.2l.6-8M6.7 7.2v4M9.3 7.2v4" />
    </>
  ),
  warning: <path d="M8 2.4 14.4 13.4H1.6L8 2.4ZM8 6.6v3M8 11.5h.01" />,
};

export function Icon({ name }: { name: keyof typeof PATHS }) {
  return (
    <svg
      viewBox="0 0 16 16"
      width="16"
      height="16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.3"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {PATHS[name]}
    </svg>
  );
}
