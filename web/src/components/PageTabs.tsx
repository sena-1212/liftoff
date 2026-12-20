import { TabList } from '@astryxdesign/core/TabList';
import type { ComponentProps } from 'react';
import css from './PageTabs.module.css';

type PageTabsProps = Omit<ComponentProps<typeof TabList>, 'className' | 'role'>;

/** 화면 제목 아래에서 목록을 가르는 탭. 사용자 목록과 사용자 앱 목록이 같이 쓴다. */
export function PageTabs(props: PageTabsProps) {
  return <TabList {...props} role="tablist" className={css.tabs} />;
}
