import { Button } from '@astryxdesign/core/Button';
import css from './Env.module.css';
import { type DraftErrors, type EnvDraft, EnvFields, findClashes, newDraft } from './EnvFields';
import { EnvNotes } from './EnvNotes';
import { kindOf } from './envText';

interface NewAppEnvProps {
  drafts: EnvDraft[];
  onChange: (drafts: EnvDraft[]) => void;
  errors: DraftErrors;
  isDisabled: boolean;
}

/** 앱을 만들 때 함께 넣는 환경 변수. 앱 화면의 두 탭처럼 종류마다 나눠 적는다. */
export function NewAppEnv({ drafts, onChange, errors, isDisabled }: NewAppEnvProps) {
  const clashes = findClashes(drafts);
  return (
    <div className={css.narrow}>
      {[true, false].map((secret) => {
        const kind = kindOf(secret);
        const mine = drafts.filter((each) => each.secret === secret);
        const others = drafts.filter((each) => each.secret !== secret);
        // 다른 종류와 겹친 이름은 아래쪽에서 알리도록 Secret을 앞에 둔다.
        const set = (next: EnvDraft[]) =>
          onChange(secret ? [...next, ...others] : [...others, ...next]);
        return (
          <section key={kind.tab} className={css.kind} aria-label={kind.tab}>
            <div className={css.kindHead}>
              <h3>{kind.tab}</h3>
              {mine.length === 0 && (
                <Button
                  label={`${kind.name} 추가`}
                  size="sm"
                  isDisabled={isDisabled}
                  onClick={() => set([newDraft({ secret })])}
                >
                  추가
                </Button>
              )}
              <p className={css.about}>{kind.about}</p>
            </div>
            {mine.length > 0 && (
              <>
                <EnvFields
                  secret={secret}
                  drafts={mine}
                  onChange={set}
                  errors={errors}
                  clashes={clashes}
                  isDisabled={isDisabled}
                  hasAutoFocus
                  canBeEmpty
                />
                <EnvNotes secret={secret} name={mine[0]?.name ?? ''} />
              </>
            )}
          </section>
        );
      })}
    </div>
  );
}
