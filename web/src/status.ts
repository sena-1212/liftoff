// 배포·단계·앱의 상태를 화면에 어떻게 보이고, 진행 중으로 볼지 정한다.

import type { App, AppState, DeploymentStatus, StageStatus } from './api';

export type Tone = 'ok' | 'waiting' | 'off' | 'error';

interface StatusView {
  label: string;
  tone: Tone;
  /** 차례를 기다리는 것이 아니라 지금 처리하고 있다. */
  isMoving?: boolean;
}

/** `inProgress`면 결과가 나올 때까지 다시 읽는다. */
interface ProgressView extends StatusView {
  inProgress: boolean;
}

/** 서버가 먼저 출시돼 화면이 모르는 상태. 끝났는지 알 수 없어 계속 다시 읽는다. */
const UNKNOWN: ProgressView = { label: '알 수 없음', tone: 'off', inProgress: true };

const find = <K extends string, V extends StatusView>(
  views: Record<K, V>,
  status: K,
): V | ProgressView => (Object.hasOwn(views, status) ? views[status] : UNKNOWN);

const DEPLOYMENT: Record<DeploymentStatus, ProgressView> = {
  queued: { label: '대기 중', tone: 'waiting', inProgress: true },
  running: { label: '배포 중', tone: 'waiting', isMoving: true, inProgress: true },
  verifying: { label: '확인 중', tone: 'waiting', isMoving: true, inProgress: true },
  succeeded: { label: '성공', tone: 'ok', inProgress: false },
  failed: { label: '실패', tone: 'error', inProgress: false },
  skipped: { label: '건너뜀', tone: 'off', inProgress: false },
  canceled: { label: '취소됨', tone: 'off', inProgress: false },
};

export const deploymentStatus = (status: DeploymentStatus): ProgressView =>
  find(DEPLOYMENT, status);

const STAGE: Record<StageStatus, StatusView> = {
  waiting: { label: '대기 중', tone: 'off' },
  running: { label: '진행 중', tone: 'waiting', isMoving: true },
  verifying: { label: '확인 중', tone: 'waiting', isMoving: true },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  canceled: { label: '취소됨', tone: 'off' },
  skipped: { label: '건너뜀', tone: 'off' },
};

export const stageStatus = (status: StageStatus): StatusView => find(STAGE, status);

const APP: Record<Exclude<AppState, 'active'>, ProgressView> = {
  taking_down: { label: '일시 중지하는 중', tone: 'waiting', isMoving: true, inProgress: true },
  down: { label: '일시 중지됨', tone: 'off', inProgress: false },
  restoring: { label: '재개하는 중', tone: 'waiting', isMoving: true, inProgress: true },
  deleting: { label: '삭제 중', tone: 'waiting', isMoving: true, inProgress: true },
};

/** 앱의 상태. 처리 중이 아니면 주소에서 응답하는지를 보인다. */
export function appStatus(app: Pick<App, 'state' | 'serving' | 'service_state'>): ProgressView {
  if (app.state !== 'active') return find(APP, app.state);
  // 서비스한 적 없는 앱으로 보이지 않게 한다.
  if (app.service_state === 'checking') {
    return { label: '상태 확인 중', tone: 'waiting', inProgress: false };
  }
  return app.serving
    ? { label: '서비스 중', tone: 'ok', inProgress: false }
    : { label: '서비스 전', tone: 'off', inProgress: false };
}
