import { Link } from 'react-router';
import css from './Logo.module.css';

export function Logo() {
  return (
    <Link to="/" className={css.logo}>
      <svg viewBox="0 0 24 24" width="28" height="28" aria-hidden="true">
        <rect
          x="7"
          y="1.5"
          width="13"
          height="13"
          rx="3.5"
          fill="var(--lift-here)"
          transform="rotate(-10 13.5 8)"
        />
        <rect x="2" y="19" width="20" height="3.5" rx="1.75" fill="currentColor" />
      </svg>
      Liftoff
    </Link>
  );
}
