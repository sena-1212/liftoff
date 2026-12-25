import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Link } from 'react-router';
import type { AppDetail } from '../api';
import { deploymentStatus } from '../status';

interface EnvUnappliedProps {
  app: AppDetail;
  canDeploy: boolean;
  isSending: boolean;
  /** 방금 배포를 요청했다가 거절된 이유. */
  refused: string | undefined;
  onDeploy: () => void;
}

/** 저장했지만 서비스 중인 버전에 적용되지 않은 환경 변수가 있다는 알림. */
export function EnvUnapplied({ app, canDeploy, isSending, refused, onDeploy }: EnvUnappliedProps) {
  const last = app.last_deployment;
  if (app.env_unapplied && app.env_deploying) {
    return (
      <Banner
        status="info"
        title="환경 변수를 적용하고 있습니다"
        description="끝나기 전까지는 이전 값을 사용합니다."
        endContent={
          last &&
          deploymentStatus(last.status).inProgress && (
            <Button label="진행 상황" size="sm" as={Link} href={`/deployments/${last.id}`} />
          )
        }
      />
    );
  }
  if (!app.env_unapplied && !refused) return null;
  const sha = app.serving_version?.commit_sha.slice(0, 7);
  const button = canDeploy && (
    <Button label="지금 배포" size="sm" isLoading={isSending} onClick={onDeploy} />
  );
  if (refused) {
    return (
      <div role="alert">
        <Banner
          status="warning"
          title="저장했지만 배포하지 못했습니다"
          description={refused}
          endContent={button}
        />
      </div>
    );
  }
  return (
    <Banner
      status="info"
      title="적용되지 않은 환경 변수가 있습니다"
      description={
        canDeploy
          ? `다음 배포부터 적용됩니다. 지금 배포하면 서비스 중인 커밋${sha ? `(${sha})` : ''}에 Secrets와 Variables를 모두 적용합니다.`
          : '다음 배포부터 적용됩니다.'
      }
      endContent={button}
    />
  );
}
