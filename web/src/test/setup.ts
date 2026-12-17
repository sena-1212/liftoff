import { cleanup } from '@testing-library/react';
import { afterEach, vi } from 'vitest';

// jsdom에는 <dialog>를 여닫는 메서드가 없다.
HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
  this.open = true;
};
HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) {
  this.open = false;
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
