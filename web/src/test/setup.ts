import { focusManager, onlineManager } from '@tanstack/react-query';
import { cleanup, configure } from '@testing-library/react';
import { afterEach, vi } from 'vitest';

// 기본값 1초는 컴퓨터가 바쁠 때 모자란다. 나타나면 바로 넘어가므로 평소에는 느려지지 않는다.
// 폴링 간격(POLL_MS 5초)보다 짧아야 한다. 같거나 길면 요청 뒤 다시 읽지 않아도 폴링이 대신 읽어 시험이 통과한다.
configure({ asyncUtilTimeout: 3_000 });

// jsdom에는 <dialog>를 여닫는 메서드가 없다.
HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
  this.open = true;
};
HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) {
  this.open = false;
  this.dispatchEvent(new Event('close'));
};

// jsdom은 스크롤하지 못하고 오류만 남긴다.
window.scrollTo = () => undefined;
HTMLElement.prototype.scrollIntoView = () => undefined;

// jsdom은 화면을 배치하지 않아 크기가 모두 0이고 스크롤도 하지 않는다. 보이는 줄만 그리는 로그를 시험할 수
// 있게, 로그의 스크롤 상자는 높이 400px, 한 줄은 20px로 본다.
const isLog = (element: Element) => element.hasAttribute('data-log-scroll');
const lineHeights = (element: Element) => {
  const list = element.firstElementChild as HTMLElement | null;
  if (!list) return 0;
  const padding = Number.parseFloat(list.style.paddingTop || '0');
  const after = Number.parseFloat(list.style.paddingBottom || '0');
  return padding + after + list.childElementCount * 20;
};
const size = (name: string, of: (element: HTMLElement) => number) =>
  Object.defineProperty(HTMLElement.prototype, name, {
    configurable: true,
    get(this: HTMLElement) {
      return of(this);
    },
  });
size('offsetHeight', (element) => (element.parentElement?.closest('[data-log-scroll]') ? 20 : 0));
size('clientHeight', (element) => (isLog(element) ? 400 : 0));
size('clientWidth', (element) => (isLog(element) ? 800 : 0));
size('scrollHeight', (element) => (isLog(element) ? lineHeights(element) : 0));
HTMLElement.prototype.scrollTo = function (this: HTMLElement, options?: ScrollToOptions | number) {
  if (!isLog(this) || typeof options !== 'object') return;
  const top = Math.max(0, Math.min(options.top ?? 0, this.scrollHeight - this.clientHeight));
  Object.defineProperty(this, 'scrollTop', { configurable: true, writable: true, value: top });
  this.dispatchEvent(new Event('scroll'));
};

// testing-library는 `jest`가 있어야 vitest의 가짜 시계를 알아보고, 기다리는 동안 시계를 흘려 보낸다.
Object.assign(globalThis, {
  jest: { advanceTimersByTime: (ms: number) => vi.advanceTimersByTime(ms) },
});

afterEach(() => {
  cleanup();
  // 시험이 실패해 중간에 멈춰도 다음 시험에 남지 않게 한다.
  vi.restoreAllMocks();
  // 가짜 시계에 예약된 채 버리면, 전역 상태를 두는 라이브러리(화면 알림)가 다음 시험에서 멈춘다.
  if (vi.isFakeTimers()) vi.runOnlyPendingTimers();
  vi.useRealTimers();
  focusManager.setEventListener(() => undefined);
  onlineManager.setOnline(true);
  vi.unstubAllGlobals();
});
