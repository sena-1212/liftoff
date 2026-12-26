// 배포의 결과·시작 방식·이유를 화면 문구로 바꾼다.

import type {
  App,
  Deployment,
  DeploymentStatus,
  DeploymentTrigger,
  Me,
  Reason,
  StageName,
  Usage,
} from './api';
import { deploymentStatus } from './status';

export const TRIGGER: Record<DeploymentTrigger, string> = {
  push: '자동 배포',
  app_create: '첫 배포',
  deploy_latest: '최신 커밋 배포',
  redeploy: '다시 배포',
  rollback: '롤백',
  auto_deploy_resume: '자동 배포 재개',
  restore: '관리자 재개',
  env_change: '환경 변수 변경',
};

const dateTime = new Intl.DateTimeFormat('ko-KR', {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
});

export const formatTime = (iso: string): string => dateTime.format(new Date(iso));

// 자정이 "오전 12:00"으로 보이지 않게 24시간제를 쓴다.
const resetTime = new Intl.DateTimeFormat('ko-KR', {
  month: 'short',
  day: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
});

export const formatResetTime = (iso: string): string => resetTime.format(new Date(iso));

const day = new Intl.DateTimeFormat('ko-KR', { month: 'short', day: 'numeric' });

export const formatDay = (iso: string): string => day.format(new Date(iso));

// "어제" 대신 "1일 전"처럼 숫자로 통일한다.
const relative = new Intl.RelativeTimeFormat('ko', { numeric: 'always' });
const UNITS = [
  ['year', 31_536_000],
  ['month', 2_592_000],
  ['day', 86_400],
  ['hour', 3600],
  ['minute', 60],
] as const;

/** `now` 기준의 "8분 전". 1분이 안 됐거나 기기의 시계가 늦으면 "방금"이다. */
export function relativeTime(iso: string, now: number): string {
  const seconds = (now - Date.parse(iso)) / 1000;
  const found = UNITS.find(([, size]) => seconds >= size);
  if (!found) return '방금';
  const [unit, size] = found;
  return relative.format(-Math.floor(seconds / size), unit);
}

const MESSAGE_LIMIT = 72;

/** 커밋 메시지의 첫 줄. 이모지가 잘리지 않게 글자 단위로 줄인다. */
export function commitSummary(message: string | undefined): string {
  const characters = [...((message ?? '').split(/\r?\n/)[0] ?? '')];
  return characters.length > MESSAGE_LIMIT
    ? `${characters.slice(0, MESSAGE_LIMIT).join('')}…`
    : characters.join('');
}

const STAGE: Record<StageName, string> = {
  source: '소스 가져오기',
  build: '빌드',
  deploy: '배포',
};

/** 단계 이름. 서버가 먼저 출시돼 화면이 모르는 단계면 "기타"다. */
export const stageName = (name: StageName): string =>
  Object.hasOwn(STAGE, name) ? STAGE[name] : '기타';

export const noCommit = (status: DeploymentStatus): string =>
  deploymentStatus(status).inProgress ? '커밋 정하는 중' : '커밋 없음';

/** 끝난 배포에 걸린 시간. 끝나지 않았거나 시작하지 않았으면 null이다. */
export function elapsed({
  status,
  started_at: started,
  finished_at: finished,
}: Pick<Deployment, 'status' | 'started_at' | 'finished_at'>): string | null {
  if (deploymentStatus(status).inProgress || !started || !finished) return null;
  return between(started, finished);
}

/** 진행 중인 배포가 시작한 시각. 확인 중이거나 다시 시도를 기다려도 처음 시작한 때부터 센다. */
export const runningSince = ({
  status,
  started_at: started,
}: Pick<Deployment, 'status' | 'started_at'>): string | null =>
  (deploymentStatus(status).isMoving && started) || null;

/** 시작해서 `now`까지 지난 시간. */
export const sinceStart = (started: string, now: number): string =>
  duration(Math.max(0, Math.floor((now - Date.parse(started)) / 1000)));

export const between = (started: string, finished: string): string =>
  duration(Math.max(0, Math.round((Date.parse(finished) - Date.parse(started)) / 1000)));

export const isExhausted = (usage: Usage | undefined): boolean =>
  usage !== undefined && usage.used_minutes >= usage.limit_minutes;

/** 배포를 요청할 수 없는 까닭. */
export type DeployBlock = 'taken_down' | 'deleting' | 'revoked' | 'exhausted';

/** 까닭이 겹치면 사용자가 먼저 풀어야 하는 것을 고른다. */
export function deployBlock(
  app: Pick<App, 'state'>,
  me: Me,
  usage: Usage | undefined,
): DeployBlock | null {
  if (app.state === 'taking_down' || app.state === 'down') return 'taken_down';
  if (app.state === 'deleting') return 'deleting';
  if (!me.admin && me.status !== 'approved') return 'revoked';
  return isExhausted(usage) ? 'exhausted' : null;
}

/** 다음에 할 일을 정하는 데 필요한 화면의 상태. */
export interface ReasonContext {
  block: DeployBlock | null;
  canDeployLatest: boolean;
  canRedeploy: boolean;
  usage: Usage | undefined;
  serving?: string;
}

export interface ReasonText {
  title: string;
  body?: string;
  checks?: string[];
  output?: string;
}

type AppInfo = Pick<
  App,
  'branch' | 'port' | 'health_path' | 'serving' | 'serving_version' | 'state'
>;

interface Source {
  app: AppInfo;
  detail: NonNullable<Reason['detail']>;
  context: ReasonContext | undefined;
}

const NOT_RESTARTED = '건너뛴 배포는 자동으로 다시 시작되지 않습니다.';

const exhaustedNotice = (resetAt: string) =>
  `${formatResetTime(resetAt)}에 초기화됩니다. ${NOT_RESTARTED}`;

/** 기록의 초기화 시각은 지난 주기 것일 수 있어 지금 상태로 안내한다. */
function exhaustedBody(resetAt: string | undefined, context: ReasonContext | undefined) {
  if (!context) return resetAt && exhaustedNotice(resetAt);
  const now = '지금은 빌드 시간이 남아 있습니다.';
  if (context.canRedeploy) return `${now} 다시 배포하려면 ${REDEPLOY}`;
  if (context.canDeployLatest)
    return `${now} 배포하려면 앱 화면에서 ‘최신 커밋 배포’를 눌러 주세요.`;
  return NOT_RESTARTED;
}

const REDEPLOY = '위의 ‘다시 배포’를 눌러 주세요.';

/** 다시 배포하라는 안내. 지금 누를 수 있는 것만 말한다. */
function retry(context: ReasonContext | undefined): string | undefined {
  if (context?.canRedeploy) return `잠시 후 ${REDEPLOY}`;
  if (context?.canDeployLatest) return '잠시 후 앱 화면에서 ‘최신 커밋 배포’를 눌러 주세요.';
  if (context?.block === 'exhausted') return '빌드 시간이 초기화된 뒤 다시 배포해 주세요.';
  return undefined;
}

function duration(seconds: number): string {
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (!minutes) return `${rest}초`;
  return rest ? `${minutes}분 ${rest}초` : `${minutes}분`;
}

const REASONS: Record<string, (source: Source) => ReasonText> = {
  // Dockerfile 없이 배포할 수 있기 전의 기록이다. 서버나 에이전트를 그 전 버전으로 되돌린 동안에도 생긴다.
  dockerfile_missing: ({ context }) => ({
    title: 'Dockerfile이 없어 배포하지 못했습니다',
    body: `지금은 Dockerfile 없이도 배포할 수 있습니다.${
      context?.canRedeploy ? ` 다시 배포하려면 ${REDEPLOY}` : ''
    }`,
  }),
  build_method_missing: () => ({
    title: '빌드 방법을 찾지 못했습니다',
    body: '저장소 루트에 package.json, requirements.txt 같은 언어 파일이나 Dockerfile을 추가한 뒤 푸시해 주세요.',
  }),
  // 변수를 추가하면 보이는 ‘지금 배포’는 서비스 중인 커밋을 배포하므로 누를 버튼을 이름으로 말한다.
  start_command_missing: ({ context }) => ({
    title: '시작 명령을 찾지 못했습니다',
    body: `Variables에 RAILPACK_START_CMD로 시작 명령을 추가한 뒤 ${
      context?.canRedeploy
        ? REDEPLOY
        : context?.canDeployLatest
          ? '앱 화면에서 ‘최신 커밋 배포’를 눌러 주세요.'
          : '다시 배포해 주세요.'
    } Node.js 앱은 package.json의 start 스크립트에 적고 푸시해도 됩니다.`,
  }),
  build_failed: ({ detail }) => ({
    title: '빌드에 실패했습니다',
    body: detail.output
      ? '아래 빌드 로그에서 원인을 확인하고, 고친 뒤 푸시해 주세요.'
      : '코드와 빌드 설정을 확인하고, 고친 뒤 푸시해 주세요.',
    output: detail.output,
  }),
  build_timeout: ({ detail }) => ({
    title: '빌드 제한 시간을 초과했습니다',
    body: `${
      detail.timeout_seconds
        ? `빌드는 ${duration(detail.timeout_seconds)} 안에 끝나야 합니다. `
        : ''
    }빌드 시간이 줄도록 고친 뒤 푸시해 주세요.`,
  }),
  start_failed: () => ({
    title: '앱을 시작하지 못했습니다',
    body: '시작 명령을 확인해 주세요. Dockerfile이 있으면 CMD 또는 ENTRYPOINT에 적은 명령입니다.',
  }),
  health_failed: ({ app, detail, context }) => ({
    title: '준비 확인에 실패했습니다',
    // 일시 중지·삭제한 앱은 응답하지 않으므로 서비스 여부를 말하지 않는다.
    body:
      app.state !== 'active'
        ? undefined
        : app.serving
          ? context?.serving
            ? undefined
            : '이전 버전은 계속 서비스 중입니다.'
          : app.serving_version
            ? undefined
            : '앱은 아직 서비스되지 않습니다.',
    checks: [
      `앱이 ${detail.port ?? app.port} 포트(PORT 환경 변수)에서 요청을 받는지`,
      '앱이 localhost가 아닌 0.0.0.0 주소로 실행되는지',
      `준비 확인 경로(${detail.path ?? app.health_path})가 200번대로 정상 응답하는지`,
      '앱이 시작 중에 종료되지 않는지',
    ],
  }),
  branch_missing: ({ app }) => ({
    title: '브랜치를 찾을 수 없습니다',
    body: `GitHub에 ${app.branch} 브랜치가 있는지 확인해 주세요. 브랜치를 다시 푸시하면 배포합니다.`,
  }),
  owner_not_approved: () => ({
    title: '승인이 취소되어 배포하지 않았습니다',
    body: '관리자에게 문의해 주세요.',
  }),
  access_lost: () => ({
    title: '저장소에 접근할 수 없습니다',
    body: 'GitHub에서 Liftoff가 이 저장소에 접근할 수 있는지 확인해 주세요.',
  }),
  owner_access_lost: () => ({
    title: '저장소 권한이 없어 배포하지 않았습니다',
    body: '앱을 만든 GitHub 계정에 이 저장소를 읽을 권한이 없습니다. 권한을 되찾으면 다음 푸시부터 배포합니다.',
  }),
  // 비공개 저장소를 지원하기 전의 배포 기록에만 있다.
  repo_private: () => ({
    title: '당시에는 비공개 저장소를 지원하지 않아 배포하지 못했습니다',
    body: '지금은 비공개 저장소도 배포할 수 있습니다.',
  }),
  github_unavailable: ({ context }) => ({
    title: 'GitHub를 확인하지 못했습니다',
    body: retry(context),
  }),
  build_minutes_exhausted: ({ detail, context }) => ({
    title: '빌드 시간이 없어 배포하지 않았습니다',
    body: exhaustedBody(detail.reset_at, context),
  }),
  taken_down: () => ({ title: '앱이 일시 중지되어 배포하지 않았습니다' }),
  deleting: () => ({ title: '앱을 삭제하고 있어 배포하지 않았습니다' }),
  superseded: () => ({ title: '새 배포 요청이 있어 건너뛰었습니다' }),
  already_serving: ({ context }) => ({
    title: '이미 서비스 중인 커밋입니다',
    body: context?.canRedeploy ? `같은 커밋을 다시 빌드하려면 ${REDEPLOY}` : undefined,
  }),
  auto_deploy_paused: ({ context }) => {
    const resume = '자동 배포를 다시 켜려면 관리자에게 문의해 주세요.';
    const now =
      context?.block === 'exhausted' && context.usage
        ? `빌드 시간을 모두 썼습니다. ${formatResetTime(context.usage.reset_at)}에 초기화됩니다.`
        : context?.canDeployLatest
          ? '앱 화면의 ‘최신 커밋 배포’로 지금 배포할 수 있습니다.'
          : undefined;
    return {
      title: '자동 배포가 중지되어 건너뛰었습니다',
      body: now ? `${now} ${resume}` : resume,
    };
  },
  rollback_superseded: () => ({ title: '롤백 요청이 있어 이 배포를 취소했습니다' }),
  wait_github: () => ({
    title: 'GitHub 확인을 기다리는 중입니다',
    body: '확인되면 자동으로 시작합니다.',
  }),
  wait_build_slot: () => ({
    title: '다른 앱의 빌드가 끝나기를 기다리는 중입니다',
    body: '빌드가 끝나면 자동으로 시작합니다.',
  }),
  wait_liftoff: () => ({
    title: 'Liftoff 서버 문제로 대기 중입니다',
    body: '해결되면 자동으로 진행됩니다.',
  }),
  liftoff: ({ context }) => ({
    title: 'Liftoff 서버 문제로 배포하지 못했습니다',
    body: retry(context),
  }),
};

/**
 * 배포의 이유. 보일 것이 없으면 null이다.
 * 모르는 코드면 대기와 실패는 Liftoff 쪽 문제로 알리고, 나머지는 결과만 보인다.
 */
export function reasonText(
  app: AppInfo,
  { status, reason }: Pick<Deployment, 'status' | 'reason'>,
  context?: ReasonContext,
): ReasonText | null {
  if (status === 'running' || status === 'succeeded') return null;
  const isWaiting = status === 'queued' || status === 'verifying';
  if (isWaiting && !reason) return null;
  let code = reason && Object.hasOwn(REASONS, reason.code) ? reason.code : undefined;
  if (isWaiting && (!code || code === 'liftoff')) code = 'wait_liftoff';
  if (status === 'failed') code ??= 'liftoff';
  const text = code ? REASONS[code]?.({ app, detail: reason?.detail ?? {}, context }) : undefined;
  if (!text) return null;
  if (status !== 'failed' || !context?.serving) return text;
  return { ...text, body: [context.serving, text.body].filter(Boolean).join(' ') };
}
