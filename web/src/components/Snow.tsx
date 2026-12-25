import { useEffect, useRef } from 'react';
import css from './Snow.module.css';

/** 부모 요소에 눈을 내린다. 부모는 `data-snow`를 붙인 요소에 눈을 쌓는다. */
export function Snow() {
  const layer = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const element = layer.current;
    const page = element?.parentElement;
    // 움직임을 줄이라는 설정을 알 수 없는 브라우저에서도 내리지 않는다.
    const motion = window.matchMedia?.('(prefers-reduced-motion: reduce)');
    if (!element || !page || !motion) return;

    let stop: (() => void) | undefined;
    let isGone = false;
    let idle = 0;
    const update = async () => {
      if (motion.matches) {
        stop?.();
        stop = undefined;
        return;
      }
      // 받지 못하면 눈만 내리지 않는다.
      const scene = await import('../snow/scene').catch(() => undefined);
      if (scene && !isGone && !motion.matches) stop ??= scene.startSnow(page, element);
    };
    // 첫 화면과 글꼴이 나오고 한가해진 뒤에 시작한다. Safari에는 requestIdleCallback이 없다.
    const start = () => {
      idle =
        window.requestIdleCallback?.(update, { timeout: 2000 }) ?? window.setTimeout(update, 200);
    };
    if (document.readyState === 'complete') start();
    else window.addEventListener('load', start, { once: true });
    motion.addEventListener('change', update);
    return () => {
      isGone = true;
      window.removeEventListener('load', start);
      if (window.cancelIdleCallback) window.cancelIdleCallback(idle);
      else window.clearTimeout(idle);
      motion.removeEventListener('change', update);
      stop?.();
    };
  }, []);

  return <div ref={layer} className={css.layer} aria-hidden="true" />;
}
