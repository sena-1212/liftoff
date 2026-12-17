import { Button } from '@astryxdesign/core/Button';
import type { Ref } from 'react';
import { Link } from 'react-router';
import type { Me } from '../api';
import { AppExample } from '../components/AppExample';
import { AppFrame } from '../components/AppFrame';
import css from './Home.module.css';

interface HomeProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

export function Home({ me, titleRef }: HomeProps) {
  return (
    <AppFrame me={me} title="앱" titleRef={titleRef}>
      <title>앱 | Liftoff</title>
      <p className={css.about}>
        GitHub 저장소를 연결하면 push할 때마다 앱을 배포하고 접속 주소를 만듭니다.
      </p>
      <div className={css.start}>
        <p>아직 앱이 없습니다.</p>
        <Button label="저장소 선택" variant="primary" as={Link} href="/apps/new" />
      </div>
      <Example login={me.login} />
    </AppFrame>
  );
}

// 실제 앱으로 오해하지 않게, 스크린 리더에도 그림 전체가 예시라고 먼저 알린다.
function Example({ login }: { login: string }) {
  return (
    <figure className={css.example} aria-labelledby="example">
      <figcaption id="example">
        <strong>예시</strong> 앱을 만들면 이렇게 표시됩니다.
      </figcaption>
      <AppExample owner={login} />
    </figure>
  );
}
