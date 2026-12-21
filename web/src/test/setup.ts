import { focusManager, onlineManager } from '@tanstack/react-query';
import { cleanup } from '@testing-library/react';
import { afterEach, vi } from 'vitest';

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
