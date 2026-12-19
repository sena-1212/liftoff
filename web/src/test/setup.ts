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
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
