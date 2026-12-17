package remote

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sena-1212/liftoff/internal/agent"
)

// 앱의 컨테이너가 하나일 때 서버가 보내는 명령의 종류, 순서, 대상 컨테이너는 이름 하나만 다루던 때와 같다.
// 기대값은 커밋 3f38473에서 이 시험을 돌려 얻은 것과 같다. 때에 따라 끼어드는 이미지 정리(prune)는 뺀다.
func TestRunnerCommandsForOneContainer(t *testing.T) {
	f := startRunner(t, func(r *Runner) { r.CheckInterval = time.Hour })
	app := f.app("blog")
	commands := func() []string {
		t.Helper()
		rows, err := f.st.Pool().Query(context.Background(), `
			SELECT kind || ' ' || COALESCE(payload->>'Container', payload->>'Name', payload->>'container',
			                               payload->>'inspect_container', payload->>'remove', '-')
			FROM commands WHERE app_id = $1 AND kind <> 'prune' ORDER BY created_at`, app.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	var want []string
	expect := func(what string, more ...string) {
		t.Helper()
		want = append(want, more...)
		// 남는 명령이 더 없는지 보도록 차례가 놓인 뒤에 비교한다.
		f.eventually(what, func() bool {
			return len(commands()) >= len(want) && f.query(`SELECT turn_holder IS NULL FROM apps WHERE id = $1`, app.ID)
		})
		if got := commands(); !slices.Equal(got, want) {
			t.Fatalf("%s: commands = %q\nwant %q", what, got, want)
		}
	}
	name := func(id int64) string { return fmt.Sprintf("liftoff-blog-%d", id) }
	deployed := func(status string) string {
		t.Helper()
		id := f.push(app)
		f.eventually("the deployment is "+status, func() bool { return f.status(id) == status })
		return name(id)
	}

	a := deployed("succeeded")
	expect("the first deployment", "build -", "start "+a, "switch "+a)

	b := deployed("succeeded")
	expect("the second deployment", "observe "+a, "build -", "start "+b, "switch "+b, "remove "+a)

	f.checkNow(app)
	expect("a check that sweeps", "observe "+b, `sweep ["`+a+`"]`)

	f.setContainer(b, agent.ContainerStopped)
	f.checkNow(app)
	expect("a check of a stopped container", "observe "+b, "restart "+b)

	f.agent.mu.Lock()
	delete(f.agent.targets, app.Name)
	f.agent.mu.Unlock()
	f.checkNow(app)
	expect("a check without a proxy target", "observe "+b, "register "+b)

	f.agent.mu.Lock()
	f.agent.loseSwitch = true
	f.agent.mu.Unlock()
	c := deployed("failed")
	// 확정한 뒤 바로 점검하고, 그 점검이 확정한 배포의 컨테이너를 정리한다.
	expect("an unconfirmed switch", "observe "+b, "build -", "start "+c, "switch "+c,
		"observe -", "abort "+c, "remove "+c, "observe "+b, `sweep ["`+c+`"]`)
}
