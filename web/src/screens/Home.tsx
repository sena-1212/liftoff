import type { Ref } from 'react';
import type { Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { EmptyState } from '../components/EmptyState';

interface HomeProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

export function Home({ me, titleRef }: HomeProps) {
  return (
    <AppFrame me={me} title="앱" titleRef={titleRef}>
      <title>앱 | Liftoff</title>
      <EmptyState title="앱이 없습니다" body="앱 만들기 기능은 준비 중입니다." />
    </AppFrame>
  );
}
