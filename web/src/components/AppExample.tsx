import { Flow, FlowCard, FlowGroup, FlowRow } from './Flow';
import { GitHubMark } from './GitHubMark';
import { Icon } from './Icon';
import { StatusText } from './StatusText';

/** 앱 구성의 예시 그림. 쓰는 화면에서 예시라고 알려야 한다. */
export function AppExample({ owner }: { owner: string }) {
  return (
    <Flow>
      <FlowGroup title="Source">
        <FlowCard icon={<GitHubMark />} title="GitHub" detail={`${owner}/my-app`}>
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
            <StatusText tone="ok">서비스 중</StatusText>
          </FlowRow>
          <FlowRow icon={<Icon name="commit" />} label="버전">
            3f9c1ab
          </FlowRow>
          <FlowRow icon={<Icon name="clock" />} label="최근 배포">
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
  );
}
