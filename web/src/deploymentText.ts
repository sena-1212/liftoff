// 배포의 결과·시작 방식·이유를 화면 문구로 바꾸는 곳. 앱 목록과 앱 화면이 함께 쓴다.
// 서버의 이유 코드가 바뀌면 여기만 고친다.

import type {
  App,
  Deployment,
  DeploymentStatus,
  DeploymentTrigger,
  Me,
  Reason,
  StageName,
  StageStatus,
  Usage,
} from './api';

export const STATUS: Record<
  DeploymentStatus,
  { label: string; tone: 'ok' | 'waiting' | 'off' | 'error' }
> = {
  queued: { label: '대기 중', tone: 'waiting' },
  running: { label: '배포 중', tone: 'waiting' },
  verifying: { label: '확인 중', tone: 'waiting' },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  skipped: { label: '건너뜀', tone: 'off' },
  canceled: { label: '취소됨', tone: 'off' },
};

export const TRIGGER: Record<DeploymentTrigger, string> = {
  push: 'push',
  app_create: '첫 배포',
  deploy_latest: '최신 커밋 배포',
  redeploy: '다시 배포',
  rollback: '롤백',
  auto_deploy_resume: '자동 배포 재개',
  restore: '관리자 재개',
};

const dateTime = new Intl.DateTimeFormat('ko-KR', {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
});

export const formatTime = (iso: string): string => dateTime.format(new Date(iso));

// 초기화 시각은 자정이라, "오전 12:00"으로 헷갈리지 않게 24시간제로 보인다.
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

// "어제·지난달" 대신 "1일 전·1개월 전"처럼 숫자로 통일한다.
const relative = new Intl.RelativeTimeFormat('ko', { numeric: 'always' });
const UNITS = [
  ['year', 31_536_000],
  ['month', 2_592_000],
  ['day', 86_400],
  ['hour', 3600],
  ['minute', 60],
] as const;

/**
 * `now`를 기준으로 "8분 전", "3시간 전", "2일 전"처럼 보인다. 1분이 안 됐거나 기기의 시계가 늦으면 "방금"이다.
 */
export function relativeTime(iso: string, now: number): string {
  const seconds = (now - Date.parse(iso)) / 1000;
  const found = UNITS.find(([, size]) => seconds >= size);
  if (!found) return '방금';
  const [unit, size] = found;
  return relative.format(-Math.floor(seconds / size), unit);
}

const MESSAGE_LIMIT = 72;

/** 커밋 메시지의 첫 줄. 길면 잘라 …를 붙인다. 이모지가 반으로 잘리지 않게 글자 단위로 센다. */
export function commitSummary(message: string | undefined): string {
  const characters = [...((message ?? '').split(/\r?\n/)[0] ?? '')];
  return characters.length > MESSAGE_LIMIT
    ? `${characters.slice(0, MESSAGE_LIMIT).join('')}…`
    : characters.join('');
}

export const STAGE: Record<StageName, string> = {
  source: '소스 가져오기',
  build: '빌드',
  deploy: '배포',
};

export const STAGE_STATUS: Record<
  StageStatus,
  { label: string; tone: 'ok' | 'waiting' | 'off' | 'error' }
> = {
  waiting: { label: '대기', tone: 'off' },
  running: { label: '진행 중', tone: 'waiting' },
  verifying: { label: '확인 중', tone: 'waiting' },
  succeeded: { label: '성공', tone: 'ok' },
  failed: { label: '실패', tone: 'error' },
  canceled: { label: '취소', tone: 'off' },
  skipped: { label: '건너뜀', tone: 'off' },
};

const IN_PROGRESS = new Set<DeploymentStatus>(['queued', 'running', 'verifying']);

/** 커밋이 없는 배포의 커밋 자리. 끝난 배포는 커밋이 더 정해지지 않는다. */
export const noCommit = (status: DeploymentStatus): string =>
  IN_PROGRESS.has(status) ? '커밋 정하는 중' : '커밋 없음';

/** 끝난 배포에 걸린 시간. 끝나지 않았거나 시작하지 않았으면 null이다. */
export function elapsed({
  status,
  started_at: started,
  finished_at: finished,
}: Pick<Deployment, 'status' | 'started_at' | 'finished_at'>): string | null {
  if (IN_PROGRESS.has(status) || !started || !finished) return null;
  return between(started, finished);
}

/** 두 시각 사이에 걸린 시간. */
export const between = (started: string, finished: string): string =>
  duration(Math.max(0, Math.round((Date.parse(finished) - Date.parse(started)) / 1000)));

export const isExhausted = (usage: Usage | undefined): boolean =>
  usage !== undefined && usage.used_minutes >= usage.limit_minutes;

/** 배포를 요청할 수 없는 까닭. */
export type DeployBlock = 'taken_down' | 'deleting' | 'revoked' | 'exhausted';

/** 여러 까닭이 겹치면 사용자가 먼저 풀어야 하는 것을 고른다. 관리자는 승인 상태와 상관없이 요청한다. */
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

/** 다음에 할 일을 정하는 데 필요한 화면의 상태. 목록은 요약만 쓰므로 넘기지 않는다. */
export interface ReasonContext {
  block: DeployBlock | null;
  canDeployLatest: boolean;
  canRedeploy: boolean;
  usage: Usage | undefined;
  /** 실패한 배포에 덧붙이는, 지금 서비스 중인 버전 안내. */
  serving?: string;
}

export interface ReasonText {
  /** 목록에도 보이는 한 줄 요약. */
  title: string;
  body?: string;
  /** 하나씩 확인할 것. */
  checks?: string[];
  /** 빌드 출력의 끝부분. */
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

/** 기록의 초기화 시각은 지난달 것일 수 있어, 앱 화면에서는 지금 상태로 안내한다. 이번 달 초기화 시각은 소진 안내에 있다. */
function exhaustedBody(resetAt: string | undefined, context: ReasonContext | undefined) {
  if (!context) return resetAt && exhaustedNotice(resetAt);
  const now = '지금은 빌드 시간이 남아 있습니다.';
  if (context.canRedeploy) return `${now} 다시 배포하려면 ${REDEPLOY}`;
  if (context.canDeployLatest)
    return `${now} 배포하려면 앱 화면에서 ‘최신 커밋 배포’를 눌러 주세요.`;
  return NOT_RESTARTED;
}

// 이유를 보이는 배포 상세에서 ‘다시 배포’는 제목 옆에 있고, ‘최신 커밋 배포’는 앱 화면에 있다.
const REDEPLOY = '위의 ‘다시 배포’를 눌러 주세요.';

/** 다시 배포하라는 안내. 지금 누를 수 있는 것만 말한다. 커밋 없이 끝난 배포는 최신 커밋을 권한다. */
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
  dockerfile_missing: () => ({
    title: 'Dockerfile이 없습니다',
    body: '저장소 루트에 Dockerfile을 추가한 뒤 push해 주세요.',
  }),
  build_failed: ({ detail }) => ({
    title: '빌드에 실패했습니다',
    body: detail.output
      ? '아래 빌드 로그에서 원인을 확인하고, 고친 뒤 push해 주세요.'
      : '코드와 Dockerfile을 확인하고, 고친 뒤 push해 주세요.',
    output: detail.output,
  }),
  build_timeout: ({ detail }) => ({
    title: '빌드 제한 시간을 초과했습니다',
    body: `${
      detail.timeout_seconds
        ? `빌드는 ${duration(detail.timeout_seconds)} 안에 끝나야 합니다. `
        : ''
    }빌드 시간이 줄도록 Dockerfile을 고친 뒤 push해 주세요.`,
  }),
  start_failed: () => ({
    title: '컨테이너를 시작하지 못했습니다',
    body: 'Dockerfile의 CMD 또는 ENTRYPOINT에 적은 시작 명령을 확인해 주세요.',
  }),
  health_failed: ({ app, detail, context }) => ({
    title: '준비 확인에 실패했습니다',
    // 일시 중지·삭제한 앱은 응답하지 않으므로 서비스 여부를 말하지 않는다.
    body:
      app.state !== 'active'
        ? undefined
        : app.serving
          ? // 어느 버전인지 알려 줄 수 있으면 그 안내가 대신한다.
            context?.serving
            ? undefined
            : '서비스 중이던 버전은 계속 응답합니다.'
          : app.serving_version
            ? undefined
            : '앱은 아직 서비스되지 않습니다.',
    checks: [
      `앱이 0.0.0.0의 ${detail.port ?? app.port} 포트(PORT 환경 변수)에서 요청을 받는지`,
      `준비 확인 경로(${detail.path ?? app.health_path})가 2xx로 응답하는지`,
      '앱이 시작 중에 종료되지 않는지',
    ],
  }),
  branch_missing: ({ app }) => ({
    title: '브랜치를 찾을 수 없습니다',
    body: `GitHub에 ${app.branch} 브랜치가 있는지 확인해 주세요. 브랜치를 다시 push하면 배포합니다.`,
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
    body: '앱을 만든 GitHub 계정에 이 저장소를 읽을 권한이 없습니다. 권한을 되찾으면 다음 push부터 배포합니다.',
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
        ? `이번 달 빌드 시간을 모두 썼습니다. ${formatResetTime(context.usage.reset_at)}에 초기화됩니다.`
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
 * 배포의 이유. 보일 것이 없으면 null이다. 코드가 없거나 모르는 코드면, 대기와 실패는
 * Liftoff 쪽 문제로 알리고 건너뜀·취소는 결과만 보인다.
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
