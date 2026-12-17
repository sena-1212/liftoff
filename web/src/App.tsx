import { InternationalizationProvider } from '@astryxdesign/core/i18n';
import koKR from '@astryxdesign/core/locales/ko-KR.generated.js';
import { ToastViewport } from '@astryxdesign/core/Toast';
import { Theme } from '@astryxdesign/core/theme';
import { type QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ComponentProps } from 'react';
import { Navigate, type RouteObject } from 'react-router';
import { RouterProvider } from 'react-router/dom';
import { Problem } from './components/Problem';
import { Root } from './screens/Root';
import { Users } from './screens/Users';
import { liftoffTheme } from './theme';

function Crashed() {
  return (
    <Problem
      title="페이지를 표시할 수 없습니다"
      body="페이지를 새로고침해 주세요."
      actionLabel="새로고침"
      onAction={() => window.location.reload()}
    />
  );
}

export const routes: RouteObject[] = [
  {
    errorElement: <Crashed />,
    children: [
      { path: '/', element: <Root /> },
      { path: '/admin/users', element: <Users /> },
      { path: '*', element: <Navigate to="/" replace /> },
    ],
  },
];

interface AppProps {
  router: ComponentProps<typeof RouterProvider>['router'];
  queryClient: QueryClient;
}

export function App({ router, queryClient }: AppProps) {
  return (
    <InternationalizationProvider locale="ko-KR" messages={{ 'ko-KR': koKR }}>
      <Theme theme={liftoffTheme} mode="system">
        <QueryClientProvider client={queryClient}>
          <ToastViewport position="bottomEnd">
            <RouterProvider router={router} />
          </ToastViewport>
        </QueryClientProvider>
      </Theme>
    </InternationalizationProvider>
  );
}
