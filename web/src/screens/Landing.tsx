import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import type { Ref } from 'react';
import { Link } from 'react-router';
import { SiteHeader } from '../components/SiteHeader';
import css from './Landing.module.css';

interface LandingProps {
  titleRef: Ref<HTMLHeadingElement>;
  /** 서버에 연결하지 못했을 때만 있다. */
  connection?: { isRetrying: boolean; onRetry: () => void };
}

/** 로그인하지 않고 `/`를 열었을 때의 소개 화면. */
export function Landing({ titleRef, connection }: LandingProps) {
  return (
    <>
      <title>Liftoff | 웹 앱 배포</title>
      <SiteHeader>
        <span lang="en">
          <Button label="Sign in" as={Link} href="/login" />
        </span>
      </SiteHeader>
      <main>
        {connection && (
          <div className={css.connection}>
            <Banner
              status="error"
              role="alert"
              title="Liftoff에 연결할 수 없어요"
              description="인터넷 연결을 확인한 뒤 다시 시도해 주세요."
              endContent={
                <Button
                  label="다시 시도"
                  size="sm"
                  isLoading={connection.isRetrying}
                  onClick={connection.onRetry}
                />
              }
            />
          </div>
        )}
        <section className={css.hero}>
          <h1 ref={titleRef} tabIndex={-1}>
            GitHub에 푸시하면 <br />
            배포까지 끝나요
          </h1>
        </section>
      </main>
    </>
  );
}
