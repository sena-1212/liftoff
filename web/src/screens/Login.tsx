import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Spinner } from '@astryxdesign/core/Spinner';
import { type MouseEvent, type Ref, useEffect, useState } from 'react';
import { useSearchParams } from 'react-router';
import { LOGIN_URL } from '../api';
import { GitHubMark } from '../components/GitHubMark';
import { Message } from '../components/Message';
import css from './Login.module.css';

const ERRORS: Record<string, { title: string; body: string }> = {
  cancelled: {
    title: 'GitHub에서 로그인을 취소했어요',
    body: '계속하려면 아래 버튼을 다시 눌러 주세요.',
  },
  expired: {
    title: '로그인을 끝내지 못했어요',
    body: '시간이 오래 지났거나 다른 탭에서 로그인을 시작했어요. 아래 버튼을 다시 눌러 주세요.',
  },
  github: {
    title: 'GitHub에 연결하지 못했어요',
    body: '잠시 뒤 아래 버튼을 다시 눌러 주세요.',
  },
};
// 서버 쪽 문제(server)와 모르는 값.
const OTHER_ERROR = {
  title: '로그인을 끝내지 못했어요',
  body: '잠시 뒤 아래 버튼을 다시 눌러 주세요.',
};

export function Login({ titleRef }: { titleRef: Ref<HTMLHeadingElement> }) {
  const [params] = useSearchParams();
  const code = params.get('login_error');
  const known = code !== null && Object.hasOwn(ERRORS, code) ? ERRORS[code] : undefined;
  const error = code === null ? null : (known ?? OTHER_ERROR);

  const [leaving, setLeaving] = useState(false);
  // GitHub에서 뒤로 가기로 돌아오면 브라우저가 떠날 때의 화면을 그대로 되살린다.
  useEffect(() => {
    const reset = () => setLeaving(false);
    window.addEventListener('pageshow', reset);
    return () => window.removeEventListener('pageshow', reset);
  }, []);
  const onClick = (event: MouseEvent) => {
    const opensElsewhere = event.metaKey || event.ctrlKey || event.shiftKey;
    if (!opensElsewhere) setLeaving(true);
  };

  return (
    <>
      <title>로그인 | Liftoff</title>
      <Message
        titleRef={titleRef}
        title="GitHub에 올린 앱을 인터넷에 띄워 드려요"
        body="GitHub 계정으로 가입하고 관리자가 승인하면 시작할 수 있어요."
      />
      {error && (
        <div className={css.error} role="alert">
          <Banner status="error" title={error.title} description={error.body} />
        </div>
      )}
      <Button
        label={leaving ? 'GitHub로 이동하고 있어요' : 'GitHub로 계속하기'}
        href={LOGIN_URL}
        variant="primary"
        size="lg"
        className={css.button}
        icon={leaving ? <Spinner size="sm" shade="onMedia" aria-hidden="true" /> : <GitHubMark />}
        aria-busy={leaving || undefined}
        onClick={onClick}
      />
      <p className={css.note}>저장소를 볼 권한은 요청하지 않아요.</p>
    </>
  );
}
