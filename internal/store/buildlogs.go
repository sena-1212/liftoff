package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	// LogRetention은 끝난 배포의 빌드 로그와 출력 끝부분을 보여 주는 기간이다. 지나면 바로 숨기고 정리에서 지운다.
	LogRetention = 30 * 24 * time.Hour
	// MaxBuildLogBytes는 한 배포의 로그(가린 뒤 단계 합계) 상한이다. 넘으면 앞부분을 줄 경계에서 지운다.
	MaxBuildLogBytes = 4 << 20
	// LogLateWindow는 배포가 끝난 뒤에도 남은 조각과 끝 표시를 받는 시간이다. 지나면 외부 빌더의 토큰도 쓸 수 없다.
	LogLateWindow = 2 * time.Minute
	// MaxBuildLogRead는 로그 조회 한 번에 돌려주는 본문의 상한이다. 조각 하나는 넘어도 돌려준다.
	MaxBuildLogRead = 1 << 20
	// pruneLogBatch는 로그 정리가 한 트랜잭션에서 다루는 배포 수다.
	pruneLogBatch = 1000
)

// BuildLogRef는 로그를 쓰는 빌드 시도다. 세대가 다른 시도의 조각은 버린다.
type BuildLogRef struct {
	DeploymentID int64
	Generation   int64
}

// LogAppend는 빌더가 보낸 조각 하나다. Body는 보내는 쪽이 가린 줄이고, 서버가 형식 규칙으로 한 번 더 가린다.
type LogAppend struct {
	Seq   int64
	Stage deploy.LogStage
	Body  []byte
	End   bool // 이 시도의 마지막 조각이다
}

// BuildLogState는 배포 상세가 보이는 로그 상태다.
type BuildLogState struct {
	BuildStageAt      *time.Time
	Ended             bool
	Gap               bool
	TrimmedBeforeLine int64
	// Missing은 받지 못한 부분이 있다는 뜻이다: 빠진 조각 번호가 있었거나, 배포가 끝나고 LogLateWindow가 지나도록
	// 끝 표시가 오지 않았다. 크기 상한으로 지운 앞부분(TrimmedBeforeLine)과는 다르다.
	Missing bool
}

// BuildLogChunk는 저장한 조각 하나다. Text는 줄바꿈으로 나눈 줄이며 끝에 줄바꿈이 없다.
type BuildLogChunk struct {
	Seq       int64
	Stage     deploy.LogStage
	FirstLine int64
	Text      string
}

// BuildLogPage는 로그 조회 한 번의 결과다. Next가 있으면 그 값 뒤를 이어 읽는다.
type BuildLogPage struct {
	Generation int64
	Chunks     []BuildLogChunk
	Next       *int64
	Complete   bool
}

// logsExpired는 보관 기간이 지났는지다. 상세·로그·토큰 API가 모두 이 판단을 쓴다.
func (s *Store) logsExpired(finishedAt, prunedAt *time.Time) bool {
	if prunedAt != nil {
		return true
	}
	if finishedAt == nil {
		return false
	}
	return !s.clockNow().Before(finishedAt.Add(LogRetention))
}

// clockNow는 시험 시계가 있으면 그 시각, 없으면 지금이다.
func (s *Store) clockNow() time.Time {
	if t := s.Now(); t != nil {
		return *t
	}
	return time.Now()
}

// hideExpiredOutput은 보관 기간이 지난 배포의 출력 끝부분(실패 사유 세부값과 실패 문구 속 출력)을 지운다.
func (s *Store) hideExpiredOutput(d *Deployment) {
	if !s.logsExpired(d.FinishedAt, d.LogsPrunedAt) {
		return
	}
	if d.ReasonDetail != nil && d.ReasonDetail.Output != "" {
		detail := *d.ReasonDetail
		detail.Output = ""
		d.ReasonDetail = &detail
	}
	if d.FailureReason != nil && d.FailureStage != nil && *d.FailureStage == string(deploy.StageBuild) {
		reason := withoutOutput(*d.FailureReason)
		d.FailureReason = &reason
	}
}

// withoutOutput은 "<명령> failed: <출력>" 꼴의 실패 문구에서 출력을 뺀다. 정리의 SQL(sqlWithoutOutput)과 같다.
func withoutOutput(reason string) string {
	if i := strings.Index(reason, "failed: "); i >= 0 {
		return reason[:i+len("failed")]
	}
	return reason
}

func sqlWithoutOutput(column string) string {
	return `CASE WHEN strpos(` + column + `, 'failed: ') > 0 THEN left(` + column + `, strpos(` + column + `, 'failed: ') + 5) ELSE ` + column + ` END`
}

func hashLogToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// StartBuildLog는 빌드 시도의 로그를 시작하고, 외부 빌더가 그 로그에 덧붙일 때 쓰는 새 토큰을 돌려준다(DB에는 해시만 둔다).
// 더 새 세대면 앞 시도의 조각을 지우고 바꾼다. 같은 세대면 조각과 번호를 그대로 두고 토큰만 바꾼다.
// 이미 더 새 세대가 시작했으면 빈 토큰을 돌려준다.
func (s *Store) StartBuildLog(ctx context.Context, tx pgx.Tx, deploymentID, generation int64) (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(random[:])
	hash := hashLogToken(token)
	tag, err := tx.Exec(ctx, `INSERT INTO build_logs (deployment_id, generation, token_hash) VALUES ($1, $2, $3)
		ON CONFLICT (deployment_id) DO NOTHING`, deploymentID, generation, hash)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 1 {
		return token, nil
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT generation FROM build_logs WHERE deployment_id = $1 FOR UPDATE`, deploymentID).Scan(&current); err != nil {
		return "", err
	}
	switch {
	case current > generation:
		return "", nil
	case current == generation:
		_, err = tx.Exec(ctx, `UPDATE build_logs SET token_hash = $2 WHERE deployment_id = $1`, deploymentID, hash)
		return token, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM build_log_chunks WHERE deployment_id = $1`, deploymentID); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE build_logs SET generation = $2, token_hash = $3, build_stage_at = NULL, next_seq = 1, next_line = 1,
		bytes = 0, trimmed_before_line = 0, in_key = false, ended_seq = NULL, gap = false WHERE deployment_id = $1`,
		deploymentID, generation, hash)
	return token, err
}

// AppendBuildLog는 조각을 덧붙인다. 세대가 다르거나, 배포가 끝난 지 LogLateWindow가 지났거나, 보관 기간이 지났으면
// 버리고 false를 돌려준다. 이미 받은 번호면 버리고 true를 돌려준다(다시 보낼 필요가 없다).
// 로그 행만 잠그고 배포 행은 잠그지 않으므로 배포의 결과 기록과 겹쳐도 서로 기다리지 않는다.
func (s *Store) AppendBuildLog(ctx context.Context, ref BuildLogRef, a LogAppend) (bool, error) {
	return s.appendBuildLog(ctx, `l.deployment_id = $1 AND l.generation = $2`, a, deploy.Secrets{}, ref.DeploymentID, ref.Generation)
}

// AppendBuildLogByToken은 외부 빌더의 토큰으로 시도를 찾아 덧붙인다. 토큰이 없거나 만료됐으면 false다.
func (s *Store) AppendBuildLogByToken(ctx context.Context, token string, a LogAppend) (bool, error) {
	if token == "" {
		return false, nil
	}
	// 빌드 출력에 토큰이나 그 인코딩이 나와도 저장하지 않는다.
	var secrets deploy.Secrets
	secrets.Add(token)
	return s.appendBuildLog(ctx, `l.token_hash = $1`, a, secrets, hashLogToken(token))
}

func (s *Store) appendBuildLog(ctx context.Context, match string, a LogAppend, secrets deploy.Secrets, args ...any) (bool, error) {
	if a.Seq < 1 || !a.Stage.Valid() {
		return false, errors.New("store: invalid build log chunk")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var (
		deploymentID, nextSeq, nextLine, size int64
		inKey, ended, late, pruned            bool
	)
	args = append(args, LogLateWindow.Seconds(), s.Now())
	n := len(args)
	err = tx.QueryRow(ctx, `
		SELECT l.deployment_id, l.next_seq, l.next_line, l.bytes, l.in_key, l.ended_seq IS NOT NULL,
		       coalesce(d.finished_at <= coalesce($`+strconv.Itoa(n)+`::timestamptz, now()) - make_interval(secs => $`+strconv.Itoa(n-1)+`), false),
		       d.logs_pruned_at IS NOT NULL
		FROM build_logs l JOIN deployments d ON d.id = l.deployment_id
		WHERE `+match+` FOR UPDATE OF l`, args...).Scan(&deploymentID, &nextSeq, &nextLine, &size, &inKey, &ended, &late, &pruned)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if late || pruned || (ended && a.Seq >= nextSeq) {
		return false, nil
	}
	if a.Seq < nextSeq {
		return true, nil
	}

	// 보내는 쪽이 모르는 형식 규칙의 값이 있을 수 있어 서버도 가린다. 개인 키 상태는 앞 조각에서 잇는다.
	var body strings.Builder
	lines := 0
	stream := deploy.NewLogStream(secrets, func(line string) {
		body.WriteString(line)
		body.WriteByte('\n')
		lines++
	})
	stream.SetInKey(inKey)
	_, _ = stream.Write(a.Body)
	stream.Flush()
	if lines > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO build_log_chunks (deployment_id, seq, stage, first_line, line_count, body)
			VALUES ($1, $2, $3, $4, $5, $6)`, deploymentID, a.Seq, string(a.Stage), nextLine, lines, body.String()); err != nil {
			return false, err
		}
	}
	size += int64(body.Len())
	trimmed, size, err := trimBuildLog(ctx, tx, deploymentID, size)
	if err != nil {
		return false, err
	}
	var endedSeq *int64
	if a.End {
		endedSeq = &a.Seq
	}
	if _, err := tx.Exec(ctx, `
		UPDATE build_logs SET next_seq = $2 + 1, next_line = next_line + $3, bytes = $4, in_key = $5,
		    gap = gap OR $2 > next_seq, ended_seq = coalesce($6, ended_seq),
		    trimmed_before_line = greatest(trimmed_before_line, $7),
		    build_stage_at = coalesce(build_stage_at, CASE WHEN $8 = 'build' THEN coalesce($9::timestamptz, now()) END)
		WHERE deployment_id = $1`,
		deploymentID, a.Seq, lines, size, stream.InKey(), endedSeq, trimmed, string(a.Stage), s.Now()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// trimBuildLog는 합계가 MaxBuildLogBytes를 넘으면 가장 오래된 조각부터 줄 경계로 지운다. 남은 첫 줄 번호(지운 것이
// 없으면 0)와 지운 뒤의 합계를 돌려준다. 줄 번호는 원래 번호를 그대로 둔다.
func trimBuildLog(ctx context.Context, tx pgx.Tx, deploymentID, size int64) (int64, int64, error) {
	var trimmed int64
	for size > MaxBuildLogBytes {
		var seq, firstLine int64
		var lines int
		var body string
		err := tx.QueryRow(ctx, `SELECT seq, first_line, line_count, body FROM build_log_chunks
			WHERE deployment_id = $1 ORDER BY seq LIMIT 1`, deploymentID).Scan(&seq, &firstLine, &lines, &body)
		if err != nil {
			return 0, 0, err
		}
		excess := size - MaxBuildLogBytes
		if int64(len(body)) <= excess {
			if _, err := tx.Exec(ctx, `DELETE FROM build_log_chunks WHERE deployment_id = $1 AND seq = $2`, deploymentID, seq); err != nil {
				return 0, 0, err
			}
			size -= int64(len(body))
			trimmed = firstLine + int64(lines)
			continue
		}
		cut, dropped := 0, 0
		for int64(cut) < excess {
			cut += strings.IndexByte(body[cut:], '\n') + 1
			dropped++
		}
		if cut == len(body) {
			// 줄 경계까지 지우면 남는 줄이 없다. 빈 조각을 남기면 다음 조각과 줄 번호가 겹친다.
			if _, err := tx.Exec(ctx, `DELETE FROM build_log_chunks WHERE deployment_id = $1 AND seq = $2`, deploymentID, seq); err != nil {
				return 0, 0, err
			}
			size -= int64(cut)
			trimmed = firstLine + int64(lines)
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE build_log_chunks SET body = $3, first_line = first_line + $4, line_count = line_count - $4
			WHERE deployment_id = $1 AND seq = $2`, deploymentID, seq, body[cut:], dropped); err != nil {
			return 0, 0, err
		}
		size -= int64(cut)
		trimmed = firstLine + int64(dropped)
	}
	return trimmed, size, nil
}

// AgentBuildLog는 머신의 빌드 명령이 쓰는 로그 시도를 찾는다. 그 머신의 빌드 명령이 아니면 ErrNotFound,
// 무효가 된 명령이면 void가 true다.
func (s *Store) AgentBuildLog(ctx context.Context, machineID int64, commandID string) (ref BuildLogRef, void bool, err error) {
	var deploymentID *int64
	err = s.pool.QueryRow(ctx, `SELECT deployment_id, generation, status = 'void' FROM commands
		WHERE id = $1 AND machine_id = $2 AND kind = 'build'`, commandID, machineID).Scan(&deploymentID, &ref.Generation, &void)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && deploymentID == nil) {
		return BuildLogRef{}, false, ErrNotFound
	}
	if err != nil {
		return BuildLogRef{}, false, err
	}
	ref.DeploymentID = *deploymentID
	return ref, void, nil
}

// ReadBuildLog는 주인의 배포 로그에서 afterSeq 뒤의 조각을 MaxBuildLogRead까지 읽는다. 접근 규칙은 GetUserDeployment와 같다.
// 보관 기간이 지났으면 조각 없이 끝났다고 돌려준다.
func (s *Store) ReadBuildLog(ctx context.Context, owner, id, afterSeq int64) (BuildLogPage, error) {
	var page BuildLogPage
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	var (
		finishedAt, prunedAt *time.Time
		generation           *int64
		ended, late          bool
	)
	err = tx.QueryRow(ctx, `
		SELECT d.finished_at, d.logs_pruned_at, l.generation, l.ended_seq IS NOT NULL,
		       coalesce(d.finished_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $4), false)
		FROM deployments d JOIN apps a ON a.id = d.app_id LEFT JOIN build_logs l ON l.deployment_id = d.id
		WHERE a.owner_id = $1 AND a.delete_finished_at IS NULL AND d.id = $2`,
		owner, id, s.Now(), LogLateWindow.Seconds()).Scan(&finishedAt, &prunedAt, &generation, &ended, &late)
	if errors.Is(err, pgx.ErrNoRows) {
		return page, ErrNotFound
	}
	if err != nil {
		return page, err
	}
	page.Chunks = []BuildLogChunk{}
	if s.logsExpired(finishedAt, prunedAt) {
		page.Complete = true
		return page, nil
	}
	if generation != nil {
		page.Generation = *generation
		rows, err := tx.Query(ctx, `SELECT seq, stage, first_line, body FROM build_log_chunks
			WHERE deployment_id = $1 AND seq > $2 ORDER BY seq`, id, afterSeq)
		if err != nil {
			return page, err
		}
		size := 0
		for rows.Next() {
			if size >= MaxBuildLogRead {
				next := page.Chunks[len(page.Chunks)-1].Seq
				page.Next = &next
				break
			}
			var c BuildLogChunk
			var body string
			if err := rows.Scan(&c.Seq, &c.Stage, &c.FirstLine, &body); err != nil {
				rows.Close()
				return page, err
			}
			c.Text = strings.TrimSuffix(body, "\n")
			size += len(body)
			page.Chunks = append(page.Chunks, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return page, err
		}
	}
	page.Complete = page.Next == nil && finishedAt != nil && (generation == nil || ended || late)
	return page, nil
}

// PruneBuildLogs는 끝난 지 LogRetention이 지난 배포의 로그와 출력 끝부분(실패 사유 세부값, 빌드 단계 실패 문구와 그 배포
// 빌드 명령의 출력)을 지우고 지운 배포 수를 돌려준다. 배포 기록·결과·사유 코드·빌드 시간 사용량은 그대로 둔다.
// pruneLogBatch건씩 트랜잭션마다 지우고 남은 대상이 없을 때까지 되풀이한다. 서버 여러 대가 함께 불러도 잠금을 잡은
// 한 대만 지우고, 잡지 못한 쪽은 기다리지 않고 ran=false로 돌아온다.
func (s *Store) PruneBuildLogs(ctx context.Context) (pruned int64, ran bool, err error) {
	for {
		n, ok, err := s.pruneBuildLogBatch(ctx)
		pruned += n
		ran = ran || ok
		if err != nil || !ok || n < pruneLogBatch {
			return pruned, ran, err
		}
	}
}

func (s *Store) pruneBuildLogBatch(ctx context.Context) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	// 잠금 키는 테이블의 OID다. 같은 DB의 다른 스키마(시험)와 겹치지 않는다.
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock('build_logs'::regclass::oid::bigint)`).Scan(&locked); err != nil || !locked {
		return 0, false, err
	}
	// 지울 본문이 많으면 요청 처리용 제한 시간(15초)을 넘을 수 있다. 이 트랜잭션만 늘린다.
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '5min'`); err != nil {
		return 0, false, err
	}
	rows, err := tx.Query(ctx, `SELECT id FROM deployments
		WHERE logs_pruned_at IS NULL AND finished_at <= coalesce($1::timestamptz, now()) - make_interval(secs => $2)
		ORDER BY finished_at LIMIT $3`, s.Now(), LogRetention.Seconds(), pruneLogBatch)
	if err != nil {
		return 0, false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return 0, true, err
	}
	for _, q := range []string{
		// 로그를 지운 뒤에도 진행 단계가 바뀌지 않게 단계를 정하는 값은 남긴다.
		`UPDATE deployments d SET pruned_log = true, pruned_build_stage_at = l.build_stage_at
		FROM build_logs l WHERE l.deployment_id = d.id AND d.id = ANY($1)`,
		`DELETE FROM build_log_chunks WHERE deployment_id = ANY($1)`,
		`DELETE FROM build_logs WHERE deployment_id = ANY($1)`,
		`UPDATE deployments SET logs_pruned_at = coalesce($2::timestamptz, now()),
		    reason_detail = CASE WHEN jsonb_typeof(reason_detail) = 'object' THEN reason_detail - 'output' ELSE reason_detail END,
		    failure_reason = CASE WHEN failure_stage = 'build' THEN ` + sqlWithoutOutput("failure_reason") + ` ELSE failure_reason END
		WHERE id = ANY($1)`,
		`UPDATE commands SET reason = ` + sqlWithoutOutput("reason") + `,
		    result = CASE WHEN jsonb_typeof(result -> 'detail') = 'object' THEN result #- '{detail,output}' ELSE result END
		WHERE deployment_id = ANY($1) AND kind = 'build'`,
	} {
		args := []any{ids}
		if strings.Contains(q, "$2") {
			args = append(args, s.Now())
		}
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			return 0, false, err
		}
	}
	return int64(len(ids)), true, tx.Commit(ctx)
}

// BuildLogTail은 끝까지 받은 로그에서 마지막 head 줄(빌더가 명령마다 쓰는 머리 줄) 뒤 출력의 끝 deploy.LogSummaryBytes를
// 실패 요약 꼴(앞이 잘렸으면 ..., 출력이 없으면 (no output))로 돌려준다. 저장한 줄은 이미 가렸으므로 그대로 보여도 된다.
// 다른 세대이거나, 끝 표시가 없거나, 빠진 조각이 있으면 false다.
func (s *Store) BuildLogTail(ctx context.Context, deploymentID, generation int64, head string) (string, bool, error) {
	var complete bool
	var trimmed int64
	err := s.pool.QueryRow(ctx, `SELECT ended_seq IS NOT NULL AND NOT gap, trimmed_before_line FROM build_logs
		WHERE deployment_id = $1 AND generation = $2`, deploymentID, generation).Scan(&complete, &trimmed)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !complete) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	rows, err := s.pool.Query(ctx, `SELECT body FROM build_log_chunks WHERE deployment_id = $1 ORDER BY seq DESC`, deploymentID)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	// 끝에서부터 요약과 머리 줄이 들어갈 만큼만 읽는다.
	var text string
	more := false
	for rows.Next() {
		if len(text) > deploy.LogSummaryBytes+len(head)+1 {
			more = true
			break
		}
		var body string
		if err := rows.Scan(&body); err != nil {
			return "", false, err
		}
		text = body + text
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	rows.Close()
	truncated := more || trimmed > 0
	if i := strings.LastIndex("\n"+text, "\n"+head+"\n"); i >= 0 {
		text, truncated = text[i+len(head)+1:], false
	}
	if len(text) > deploy.LogSummaryBytes {
		text, truncated = text[len(text)-deploy.LogSummaryBytes:], true
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
	}
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "(no output)", true, nil
	case truncated:
		return "..." + text, true, nil
	}
	return text, true, nil
}
