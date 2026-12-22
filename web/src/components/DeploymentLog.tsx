import { Button } from '@astryxdesign/core/Button';
import { useToast } from '@astryxdesign/core/Toast';
import { useVirtualizer } from '@tanstack/react-virtual';
import {
  type CSSProperties,
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import css from './DeploymentLog.module.css';

// 뒤의 두 문구는 Dockerfile 단계가 실패했다는 표시다. 서버의 `deploy.BuildError`와 같다.
const ERROR_MARKS = [
  'error',
  'did not complete successfully: exit code',
  'returned a non-zero code',
];

export const isError = (line: string) => {
  const lower = line.toLowerCase();
  return ERROR_MARKS.some((mark) => lower.includes(mark));
};

/** 클립보드에 복사하고 결과를 알린다. `what`은 조사를 붙인 대상이다. */
export function useCopy(what: string) {
  const toast = useToast();
  return async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast({ body: `${what} 복사했습니다.` });
    } catch {
      toast({
        type: 'error',
        isAutoHide: true,
        body: `${what} 복사하지 못했습니다. 다시 시도해 주세요.`,
      });
    }
  };
}

/** 저장된 빌드 출력의 끝부분. 줄 번호를 붙이고 오류가 든 줄을 강조한다. */
export function DeploymentLog({ output }: { output: string }) {
  const title = useId();
  const copy = useCopy('로그를');
  const lines = output.replace(/\r?\n$/, '').split(/\r?\n/);
  return (
    <section className={css.log} aria-labelledby={title}>
      <div className={css.head}>
        <h2 id={title}>빌드 로그</h2>
        <span className={css.note}>마지막 부분</span>
        <div className={css.copy}>
          <Button label="로그 복사" size="sm" onClick={() => copy(output)} />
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

/** 로그의 한 줄. 번호가 없으면 생략한 줄을 알리는 자리다. */
export interface LogRow {
  number: number | null;
  text: string;
}

const LINE_HEIGHT = 20;

interface StageLogProps {
  /** 복사 버튼에 쓰는 이름. 전체 로그 복사와 구분되게 어느 단계의 로그인지 적는다. */
  copyLabel: string;
  rows: LogRow[];
  /** 끝(최신 줄)부터 보인다. 끝을 보고 있으면 새 줄을 따라간다. */
  fromEnd: boolean;
  /** 오류 줄을 강조하고 첫 오류로 갈 수 있게 한다. */
  markErrors: boolean;
}

/** 한 단계의 저장된 로그. 로그가 길어도 보이는 줄만 그린다. */
export function StageLog({ copyLabel, rows, fromEnd, markErrors }: StageLogProps) {
  const copy = useCopy('로그를');
  const box = useRef<HTMLDivElement>(null);
  // 함수가 바뀌면 모든 줄의 위치를 다시 계산하므로 줄이 같은 동안은 그대로 둔다.
  const getItemKey = useCallback(
    (index: number) => rows[index]?.number ?? `omitted-${index}`,
    [rows],
  );
  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => box.current,
    estimateSize: () => LINE_HEIGHT,
    getItemKey,
    overscan: 20,
    anchorTo: 'end',
    followOnAppend: true,
    scrollEndThreshold: 2 * LINE_HEIGHT,
    useFlushSync: false,
  });
  // 처음 펼칠 때만 정한다. 그 뒤의 위치는 사용자가 고른다.
  const start = useRef(fromEnd);
  useLayoutEffect(() => {
    if (start.current) virtualizer.scrollToEnd();
  }, [virtualizer]);

  // 스크롤할 때마다 긴 로그를 다시 훑지 않는다.
  const firstError = useMemo(
    () => (markErrors ? rows.findIndex((row) => row.number !== null && isError(row.text)) : -1),
    [rows, markErrors],
  );
  // 옮겨 간 줄은 그려진 뒤에야 초점을 줄 수 있다.
  const [focusing, setFocusing] = useState<number | null>(null);
  useLayoutEffect(() => {
    if (focusing === null) return;
    const row = box.current?.querySelector<HTMLElement>(`li[data-index="${focusing}"]`);
    if (!row) return;
    row.focus({ preventScroll: true });
    setFocusing(null);
  });
  const showFirstError = () => {
    virtualizer.scrollToIndex(firstError, { align: 'center' });
    setFocusing(firstError);
  };
  const items = virtualizer.getVirtualItems();
  const digits = String(rows.at(-1)?.number ?? 0).length;
  return (
    <div className={css.stage}>
      <div className={css.tools}>
        {firstError >= 0 && <Button label="첫 오류로 이동" size="sm" onClick={showFirstError} />}
        <Button
          label={copyLabel}
          size="sm"
          onClick={() => copy(rows.map((row) => row.text).join('\n'))}
        />
      </div>
      <div ref={box} className={css.scroll} data-log-scroll="">
        <ol
          className={`${css.lines} ${css.virtual}`}
          style={
            {
              '--log-number': `max(44px, ${digits + 1}ch)`,
              paddingTop: items[0]?.start ?? 0,
              paddingBottom: virtualizer.getTotalSize() - (items.at(-1)?.end ?? 0),
            } as CSSProperties
          }
        >
          {items.map(({ index, key }) => {
            const { number, text } = rows[index] as LogRow;
            return (
              <li
                key={key}
                ref={virtualizer.measureElement}
                data-index={index}
                aria-setsize={rows.length}
                aria-posinset={index + 1}
                // 첫 오류 줄은 초점을 받고, 원래 줄 번호를 함께 읽어 준다.
                {...(index === firstError && {
                  tabIndex: -1,
                  'aria-label': `${number}번 줄: ${text}`,
                })}
              >
                {number === null ? (
                  <span className={css.omitted}>{text}</span>
                ) : (
                  <>
                    <span className={css.number} aria-hidden="true">
                      {number}
                    </span>
                    {markErrors && isError(text) ? <mark>{text}</mark> : <span>{text}</span>}
                  </>
                )}
              </li>
            );
          })}
        </ol>
      </div>
    </div>
  );
}
