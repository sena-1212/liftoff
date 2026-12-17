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

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
