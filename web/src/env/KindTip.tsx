import { InfoTip } from '@astryxdesign/core/InfoTip';
import css from './Env.module.css';
import { kindOf } from './envText';

/** 이 종류에 무엇을 넣고, 빌드에서는 어떻게 쓰는지. */
export function KindTip({ secret }: { secret: boolean }) {
  const { name, about, inBuild, buildNote } = kindOf(secret);
  return (
    <InfoTip
      label={`${name} 정보`}
      content={
        <>
          {about} 빌드에서도 쓸 수 있습니다. 저장소에 Dockerfile이 있으면 Dockerfile에{' '}
          <code className={css.inBuild}>{inBuild}</code>을 적어 주세요. {buildNote}
        </>
      }
    />
  );
}
