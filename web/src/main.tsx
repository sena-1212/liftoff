import '@astryxdesign/core/reset.css';
import '@astryxdesign/core/astryx.css';
import 'pretendard/dist/web/variable/pretendardvariable-dynamic-subset.css';
import './styles.css';

import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { createBrowserRouter } from 'react-router';
import { App, routes } from './App';
import { createQueryClient, refetchOnWindowReturn } from './queries';

const root = document.getElementById('root');
if (!root) throw new Error('#root is missing');

refetchOnWindowReturn();

createRoot(root).render(
  <StrictMode>
    <App router={createBrowserRouter(routes)} queryClient={createQueryClient()} />
  </StrictMode>,
);
