import { Button } from '@astryxdesign/core/Button';
import { useToast } from '@astryxdesign/core/Toast';
import { useId } from 'react';
import css from './DeploymentLog.module.css';

// 뒤의 두 문구는 Dockerfile 단계가 실패했다는 표시다. 서버의 `deploy.BuildError`와 같다.
const ERROR_MARKS = [
  'error',
  'did not complete successfully: exit code',
  'returned a non-zero code',
];

const isError = (line: string) => {
  const lower = line.toLowerCase();
  return ERROR_MARKS.some((mark) => lower.includes(mark));
};

/** 저장된 빌드 출력의 끝부분. 줄 번호를 붙이고 오류가 든 줄을 강조한다. */
export function DeploymentLog({ output }: { output: string }) {
  const title = useId();
  const toast = useToast();
  const lines = output.replace(/\r?\n$/, '').split(/\r?\n/);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(output);
      toast({ body: '로그를 복사했습니다.' });
    } catch {
      toast({
        type: 'error',
        isAutoHide: true,
        body: '로그를 복사하지 못했습니다. 다시 시도해 주세요.',
      });
    }
  };
  return (
    <section className={css.log} aria-labelledby={title}>
      <div className={css.head}>
        <h2 id={title}>빌드 로그</h2>
        <span className={css.note}>마지막 부분</span>
        <div className={css.copy}>
          <Button label="로그 복사" size="sm" onClick={copy} />
        </div>
      </div>
      <ol className={css.lines}>
        {lines.map((line, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: 저장된 출력의 줄은 순서가 바뀌지 않는다.
          <li key={index}>
            {/* 줄 번호는 목록이 이미 알려 주고, 골라서 복사할 때 섞이지 않아야 한다. */}
            <span className={css.number} aria-hidden="true">
              {index + 1}
            </span>
            {isError(line) ? <mark>{line}</mark> : <span>{line}</span>}
          </li>
        ))}
      </ol>
    </section>
  );
}
