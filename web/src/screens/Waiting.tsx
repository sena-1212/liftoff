import { Avatar } from '@astryxdesign/core/Avatar';
import { useQuery } from '@tanstack/react-query';
import { type Ref, useState } from 'react';
import type { Me } from '../api';
import { AppFrame } from '../components/AppFrame';
import { IconAction } from '../components/IconAction';
import { USER_STATUS, UserStatus } from '../components/StatusText';
import { meQuery } from '../queries';
import css from './Waiting.module.css';

const BODY = '관리자 승인 후 이용할 수 있습니다.';
const UNCHANGED = '아직 승인되지 않았습니다.';

const clock = new Intl.DateTimeFormat('ko-KR', { dateStyle: 'medium', timeStyle: 'medium' });

interface WaitingProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

export function Waiting({ me, titleRef }: WaitingProps) {
  const { refetch, dataUpdatedAt } = useQuery(meQuery);
  const [checking, setChecking] = useState(false);
  const [result, setResult] = useState('');

  const check = async () => {
    setChecking(true);
    setResult('');
    const { isError } = await refetch();
    setChecking(false);
    setResult(isError ? '상태를 확인하지 못했습니다. 다시 시도해 주세요.' : UNCHANGED);
  };

  return (
    <AppFrame me={me} title="가입 상태" titleRef={titleRef} titleDescribedBy="signup-status">
      <title>{`${USER_STATUS.pending} | Liftoff`}</title>
      <section className={css.panel} aria-label="가입 상태">
        <div className={css.status} id="signup-status">
          <UserStatus status="pending" />
          <p>{BODY}</p>
        </div>
        <ol className={css.steps} aria-label="진행 단계">
          <li data-done>
            <svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true">
              <circle cx="8" cy="8" r="8" />
              <path d="m4.8 8.2 2.2 2.2 4.2-4.6" />
            </svg>
            가입
          </li>
          <li aria-current="step">승인</li>
          <li>배포</li>
        </ol>
        <dl className={css.details}>
          <div>
            <dt>GitHub 계정</dt>
            <dd>
              <Avatar src={me.avatar_url} name={me.login} alt="" size={20} tooltip={false} />
              {me.login}
            </dd>
          </div>
          <div>
            <dt>마지막 확인</dt>
            <dd className={css.checked}>
              <span>{clock.format(dataUpdatedAt)}</span>
              <IconAction action="refresh" tip="above" isLoading={checking} onClick={check} />
              <p role="status">{result}</p>
            </dd>
          </div>
        </dl>
      </section>
    </AppFrame>
  );
}
