package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/store/storetest"
)

// 2단계까지의 서버가 남길 수 있는 데이터(같은 앱의 대기 중 자동 배포 여러 건, machine_id가 빈 앱,
// 임대 없이 잡힌 작업 차례, 인증 없이 적힌 에이전트 연결 기록)가 있어도 그 뒤의 마이그레이션이 적용된다.
// 자동 배포는 마지막 것만 대기로 남고, 빈 machine_id는 기본 머신으로 채워지고, 잡혀 있던 차례는 만료된 것으로 보고, 에이전트는 연결되지 않은 것으로 본다.
func TestMigrateOverStepTwoData(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	var appID int64
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, turn_holder)
		VALUES ('blog', '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'), 'old-server')
		RETURNING id`).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `INSERT INTO machines (name, agent_instance_id, agent_seen_at) VALUES ('edge', 'old-agent', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `
		INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES
		($1, 'a', 'auto', 'queued'), ($1, 'b', 'auto', 'queued'), ($1, 'c', 'redeploy', 'queued'), ($1, 'd', 'auto', 'queued')`,
		appID); err != nil {
		t.Fatal(err)
	}
	var revertedID int64
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port)
		VALUES ('reverted', '/repos/reverted', '/repos/reverted', 'main', '/up', 80)
		RETURNING id`).Scan(&revertedID); err != nil {
		t.Fatal(err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate over step-two data: %v", err)
	}
	rows, err := st.Pool().Query(ctx, `SELECT commit_sha, status, finished_at IS NOT NULL FROM deployments WHERE app_id = $1 ORDER BY id`, appID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]string{"a": "skipped", "b": "skipped", "c": "queued", "d": "queued"}
	for rows.Next() {
		var sha, status string
		var finished bool
		if err := rows.Scan(&sha, &status, &finished); err != nil {
			t.Fatal(err)
		}
		if status != want[sha] || finished != (status == "skipped") {
			t.Fatalf("deployment %s: status %s, finished %v; want %s", sha, status, finished, want[sha])
		}
		delete(want, sha)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("deployments missing after the migration: %v", want)
	}
	var filled bool
	if err := st.Pool().QueryRow(ctx, `
		SELECT machine_id = (SELECT id FROM machines WHERE name = 'default') FROM apps WHERE id = $1`, revertedID).Scan(&filled); err != nil || !filled {
		t.Fatalf("the app registered without machine_id is not on the default machine after the migration: %v, %v", filled, err)
	}
	var expired bool
	if err := st.Pool().QueryRow(ctx, `SELECT turn_expires_at <= now() FROM apps WHERE id = $1`, appID).Scan(&expired); err != nil || !expired {
		t.Fatalf("the turn held without a lease is not expired after the migration: %v, %v", expired, err)
	}
	var connected int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM machines WHERE agent_instance_id IS NOT NULL OR agent_seen_at IS NOT NULL`).Scan(&connected); err != nil || connected != 0 {
		t.Fatalf("%d machines still look connected by an agent that never authenticated (%v)", connected, err)
	}
}

// 3단계 마이그레이션 뒤 앞 단계의 코드로 되돌린 동안 같은 앱의 대기 중 자동 배포가 다시 여러 건 쌓였어도
// 4단계 마이그레이션이 적용된다. 자동 배포는 마지막 것만 대기로 남고, 그 뒤로는 대기 중 자동 배포를 둘 둘 수 없다.
func TestMigrateOverQueuedAutosAfterStepThree(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 3); err != nil {
		t.Fatal(err)
	}
	var appID int64
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id)
		VALUES ('blog', '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'))
		RETURNING id`).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `
		INSERT INTO deployments (app_id, commit_sha, kind, status, waiting_reason) VALUES
		($1, 'a', 'auto', 'queued', 'agent offline'), ($1, 'b', 'auto', 'queued', 'agent offline'),
		($1, 'c', 'redeploy', 'queued', 'agent offline'), ($1, 'd', 'auto', 'queued', 'agent offline')`,
		appID); err != nil {
		t.Fatal(err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate over queued auto deployments: %v", err)
	}
	rows, err := st.Pool().Query(ctx, `SELECT commit_sha, status, finished_at IS NOT NULL, waiting_reason IS NOT NULL FROM deployments WHERE app_id = $1 ORDER BY id`, appID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]string{"a": "skipped", "b": "skipped", "c": "queued", "d": "queued"}
	for rows.Next() {
		var sha, status string
		var finished, waiting bool
		if err := rows.Scan(&sha, &status, &finished, &waiting); err != nil {
			t.Fatal(err)
		}
		// 건너뜀으로 바뀐 기록에는 종료 시각이 생기고 대기 사유가 지워진다. 대기로 남은 기록은 그대로다.
		if status != want[sha] || finished != (status == "skipped") || waiting != (status == "queued") {
			t.Fatalf("deployment %s: status %s, finished %v, waiting reason kept %v; want %s", sha, status, finished, waiting, want[sha])
		}
		delete(want, sha)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("deployments missing after the migration: %v", want)
	}
	_, err = st.Pool().Exec(ctx, `INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'e', 'auto', 'queued')`, appID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("a second queued auto deployment of the same app: err %v, want a unique violation (23505)", err)
	}
}

// 0010을 적용해도 있던 기록과, 새 열을 모르는 옛 서버가 만드는 기록은 에이전트가 빌드하는 것으로 남는다. 되돌리면 열이 없어진다.
func TestMigrateExternalBuild(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 9); err != nil {
		t.Fatal(err)
	}
	var appID int64
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id)
		VALUES ('blog', '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'))
		RETURNING id`).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO deployments (app_id, commit_sha, kind, status) VALUES ($1, 'a', 'redeploy', 'queued')`
	if _, err := st.Pool().Exec(ctx, insert, appID); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateTo(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, insert, appID); err != nil {
		t.Fatal(err)
	}
	var agentBuilds int
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM deployments WHERE agent_build`).Scan(&agentBuilds); err != nil || agentBuilds != 2 {
		t.Fatalf("%d deployments are built by the agent (%v), want 2", agentBuilds, err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 9); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	var columns, deployments int
	if err := st.Pool().QueryRow(ctx, `
		SELECT (SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'deployments' AND column_name = 'agent_build'),
		       (SELECT count(*) FROM deployments)`).Scan(&columns, &deployments); err != nil || columns != 0 || deployments != 2 {
		t.Fatalf("after migrating down: %d agent_build columns, %d deployments (%v); want 0 and 2", columns, deployments, err)
	}
}

// 구버전이나 A가 기한 없이 넘긴 명령을 B가 이어받는다. 확인 여부를 알 수 없으므로 다시 넘기지 않고 결과는 받으며,
// 보고가 끊기면 침묵 한도 뒤 유실로 판정한다. B가 넘긴 명령은 확인 기한이 지나면 다시 넘긴다.
func TestMigrateCommandAck(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	clock := storetest.Freeze(st)
	ctx := t.Context()
	if err := st.MigrateTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	var app, machine int64
	if err := st.Pool().QueryRow(ctx, `INSERT INTO apps(name,repo_url,repo_key,branch,health_path,port,machine_id)
 VALUES('blog','/blog','/blog','main','/',80,(SELECT id FROM machines WHERE name='default'))
 RETURNING id,machine_id`).Scan(&app, &machine); err != nil {
		t.Fatal(err)
	}
	legacyDelivery := func() string {
		t.Helper()
		var id string
		if err := st.Pool().QueryRow(ctx, `INSERT INTO commands(machine_id,app_id,generation,kind,payload,status,agent_instance_id,delivered_at,reported_at)
  VALUES($1,$2,1,'start','{}','delivered','agent',$3,$3) RETURNING id::text`, machine, app, clock.Now()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, lost := legacyDelivery(), legacyDelivery()
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- st.Migrate(ctx) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	q := queue.New(st, "B")
	const ackWait = 2 * time.Second // 기본 침묵 한도에서 수신 확인을 기다리는 시간(queue의 ackLease: min(2초, CommandSilence/2))
	poll := func(running []string, want string) {
		t.Helper()
		got, err := q.Poll(ctx, machine, "agent", running, nil)
		if err != nil || (want == "" && len(got) != 0) || (want != "" && (len(got) != 1 || got[0].ID != want)) {
			t.Fatalf("poll = %+v, %v, want %q", got, err, want)
		}
	}
	poll(nil, "")
	clock.Advance(ackWait)
	poll(nil, "") // 기한이 없는 기존 전달 건은 시간이 지나도 다시 넘기지 않는다.
	poll([]string{old}, "")
	var id string
	if err := st.Pool().QueryRow(ctx, `INSERT INTO commands(machine_id,app_id,generation,kind,payload)
 VALUES($1,$2,1,'observe','{}') RETURNING id::text`, machine, app).Scan(&id); err != nil {
		t.Fatal(err)
	}
	poll(nil, id)
	poll(nil, "") // B의 최초 전달은 기한까지 확인을 기다린다.
	clock.Advance(ackWait)
	poll(nil, id)
	poll([]string{id}, "")
	clock.Advance(ackWait)
	poll(nil, "")
	if ok, err := q.FinishCommand(ctx, machine, old, "agent", queue.OutcomeOK, "", nil); err != nil || !ok {
		t.Fatalf("result of a command delivered before the upgrade = %v, %v", ok, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if cmd, err := q.WaitCommand(waitCtx, old); err != nil || cmd.Status != queue.CommandFinished {
		t.Fatalf("WaitCommand(reported) = %s, %v, want finished", cmd.Status, err)
	}
	clock.Advance(q.CommandSilence)
	if _, err := q.WaitCommand(waitCtx, lost); !errors.Is(err, queue.ErrAgentLost) {
		t.Fatalf("WaitCommand(never reported) = %v, want ErrAgentLost", err)
	}
	poll(nil, "")
	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	legacyDelivery()
}

// CREATE INDEX CONCURRENTLY가 끝난 뒤 적용 기록을 쓰기 전에 중단돼도 재시작만으로 복구한다.
func TestMigrateCommandIndexAfterInterruption(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx := t.Context()
	if err := st.MigrateTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, "CREATE INDEX CONCURRENTLY commands_unacked_idx ON commands (machine_id)"); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateTo(ctx, 16); err != nil {
		t.Fatalf("resume migration: %v", err)
	}
	if err := st.MigrateTo(ctx, 16); err != nil {
		t.Fatalf("restart: %v", err)
	}

	// 같은 테이블에 기대하는 정의를 만들어 PostgreSQL이 정규화한 컬럼 순서와 조건을 비교한다.
	if _, err := st.Pool().Exec(ctx, `
		CREATE INDEX expected_unacked_idx ON commands (machine_id, agent_instance_id, ack_deadline)
		WHERE status = 'delivered' AND granted_at IS NULL AND acknowledged IS NOT TRUE`); err != nil {
		t.Fatal(err)
	}
	var matches bool
	if err := st.Pool().QueryRow(ctx, `
		SELECT a.indisvalid AND a.indkey = e.indkey AND a.indnkeyatts = e.indnkeyatts
		  AND pg_get_expr(a.indpred, a.indrelid) IS NOT DISTINCT FROM pg_get_expr(e.indpred, e.indrelid)
		FROM pg_index a JOIN pg_index e ON a.indrelid = e.indrelid
		WHERE a.indexrelid = 'commands_unacked_idx'::regclass
		  AND e.indexrelid = 'expected_unacked_idx'::regclass`).Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if !matches {
		t.Fatal("recovered commands_unacked_idx is invalid or has the wrong keys or predicate")
	}
}

// 0017을 적용해도 있던 앱·배포·명령은 그대로이고 이름은 계속 하나만 쓴다(이 마이그레이션을 모르는 서버의 판정 포함).
// 되돌리면 복원 기록과 retire 명령을 이전 스키마가 받는 값으로 바꾼다. 삭제한 이름을 다시 쓴 뒤에는 되돌리지 못하고
// 아무것도 바뀌지 않는다.
func TestMigrateAppRemoval(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 16); err != nil {
		t.Fatal(err)
	}
	const insertApp = `
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, owner_id,
		                  github_repo_id, github_installation_id, repo_full_name)
		VALUES ($1, '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'), $2::bigint,
		        CASE WHEN $2::bigint IS NOT NULL THEN 5 END, CASE WHEN $2::bigint IS NOT NULL THEN 7 END,
		        CASE WHEN $2::bigint IS NOT NULL THEN 'o/r' END)
		RETURNING id`
	var userID, appID, operatorID, servingID int64
	if err := st.Pool().QueryRow(ctx, `INSERT INTO users (github_id, github_login, avatar_url) VALUES (1, 'owner', '') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, insertApp, "blog", userID).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, insertApp, "operator", nil).Scan(&operatorID); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `
		INSERT INTO deployments (app_id, commit_sha, kind, status, image) VALUES ($1, 'a', 'auto', 'succeeded', 'image-a') RETURNING id`,
		appID).Scan(&servingID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE apps SET serving_deployment_id = $2 WHERE id = $1`, appID, servingID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `INSERT INTO commands (machine_id, app_id, generation, kind, payload)
		SELECT machine_id, id, 1, 'observe', '{}' FROM apps WHERE id = $1`, appID); err != nil {
		t.Fatal(err)
	}

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate over step-16 data: %v", err)
	}
	apps, total, err := st.ListAllUserApps(ctx, store.AdminAppFilter{Limit: 10})
	if err != nil || total != 1 || len(apps) != 1 {
		t.Fatalf("user apps after the migration = %+v, total %d, %v", apps, total, err)
	}
	if a := apps[0]; a.ID != appID || a.State != store.AppActive || !a.Serving || a.Version != 0 || a.Takedown != nil || !a.CountsTowardLimit {
		t.Fatalf("user app after the migration = %+v, want active, serving and untouched", a)
	}
	// 이름은 계속 하나다. 이전 서버는 유일성 위반의 이름(apps_name_key)으로 판정한다.
	if _, err := st.CreateApp(ctx, store.NewApp{Name: "blog", RepoURL: "/r", RepoKey: "/r", Branch: "main", HealthPath: "/up", Port: 80}); !errors.Is(err, store.ErrAppNameTaken) {
		t.Fatalf("CreateApp with a used name = %v, want ErrAppNameTaken", err)
	}
	_, err = st.Pool().Exec(ctx, insertApp, "operator", nil)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "apps_name_key" {
		t.Fatalf("insert of a used name as the previous server does it = %v, want a unique violation of apps_name_key", err)
	}

	// 새 종류의 기록과 명령.
	if _, err := st.Pool().Exec(ctx, `
		INSERT INTO deployments (app_id, commit_sha, kind, status, image, source_deployment_id) VALUES
		($1, 'a', 'restore', 'queued', 'image-a', $2), ($1, 'a', 'restore', 'failed', 'image-a', $2)`, appID, servingID); err != nil {
		t.Fatalf("insert restore deployments: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `INSERT INTO commands (machine_id, app_id, generation, kind, payload)
		SELECT machine_id, id, 1, 'retire', '{}' FROM apps WHERE id = $1`, appID); err != nil {
		t.Fatalf("insert a retire command: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE apps SET taken_down_at = now(), takedown_reason = 'abuse', taken_down_by = $2,
		removal_version = 1, restore_deployment_id = $3 WHERE id = $1`, appID, userID, servingID); err != nil {
		t.Fatal(err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 16); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	var restores, queued, retires, columns int
	if err := st.Pool().QueryRow(ctx, `
		SELECT (SELECT count(*) FROM deployments WHERE kind = 'redeploy'),
		       (SELECT count(*) FROM deployments WHERE status = 'queued'),
		       (SELECT count(*) FROM commands WHERE kind = 'retire'),
		       (SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'apps'
		            AND column_name IN ('taken_down_at', 'deleted_at', 'delete_finished_at', 'removal_version'))`).Scan(
		&restores, &queued, &retires, &columns); err != nil {
		t.Fatal(err)
	}
	if restores != 2 || queued != 0 || retires != 0 || columns != 0 {
		t.Fatalf("after migrating down: %d restores kept as redeploy, %d queued, %d retire commands, %d new columns; want 2, 0, 0, 0",
			restores, queued, retires, columns)
	}
	_, err = st.Pool().Exec(ctx, insertApp, "blog", userID)
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "apps_name_key" {
		t.Fatalf("insert of a used name after migrating down = %v, want a unique violation of apps_name_key", err)
	}

	// 다시 올린 뒤 삭제한 이름을 다시 쓰면 같은 이름의 행이 둘이라 되돌릴 수 없다.
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE apps SET deleted_at = now(), offline_at = now(), delete_finished_at = now() WHERE id = $1`, appID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUserApp(ctx, store.UserApp{NewApp: store.NewApp{Name: "blog", RepoURL: "/r", RepoKey: "/r", Branch: "main", HealthPath: "/up", Port: 80},
		OwnerID: userID, RepoID: 1, InstallationID: 2, FullName: "o/r"}, "b", 3); err != nil {
		t.Fatalf("recreate the deleted name: %v", err)
	}
	if _, err := provider.DownTo(ctx, 16); err == nil {
		t.Fatal("migrating down with a reused name succeeded, want an error")
	}
	// 0018 이후는 따로 되돌려졌을 수 있어 최신 코드의 조회가 아니라 0017의 열과 행을 직접 본다.
	var rows, removalColumns int
	if err := st.Pool().QueryRow(ctx, `
		SELECT (SELECT count(*) FROM apps WHERE owner_id = $1 AND name = 'blog'),
		       (SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'apps'
		            AND column_name IN ('taken_down_at', 'deleted_at', 'delete_finished_at', 'removal_version'))`, userID).Scan(
		&rows, &removalColumns); err != nil || rows != 2 || removalColumns != 4 {
		t.Fatalf("after the failed down migration: %d apps named blog, %d removal columns, %v; want 2, 4 (0017 kept)", rows, removalColumns, err)
	}
}

// 7단위 기준 4: 비공개라서 배포가 막힌 앱은 올린 뒤 접근이 끊긴 것으로 남지 않고, 다른 까닭으로 끊긴 앱은 그대로다.
func TestMigratePrivateRepository(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 25); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `
		WITH owner AS (INSERT INTO users (github_id, github_login, avatar_url) VALUES (1, 'owner', '') RETURNING id)
		INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, owner_id,
		                  github_repo_id, github_installation_id, repo_full_name, access_lost_reason)
		SELECT name, '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'), owner.id, 5, 7, 'o/r', reason
		FROM owner, (VALUES ('private', 'private_repository'), ('removed', 'repository_removed'), ('fine', NULL)) AS v (name, reason)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var reasons string
	if err := st.Pool().QueryRow(ctx, `SELECT string_agg(name || '=' || coalesce(access_lost_reason, ''), ' ' ORDER BY name) FROM apps`).Scan(&reasons); err != nil {
		t.Fatal(err)
	}
	if reasons != "fine= private= removed=repository_removed" {
		t.Errorf("access lost reasons after the upgrade = %s", reasons)
	}
}

// 이전 버전이 빌드하던 배포가 있어도 0027이 적용되고, 되돌리면 배포 기록은 남는다.
func TestMigrateResumeBuild(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 26); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `
		WITH app AS (INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, generation, turn_holder, turn_expires_at)
		             VALUES ('blog', '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'), 3, 'old-server', now() - interval '1 minute')
		             RETURNING id)
		INSERT INTO deployments (app_id, commit_sha, kind, status, generation, started_at, build_started_at, external_build_id)
		SELECT id, 'a', 'redeploy', 'running', 3, now(), now(), 'build-1' FROM app`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE machines SET agent_instance_id = 'agent', agent_seen_at = now() + interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "new-server")
	q.SetExternalBuilds(true)
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil || turn.Resume == nil || turn.Resume.BuildID != "build-1" || turn.Resume.Job.BuildGeneration != 3 {
		t.Fatalf("claim after the upgrade = %+v, %v; want the running build resumed", turn, err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 26); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	var kept bool
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) = 1 FROM deployments WHERE external_build_id = 'build-1'`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the deployment is gone after migrating down (%v)", err)
	}
}

// 이전 버전이 컨테이너를 띄운 뒤 확인 중으로 남긴 배포를 0028을 적용한 서버가 이어가고, 되돌리면 배포 기록은 남는다.
func TestMigrateResumeSwitch(t *testing.T) {
	_, dsn := storetest.NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.MigrateTo(ctx, 27); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `
		WITH app AS (INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id, generation)
		             VALUES ('blog', '/repos/blog', '/repos/blog', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'), 3)
		             RETURNING id)
		INSERT INTO deployments (app_id, commit_sha, kind, status, generation, build_generation, started_at, image, completed_stage)
		SELECT id, 'a', 'redeploy', 'verifying', 3, 3, now(), 'image-1', 'start' FROM app`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE machines SET agent_instance_id = 'agent', agent_seen_at = now() + interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	q := queue.New(st, "new-server")
	turn, err := q.ClaimTurn(ctx, queue.ClaimFilter{Maintenance: true})
	if err != nil || turn == nil || turn.Purpose != queue.PurposeSettle {
		t.Fatalf("claim after the upgrade = %+v, %v; want a settle turn", turn, err)
	}
	u, err := q.Unsettled(ctx, *turn)
	if err != nil || u.Deployment == nil {
		t.Fatalf("unsettled = %+v, %v; want the verifying deployment", u, err)
	}
	if ok, err := q.Continue(ctx, *turn, u.Deployment.ID, deploy.StageStart, true); err != nil || !ok {
		t.Fatalf("continue = %v, %v", ok, err)
	}
	turn, err = q.ClaimTurn(ctx, queue.ClaimFilter{Work: true})
	if err != nil || turn == nil || turn.Resume == nil || turn.Resume.From != deploy.StageStart || turn.Resume.Job.Image != "image-1" {
		t.Fatalf("claim after continuing = %+v, %v; want the deployment resumed with its image", turn, err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 27); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	var kept bool
	if err := st.Pool().QueryRow(ctx, `SELECT count(*) = 1 FROM deployments WHERE image = 'image-1'`).Scan(&kept); err != nil || !kept {
		t.Fatalf("the deployment is gone after migrating down (%v)", err)
	}
}

// 0029를 적용하는 중에 중단돼도 다시 시작하면 색인이 모두 유효하고, 되돌리면 이전 색인만 남는다.
func TestMigrateCommandsIndexes(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx := t.Context()
	indexes := func() []string {
		t.Helper()
		rows, _ := st.Pool().Query(ctx, `SELECT indexrelid::regclass::text FROM pg_index
			WHERE indrelid = 'commands'::regclass AND indisvalid ORDER BY 1`)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	if err := st.MigrateTo(ctx, 28); err != nil {
		t.Fatal(err)
	}
	before := indexes()
	if _, err := st.Pool().Exec(ctx, "CREATE INDEX CONCURRENTLY commands_open_app_idx ON commands (kind)"); err != nil {
		t.Fatal(err)
	}
	if err := st.MigrateTo(ctx, 29); err != nil {
		t.Fatalf("resume migration: %v", err)
	}
	want := []string{"commands_check_finished_idx", "commands_of_deployment_idx", "commands_open_app_idx", "commands_open_machine_idx", "commands_pkey"}
	if got := indexes(); !slices.Equal(got, want) {
		t.Fatalf("indexes after 0029 = %v, want %v", got, want)
	}
	var key string
	if err := st.Pool().QueryRow(ctx, "SELECT pg_get_indexdef('commands_open_app_idx'::regclass, 1, true)").Scan(&key); err != nil || key != "app_id" {
		t.Fatalf("commands_open_app_idx key = %q, %v; want app_id", key, err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 28); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if got := indexes(); !slices.Equal(got, before) {
		t.Fatalf("indexes after migrating down = %v, want %v", got, before)
	}
}

// 0030~0032는 앱이 있는 DB에 더하기만 하고, 하나씩 표 하나만 바꾼다. 이전 버전이 앱을 만들고 지우는 문장은 그대로 되고, 되돌리면 열이 모두 전과 같다.
func TestMigrateStateReport(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx := t.Context()
	columns := func() []string {
		t.Helper()
		rows, _ := st.Pool().Query(ctx, `SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
			FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY 1`)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	insert := func(name string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id)
			VALUES ($1, '/r', '/r', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default'))`, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MigrateTo(ctx, 29); err != nil {
		t.Fatal(err)
	}
	insert("before")
	original := columns()
	indexed := func() (valid bool) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_index WHERE indrelid = 'apps'::regclass AND indisvalid
			AND pg_get_indexdef(indexrelid) LIKE '%(machine_id)')`).Scan(&valid); err != nil {
			t.Fatal(err)
		}
		return valid
	}
	if indexed() {
		t.Fatal("apps already has an index on machine_id")
	}
	steps := []struct {
		version int64
		app     string
		added   []string
	}{
		{30, "between", []string{"machines.report_instance_id", "machines.report_seq", "machines.report_skipped", "machines.report_window", "machines.reported_at", "machines.reports_until"}},
		{31, "after", []string{"apps.check_wanted"}},
		{32, "indexed", nil},
	}
	before := original
	for _, step := range steps {
		if err := st.MigrateTo(ctx, step.version); err != nil {
			t.Fatal(err)
		}
		after := columns()
		for _, column := range before {
			if !slices.Contains(after, column) {
				t.Errorf("%d changed %s", step.version, column)
			}
		}
		var added []string
		for _, column := range after {
			if !slices.Contains(before, column) {
				name, _, _ := strings.Cut(column, " ")
				added = append(added, name)
			}
		}
		slices.Sort(added)
		if !slices.Equal(added, step.added) {
			t.Errorf("%d added %v, want %v", step.version, added, step.added)
		}
		insert(step.app)
		before = after
	}
	if !indexed() {
		t.Error("0032 did not add a valid index on machine_id")
	}
	var wanted, reporting int
	if err := st.Pool().QueryRow(ctx, `SELECT (SELECT count(*) FROM apps WHERE check_wanted), (SELECT count(*) FROM machines WHERE reports_until IS NOT NULL)`).Scan(&wanted, &reporting); err != nil || wanted+reporting != 0 {
		t.Fatalf("%d apps to check and %d reporting machines after the upgrade, %v; want none", wanted, reporting, err)
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 29); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if got := columns(); !slices.Equal(got, original) || indexed() {
		t.Fatalf("columns after migrating down = %v, index on machine_id %t; want %v and no index", got, indexed(), original)
	}
}

// 0033~0037은 앱과 배포가 있는 DB에 더하기만 하고, 이전 버전이 앱과 배포를 만드는 문장은 그대로 된다. 되돌리면 열이 모두 전과 같고,
// 이전 버전이 모르는 환경 변수 변경은 다시 배포로, 커밋이 없는 대기 기록은 건너뜀으로 남는다.
func TestMigrateEnv(t *testing.T) {
	st, _ := storetest.NewEmpty(t)
	ctx := t.Context()
	columns := func() []string {
		t.Helper()
		rows, _ := st.Pool().Query(ctx, `SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
			FROM information_schema.columns WHERE table_schema = current_schema() ORDER BY 1`)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	insert := func(app, kind, status, sha string) error {
		_, err := st.Pool().Exec(ctx, `WITH a AS (INSERT INTO apps (name, repo_url, repo_key, branch, health_path, port, machine_id)
			VALUES ($1, '/r', '/r', 'main', '/up', 80, (SELECT id FROM machines WHERE name = 'default')) RETURNING id)
			INSERT INTO deployments (app_id, commit_sha, kind, status) SELECT id, $4, $2, $3 FROM a`, app, kind, status, sha)
		return err
	}
	if err := st.MigrateTo(ctx, 32); err != nil {
		t.Fatal(err)
	}
	if err := insert("v32", "restore", "queued", "a"); err != nil {
		t.Fatal(err)
	}
	original := columns()
	for version := int64(33); version <= 37; version++ {
		if err := st.MigrateTo(ctx, version); err != nil {
			t.Fatal(err)
		}
		if err := insert(fmt.Sprintf("v%d", version), "auto", "queued", "a"); err != nil {
			t.Fatalf("the previous version cannot add an app and a deployment at %d: %v", version, err)
		}
	}
	after := columns()
	for _, column := range original {
		if !slices.Contains(after, column) {
			t.Errorf("the upgrade changed %s", column)
		}
	}
	var valid, empty bool
	if err := st.Pool().QueryRow(ctx, `SELECT (SELECT convalidated FROM pg_constraint WHERE conname = 'deployments_kind_check' AND conrelid = 'deployments'::regclass),
		NOT EXISTS (SELECT FROM deployments d JOIN apps a ON a.id = d.app_id WHERE d.env_version_id IS NOT NULL OR d.port IS NOT NULL OR a.env_version_id IS NOT NULL)`).Scan(&valid, &empty); err != nil || !valid || !empty {
		t.Fatalf("kind constraint valid = %v, existing rows without variables = %v, %v", valid, empty, err)
	}
	if err := insert("unknown", "surprise", "queued", "a"); err == nil {
		t.Error("the database accepts an unknown kind")
	}
	for app, record := range map[string][2]string{"waiting": {"queued", ""}, "pinned": {"queued", "a"}, "done": {"succeeded", "a"}} {
		if err := insert(app, "env_change", record[0], record[1]); err != nil {
			t.Fatal(err)
		}
	}

	db := st.MigrationDB()
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 32); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if got := columns(); !slices.Equal(got, original) {
		t.Fatalf("columns after migrating down = %v, want %v", got, original)
	}
	rows, _ := st.Pool().Query(ctx, `SELECT a.name || ' ' || d.kind || ' ' || d.status FROM deployments d JOIN apps a ON a.id = d.app_id WHERE a.name !~ '^v' ORDER BY 1`)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"done redeploy succeeded", "pinned redeploy queued", "waiting redeploy skipped"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("environment changes after migrating down = %v, %v; want %v", got, err, want)
	}
}
