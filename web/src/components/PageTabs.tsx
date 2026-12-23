import { TabList } from '@astryxdesign/core/TabList';
import type { ComponentProps } from 'react';
import css from './PageTabs.module.css';

type PageTabsProps = Omit<ComponentProps<typeof TabList>, 'className' | 'role'>;

export function PageTabs(props: PageTabsProps) {
  return <TabList {...props} role="tablist" className={css.tabs} />;
}
