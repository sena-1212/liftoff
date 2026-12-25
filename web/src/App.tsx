import { InternationalizationProvider } from '@astryxdesign/core/i18n';
import koKR from '@astryxdesign/core/locales/ko-KR.generated.js';
import { ToastViewport } from '@astryxdesign/core/Toast';
import { type QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ComponentProps } from 'react';
import { Navigate, Outlet, type RouteObject, ScrollRestoration, useNavigation } from 'react-router';
import { RouterProvider } from 'react-router/dom';
import { ColorMode } from './components/ColorMode';
import { Crashed, ScreenCrashed } from './components/Crashed';
import { Loading, LoadingOver } from './components/Loading';
import { useTitleFocus } from './components/titleFocus';
import { Login } from './screens/Login';
import { loadNewApp } from './screens/loaders';
import { Root } from './screens/Root';

// 다른 화면의 파일을 받는 동안 보던 화면을 남겨 깜박이지 않게 한다.
function Screens() {
  const isLoading = useNavigation().state === 'loading';
  useTitleFocus();
  return (
    <>
      <Outlet />
      {isLoading && <LoadingOver />}
      <ScrollRestoration />
    </>
  );
}

export const routes: RouteObject[] = [
  {
    element: <Screens />,
    hydrateFallbackElement: <Loading />,
    // 새 버전이 배포돼 옛 파일이 없어졌을 때도 새로고침하면 된다.
    errorElement: <Crashed />,
    children: [
      {
        errorElement: <ScreenCrashed />,
        children: [
          { path: '/', element: <Root /> },
          { path: '/login', element: <Login /> },
          {
            path: '/apps/new',
            lazy: async () => ({ Component: (await loadNewApp()).NewApp }),
          },
          {
            // `/apps/new`와 겹치지 않아야 `new`라는 앱도 열 수 있다.
            path: '/app/:name',
            lazy: async () => ({ Component: (await import('./screens/AppDetail')).AppDetail }),
            // 탭을 옮겨도 화면을 새로 그리지 않게 아래 경로로 둔다.
            children: [{ path: 'secrets' }, { path: 'variables' }],
          },
          {
            path: '/deployments',
            lazy: async () => ({ Component: (await import('./screens/Deployments')).Deployments }),
          },
          {
            path: '/deployments/:id',
            lazy: async () => ({
              Component: (await import('./screens/DeploymentDetail')).DeploymentDetail,
            }),
          },
          {
            path: '/admin/users',
            lazy: async () => ({ Component: (await import('./screens/Users')).Users }),
          },
          {
            path: '/admin/apps',
            lazy: async () => ({ Component: (await import('./screens/AdminApps')).AdminApps }),
          },
          { path: '*', element: <Navigate to="/" replace /> },
        ],
      },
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
      <ColorMode>
        <QueryClientProvider client={queryClient}>
          <ToastViewport position="bottomEnd">
            <RouterProvider router={router} />
          </ToastViewport>
        </QueryClientProvider>
      </ColorMode>
    </InternationalizationProvider>
  );
}
