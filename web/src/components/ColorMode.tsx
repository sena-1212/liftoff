import { Theme, type ThemeMode } from '@astryxdesign/core/theme';
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useLayoutEffect,
  useState,
} from 'react';
import { liftoffTheme } from '../theme';

const KEY = 'liftoff-theme';

// 브라우저 설정에 따라 localStorage를 읽기만 해도 오류가 난다.
function readMode(): ThemeMode {
  try {
    const saved = localStorage.getItem(KEY);
    return saved === 'light' || saved === 'dark' ? saved : 'system';
  } catch {
    return 'system';
  }
}

function saveMode(mode: ThemeMode) {
  try {
    localStorage.setItem(KEY, mode);
  } catch {
    // 저장하지 못해도 이 페이지에는 적용한다.
  }
}

/** 브라우저가 그리는 부분의 색. 화면의 색은 Theme이 바꾼다. */
function applyToBrowser(mode: ThemeMode) {
  const scheme = document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]');
  if (scheme) scheme.content = mode === 'system' ? 'light dark' : mode;
  for (const meta of document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')) {
    const own = meta.dataset.scheme;
    const fixed = own === mode ? 'all' : 'not all';
    meta.setAttribute('media', mode === 'system' ? `(prefers-color-scheme: ${own})` : fixed);
  }
}

const Context = createContext<[ThemeMode, (mode: ThemeMode) => void]>(['system', () => undefined]);

export const useColorMode = () => useContext(Context);

/** 고른 테마를 모든 화면에 적용하고 이 브라우저에 저장한다. */
export function ColorMode({ children }: { children: ReactNode }) {
  const [mode, setMode] = useState(readMode);

  useLayoutEffect(() => applyToBrowser(mode), [mode]);

  useEffect(() => {
    // 다른 탭에서 바꿨을 때만 온다. 저장소를 모두 지우면 key가 null이다.
    const onStorage = ({ key }: StorageEvent) => {
      if (key === KEY || key === null) setMode(readMode());
    };
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  }, []);

  const choose = (next: ThemeMode) => {
    setMode(next);
    saveMode(next);
  };

  return (
    <Context value={[mode, choose]}>
      <Theme theme={liftoffTheme} mode={mode}>
        {children}
      </Theme>
    </Context>
  );
}
