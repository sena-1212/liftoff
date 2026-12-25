import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { InfoTip } from '@astryxdesign/core/InfoTip';
import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router';
import type { AppDetail } from '../api';
import { StatusText } from '../components/StatusText';
import { deploymentStatus } from '../status';
import css from './Env.module.css';

interface EnvUnappliedProps {
  app: AppDetail;
  canDeploy: boolean;
  isSending: boolean;
  /** 방금 배포를 요청했다가 거절된 이유. */
  refused: string | undefined;
  onDeploy: () => void;
  /** Secrets와 Variables 탭이면 참. */
  isEnv: boolean;
}

/**
 * 저장했지만 서비스 중인 버전에 적용되지 않은 환경 변수가 있다는 알림.
 * 나타나거나 사라져도 아래가 밀리지 않게, 알릴 것이 없어도 자리를 둔다.
 */
export function EnvUnapplied(props: EnvUnappliedProps) {
  const { app, canDeploy, isSending, refused, onDeploy, isEnv } = props;
  const last = app.last_deployment;
  const isApplying = app.env_unapplied && app.env_deploying;
  const isWaiting = app.env_unapplied && !app.env_deploying;
  // 휴대폰의 Overview에서는 배포가 끝나 알림이 사라져도 보던 내용이 밀리지 않게 자리를 남긴다.
  const [wasShown, setShown] = useState(false);
  if (app.env_unapplied && !wasShown) setShown(true);
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // 누른 "지금 배포"가 사라지므로 초점을 알림으로 옮긴다.
    if (isApplying && document.activeElement === document.body) {
      box.current?.focus({ preventScroll: true });
    }
  }, [isApplying]);
  const sha = app.serving_version?.commit_sha.slice(0, 7);
  return (
    <>
      <div
        ref={box}
        tabIndex={-1}
        className={css.unapplied}
        data-above={isEnv || undefined}
        data-kept={wasShown || undefined}
      >
        <span role="status">
          {isApplying && (
            <StatusText tone="waiting" isMoving>
              환경 변수를 적용하고 있습니다
            </StatusText>
          )}
          {isWaiting && <StatusText tone="waiting">적용되지 않은 환경 변수가 있습니다</StatusText>}
        </span>
        {isWaiting && (
          <InfoTip
            label="환경 변수 적용 정보"
            content={`다음 배포부터 적용됩니다.${canDeploy ? ` ‘지금 배포’를 누르면 서비스 중인 커밋${sha ? `(${sha})` : ''}에 바로 적용합니다.` : ''}`}
          />
        )}
        {isWaiting && canDeploy && (
          <Button label="지금 배포" size="sm" isLoading={isSending} onClick={onDeploy} />
        )}
        {isApplying && last && deploymentStatus(last.status).inProgress && (
          <Button label="진행 상황" size="sm" as={Link} href={`/deployments/${last.id}`} />
        )}
      </div>
      {isWaiting && refused && (
        <div role="alert" className={css.refused}>
          <Banner status="warning" title="환경 변수를 적용하지 못했습니다" description={refused} />
        </div>
      )}
    </>
  );
}
