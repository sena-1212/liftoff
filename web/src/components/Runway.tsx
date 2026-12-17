import { Avatar } from '@astryxdesign/core/Avatar';
import type { ReactNode } from 'react';
import type { Me } from '../api';
import css from './Runway.module.css';

export type Stage = 'signup' | 'pending' | 'revoked' | 'approved';

const STEPS: Record<Stage, { at: 0 | 1 | 2; notes: [string, string, string] }> = {
  signup: { at: 0, notes: ['지금 할 일', '관리자가 확인', '승인되면 바로'] },
  pending: { at: 1, notes: ['완료', '기다리는 중', '승인되면 바로'] },
  revoked: { at: 1, notes: ['완료', '취소됨', '다시 승인되면'] },
  approved: { at: 2, notes: ['완료', '완료', '시작했어요'] },
};
const NAMES = ['가입', '승인', '시작'];

interface RunwayProps {
  /** 아직 모르면 비운다. 단계와 타일 없이 활주로만 그린다. */
  stage?: Stage;
  me?: Me | null;
  children?: ReactNode;
}

/** 위에는 지금 상태와 할 일을, 아래에는 시작까지 어디쯤 왔는지를 활주로로 보여 준다. */
export function Runway({ stage, me, children }: RunwayProps) {
  const progress = stage && STEPS[stage];
  return (
    <>
      <main className={css.main}>{children}</main>
      <div className={css.scene}>
        <div className={css.air} aria-hidden="true">
          <svg
            className={css.path}
            viewBox="0 0 100 100"
            preserveAspectRatio="none"
            aria-hidden="true"
          >
            <path d="M50 100C62 100 64 40 100 0" />
          </svg>
          {progress && (
            <div className={css.tile} data-at={progress.at} data-stage={stage}>
              {me ? (
                <Avatar
                  src={me.avatar_url}
                  name={me.login}
                  alt=""
                  size={48}
                  shape="rounded"
                  tooltip={false}
                />
              ) : (
                <svg viewBox="0 0 44 44" width="44" height="44" aria-hidden="true">
                  <rect x="5" y="8" width="34" height="28" rx="5" fill="currentColor" />
                  <path d="M11 14.5h3M17 14.5h3" stroke="var(--lift-here)" strokeWidth="3" />
                  <path d="M11 22h22M11 28.5h13" stroke="var(--lift-here)" strokeWidth="3" />
                </svg>
              )}
            </div>
          )}
        </div>
        <div className={css.ground}>
          {progress && (
            <ol className={css.steps} aria-label="시작하기까지의 단계">
              {NAMES.map((name, i) => (
                <li key={name} aria-current={i === progress.at ? 'step' : undefined}>
                  <strong>{name}</strong>
                  <span>{progress.notes[i]}</span>
                  {i === 1 && progress.at === 1 && <i className={css.hold} aria-hidden="true" />}
                </li>
              ))}
            </ol>
          )}
        </div>
      </div>
    </>
  );
}
