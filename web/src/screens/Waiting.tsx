import { Avatar } from '@astryxdesign/core/Avatar';
import { useQuery } from '@tanstack/react-query';
import { type Ref, useState } from 'react';
import type { Me } from '../api';
import { MainAction, Message } from '../components/Message';
import { meQuery } from '../queries';
import css from './Waiting.module.css';

const TEXT = {
  pending: {
    page: '승인 대기',
    title: '관리자의 승인을 기다리고 있어요',
    body: '가입은 끝났고, 지금 더 할 일은 없어요.\n창을 닫았다가 나중에 다시 와도 괜찮아요.',
    unchanged: '아직 승인 전이에요.',
  },
  revoked: {
    page: '승인 취소',
    title: '승인이 취소됐어요',
    body: '지금은 Liftoff를 쓸 수 없어요.\n다시 쓰려면 관리자에게 승인을 요청해 주세요.',
    unchanged: '아직 승인이 취소된 상태예요.',
  },
};

const clock = new Intl.DateTimeFormat('ko-KR', { hour: 'numeric', minute: '2-digit' });

interface WaitingProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

export function Waiting({ me, titleRef }: WaitingProps) {
  const text = me.status === 'revoked' ? TEXT.revoked : TEXT.pending;
  const { refetch } = useQuery(meQuery);
  const [checking, setChecking] = useState(false);
  const [result, setResult] = useState('');

  const check = async () => {
    setChecking(true);
    const { isError } = await refetch();
    setChecking(false);
    setResult(
      isError
        ? '확인하지 못했어요. 인터넷 연결을 확인하고 다시 눌러 주세요.'
        : `${clock.format(new Date())}에 확인했어요. ${text.unchanged}`,
    );
  };

  return (
    <>
      <title>{`${text.page} | Liftoff`}</title>
      <Message titleRef={titleRef} title={text.title} body={text.body} />
      <div className={css.account}>
        <Avatar src={me.avatar_url} name={me.login} alt="" size={48} tooltip={false} />
        <div>
          <strong>{me.login}</strong>
          <span>로그인한 GitHub 계정</span>
        </div>
      </div>
      <MainAction label="다시 확인" isLoading={checking} onClick={check} />
      <p className={css.result} role="status">
        {result}
      </p>
    </>
  );
}
