import { Collapsible } from '@astryxdesign/core/Collapsible';
import css from './Env.module.css';
import { nameError } from './envText';

interface EnvNotesProps {
  secret: boolean;
  /** 적는 방법에 넣을 이름. */
  name: string;
  /** 이미 있는 Secret의 값을 바꾸고 있다. */
  isReplacing?: boolean;
}

/** 저장하기 전에 알릴 것. 저장을 막지는 않는다. */
export function EnvNotes({ secret, name, isReplacing }: EnvNotesProps) {
  // 아직 쓸 수 없는 이름이면 자리만 보인다.
  const sample = nameError(name) ? '변수_이름' : name;
  return (
    <div className={css.notes}>
      {isReplacing && (
        <p>빌드에 쓰는 Secret이면 저장한 뒤 ‘다시 배포’를 눌러 다시 빌드해야 합니다.</p>
      )}
      <Collapsible
        className={css.build}
        chevronPosition="start"
        defaultIsOpen={false}
        trigger="빌드할 때도 쓰려면 Dockerfile에 적어야 합니다"
      >
        <div className={css.way}>
          <pre>
            <code>{secret ? `RUN --mount=type=secret,id=${sample} 명령` : `ARG ${sample}`}</code>
          </pre>
          {secret ? (
            <p>
              명령에서 /run/secrets/{sample} 파일로 읽습니다.
              {!isReplacing &&
                ' 나중에 값만 바꾸면 다시 빌드하지 않으므로 ‘다시 배포’를 눌러 주세요.'}
            </p>
          ) : (
            <p>빌드에 쓴 값은 이미지에 남을 수 있습니다.</p>
          )}
        </div>
      </Collapsible>
    </div>
  );
}
