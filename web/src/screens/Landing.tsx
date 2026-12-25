import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { type ReactNode, type Ref, useState } from 'react';
import { Link } from 'react-router';
import { AppExample } from '../components/AppExample';
import { GitHubMark } from '../components/GitHubMark';
import { Icon } from '../components/Icon';
import { Logo } from '../components/Logo';
import { SiteHeader } from '../components/SiteHeader';
import { Snow } from '../components/Snow';
import { StatusText } from '../components/StatusText';
import { isWinter } from '../snow/season';
import css from './Landing.module.css';

interface LandingProps {
  titleRef: Ref<HTMLHeadingElement>;
  isDisconnected: boolean;
}

/** 로그인 전의 소개 화면. */
export function Landing({ titleRef, isDisconnected }: LandingProps) {
  const [isSnowing] = useState(() => isWinter(new Date()));
  return (
    <div className={css.page} data-winter={isSnowing || undefined}>
      <title>Liftoff | 웹 앱 배포</title>
      <SiteHeader>
        <span lang="en">
          <Button label="Sign in" as={Link} href="/login" data-snow="" />
        </span>
      </SiteHeader>
      <main>
        {isDisconnected && (
          <div className={css.connection}>
            <Banner
              status="error"
              role="alert"
              title="서버에 연결할 수 없어요. 잠시 후 다시 시도해 주세요."
            />
          </div>
        )}
        <section className={css.hero}>
          <h1 ref={titleRef} tabIndex={-1}>
            GitHub에 푸시하면 <br />
            배포까지 끝나요
          </h1>
          <p className={css.lead}>
            저장소를 한 번 연결해 두면 코드를 푸시할 때마다 새 버전을 배포해요. <br />
            서버를 따로 준비하지 않아도 앱에 접속할 주소가 생겨요.
          </p>
          <StartButton />
          <Example label="앱 구성" className={css.app}>
            <div className={css.appBar}>
              <Logo size={20} />
              <span className={css.slash} aria-hidden="true">
                /
              </span>
              my-app
            </div>
            <div className={css.canvas}>
              <AppExample owner="my-name" />
            </div>
          </Example>
        </section>
        <Steps />
        <Switching />
        <section className={css.end}>
          <div>
            <h2>GitHub 계정만 있으면 가입할 수 있어요</h2>
            <p className={css.lead}>
              처음 로그인하면 바로 가입돼요. 이때 저장소에는 접근하지 않아요.
            </p>
            <StartButton />
          </div>
        </section>
      </main>
      {isSnowing && <Snow />}
    </div>
  );
}

function StartButton() {
  return (
    <Button
      className={css.start}
      label="시작하기"
      variant="primary"
      size="lg"
      as={Link}
      href="/login"
      data-snow=""
    />
  );
}

interface ExampleProps {
  label: string;
  className?: string;
  children: ReactNode;
}

/** 스크린 리더에는 이름으로 예시라고 알린다. */
function Example({ label, className = css.example, children }: ExampleProps) {
  return (
    <figure className={className} aria-label={`예시: ${label}`} data-snow="">
      {children}
    </figure>
  );
}

const REPOSITORIES = [
  ['my-app', 'main'],
  ['blog', 'main'],
  ['todo-api', 'develop'],
];

const PROGRESS = [
  ['빌드', '완료'],
  ['새 버전 실행', '완료'],
  ['상태 확인', '진행 중'],
  ['새 버전으로 전환', '대기'],
];

function Steps() {
  return (
    <section className={css.steps}>
      <h2>이렇게 배포해요</h2>
      <ol className={css.columns}>
        <li className={css.step}>
          <h3>저장소 연결</h3>
          <p className={css.text}>
            배포할 저장소와 브랜치를 골라요. 저장소에는 앱 실행 방법을 적은 Dockerfile이 있어야
            해요.
          </p>
          <Example label="저장소 선택">
            <div className={css.bar}>
              <GitHubMark />
              저장소 선택
            </div>
            <ul className={css.rows}>
              {REPOSITORIES.map(([name, branch]) => (
                <li key={name} data-chosen={name === 'my-app' || undefined}>
                  {name}
                  <span>{branch}</span>
                </li>
              ))}
            </ul>
          </Example>
        </li>
        <li className={css.step}>
          <h3>코드 푸시</h3>
          <p className={css.text}>연결한 브랜치에 코드를 푸시하거나 병합하면 배포가 시작돼요.</p>
          <Example label="배포 진행 상황">
            <div className={css.bar}>
              <code>git push origin main</code>
            </div>
            <ul className={css.rows}>
              {PROGRESS.map(([name, state]) => (
                <li key={name} data-state={state}>
                  {name}
                  <span>{state}</span>
                </li>
              ))}
            </ul>
          </Example>
        </li>
        <li className={css.step}>
          <h3>앱 접속</h3>
          <p className={css.text}>
            앱마다 HTTPS 주소가 생겨요. 새 버전을 배포해도 주소는 바뀌지 않아요.
          </p>
          <Example label="앱 주소">
            <div className={css.bar}>
              <Icon name="lock" />
              my-app.example.com
            </div>
            <div className={css.site} aria-hidden="true">
              <i />
              <i />
              <i />
              <i />
            </div>
          </Example>
        </li>
      </ol>
    </section>
  );
}

function Switching() {
  return (
    <section className={css.switching}>
      <div>
        <h2>
          배포하는 동안에도 <br />
          앱은 계속 열려 있어요
        </h2>
        <p className={css.lead}>
          새 버전을 먼저 실행해 보고, 제대로 응답하는지 확인한 다음에 바꿔요.
        </p>
      </div>
      <div className={css.cases}>
        <div>
          <h3>새 버전이 정상이면</h3>
          <p className={css.text}>새 버전으로 바꾸고 이전 버전은 종료해요.</p>
          <Example label="새 버전이 정상일 때">
            <Version name="새 버전" commit="3f9c1ab">
              <StatusText tone="ok">실행 중</StatusText>
            </Version>
            <Version name="이전 버전" commit="a81d04e">
              <StatusText tone="off">종료</StatusText>
            </Version>
          </Example>
        </div>
        <div>
          <h3>새 버전에 문제가 있으면</h3>
          <p className={css.text}>바꾸지 않고 이전 버전을 그대로 둬요.</p>
          <Example label="새 버전에 문제가 있을 때">
            <Version name="새 버전" commit="77be2c0">
              <StatusText tone="error">배포 실패</StatusText>
            </Version>
            <Version name="이전 버전" commit="3f9c1ab">
              <StatusText tone="ok">실행 중</StatusText>
            </Version>
          </Example>
        </div>
      </div>
    </section>
  );
}

interface VersionProps {
  name: string;
  commit: string;
  children: ReactNode;
}

function Version({ name, commit, children }: VersionProps) {
  return (
    <p className={css.version}>
      {name}
      <code>{commit}</code>
      {children}
    </p>
  );
}
