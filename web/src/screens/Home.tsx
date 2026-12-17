import type { Ref } from 'react';
import type { Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { Flow, FlowCard, FlowGroup, FlowRow } from '../components/Flow';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { StatusText } from '../components/StatusText';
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
      <p className={css.notice}>
        <Icon name="clock" />
        아직 앱이 없습니다. 저장소 연결과 앱 만들기는 준비 중입니다.
      </p>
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
      <Flow>
        <FlowGroup title="Source">
          <FlowCard icon={<GitHubMark />} title="GitHub" detail={`${login}/my-app`}>
            <FlowRow icon={<Icon name="branch" />} label="브랜치">
              main
            </FlowRow>
            <FlowRow icon={<Icon name="deploy" />} label="자동 배포">
              <StatusText tone="ok">켜짐</StatusText>
            </FlowRow>
          </FlowCard>
        </FlowGroup>
        <FlowGroup title="App">
          <FlowCard icon={<Icon name="app" />} title="my-app">
            <FlowRow icon={<Icon name="pulse" />} label="상태">
              <StatusText tone="ok">실행 중</StatusText>
            </FlowRow>
            <FlowRow icon={<Icon name="commit" />} label="버전">
              3f9c1ab
            </FlowRow>
            <FlowRow icon={<Icon name="clock" />} label="마지막 배포">
              12분 전
            </FlowRow>
          </FlowCard>
        </FlowGroup>
        <FlowGroup title="Network">
          <FlowCard icon={<Icon name="globe" />} title="기본 도메인">
            <FlowRow icon={<Icon name="globe" />} label="주소">
              my-app.example.com
            </FlowRow>
            <FlowRow icon={<Icon name="lock" />} label="HTTPS">
              <StatusText tone="ok">사용 중</StatusText>
            </FlowRow>
          </FlowCard>
        </FlowGroup>
      </Flow>
    </figure>
  );
}
