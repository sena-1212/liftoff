import { InfoTip } from '@astryxdesign/core/InfoTip';
import { kindOf } from './envText';

/** 이 종류에 무엇을 넣는지. */
export function KindTip({ secret }: { secret: boolean }) {
  const { name, about } = kindOf(secret);
  return <InfoTip label={`${name} 정보`} content={about} />;
}
