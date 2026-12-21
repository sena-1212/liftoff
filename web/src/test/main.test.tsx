import { act, screen } from '@testing-library/react';
import { expect, test } from 'vitest';
// 아래의 가져오기가 시험 시간 안에 끝나도록 화면 파일은 미리 읽어 둔다.
import '../App';
import { FakeServer, me } from './server';

// main.tsx는 만든 화면을 내보내지 않아 치울 수 없다. 다른 시험에 남지 않게 파일을 따로 둔다.
test('운영 진입점으로 연 화면은 창으로 돌아오면 다시 확인한다', async () => {
  const server = new FakeServer();
  server.me = me('pending');
  const root = document.createElement('div');
  root.id = 'root';
  document.body.append(root);
  await act(() => import('../main'));
  await screen.findByRole('button', { name: '새로고침' });
  server.me = me('approved');
  act(() => {
    window.dispatchEvent(new Event('focus'));
  });
  expect(await screen.findByRole('heading', { level: 1, name: '앱' })).toBeTruthy();
});
