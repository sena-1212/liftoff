import type { Ref } from 'react';
import type { Me } from '../api';
import { Message } from '../components/Message';

interface HomeProps {
  me: Me;
  titleRef: Ref<HTMLHeadingElement>;
}

export function Home({ me, titleRef }: HomeProps) {
  return (
    <>
      <title>홈 | Liftoff</title>
      <Message
        titleRef={titleRef}
        title="아직 앱이 없어요"
        body={
          me.admin
            ? '관리자로 로그인했어요.\n위의 사용자 관리에서 가입한 사람을 승인할 수 있어요.'
            : '승인이 끝나 Liftoff를 쓸 수 있어요.\n지금 더 할 일은 없어요.'
        }
      />
    </>
  );
}
