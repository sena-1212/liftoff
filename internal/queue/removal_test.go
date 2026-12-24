package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

// people은 관리자와 앱 주인을 만든다.
func (f *fixture) people() (admin, owner store.User) {
	f.t.Helper()
	for i, login := range []string{"admin", "owner"} {
		u, err := f.st.SignInUser(context.Background(), int64(i+1), login, "")
		if err != nil {
			f.t.Fatal(err)
		}
		if i == 0 {
			admin = u
		} else {
			owner = u
		}
	}
	return admin, owner
}

// userApp은 owner의 앱을 만든다. 저장소 ID는 앱마다 다르게 준다. 첫 배포가 대기 상태로 함께 생긴다.
func (f *fixture) userApp(name string, owner store.User) store.App {
	f.t.Helper()
	repo := f.n.Add(1) + 1000
	created, err := f.st.CreateUserApp(context.Background(), store.UserApp{
		NewApp:  store.NewApp{Name: name, RepoURL: "https://github.com/o/" + name, RepoKey: "github.com/o/" + name, Branch: "main", HealthPath: "/up", Port: 80},
		OwnerID: owner.ID, RepoID: repo, InstallationID: 7, FullName: "o/" + name,
	}, "first", 10, "first title")
	if err != nil {
		f.t.Fatal(err)
	}
	app, err := f.st.AppByName(context.Background(), name)
	if err != nil || app.ID != created.ID {
		f.t.Fatalf("AppByName(%s) = %+v, %v", name, app, err)
	}
	return app
}

// servingUserApp은 첫 배포가 성공해 서비스 중인 사용자 앱을 만들고 그 배포의 ID를 함께 돌려준다.
func (f *fixture) servingUserApp(name string, owner store.User) (store.App, int64) {
	f.t.Helper()
	app := f.userApp(name, owner)
	job := f.claim()
	if job == nil || job.AppID != app.ID {
		f.t.Fatalf("claim = %+v, want the first deployment of %s", job, name)
	}
	f.finish(*job, deploy.Succeeded)
	return app, job.DeploymentID
}

// pushUser는 사용자 앱의 저장소에 온 push를 접수한다.
func (f *fixture) pushUser(app store.App) []store.Deployment {
	f.t.Helper()
	n := f.n.Add(1)
	var repo int64
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT github_repo_id FROM apps WHERE id = $1`, app.ID).Scan(&repo); err != nil {
		f.t.Fatal(err)
	}
	created, err := f.st.CreateAutoDeployments(context.Background(), store.Push{
		RepoID: repo, Branch: "main", DeliveryID: fmt.Sprintf("d-%d", n), CommitSHA: fmt.Sprintf("sha-%d", n),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return created
}

// switchSent는 job이 이미지를 빌드해 컨테이너를 띄우고 전환 명령을 보내 허락받은 것으로 만든다. 전환 명령의 ID를 돌려준다.
func (f *fixture) switchSent(job queue.Job) string {
	f.t.Helper()
	res := deploy.Result{Image: image(job.DeploymentID), Containers: []string{deploy.ContainerName(job.AppName, job.DeploymentID)}}
	if err := f.q.StageCompleted(context.Background(), job, deploy.StageStart, res); err != nil {
		f.t.Fatal(err)
	}
	return f.grantSwitch(job, "proxy-1")
}

// commandDone은 에이전트(agent-1)가 명령의 성공을 알린 것으로 만든다.
func (f *fixture) commandDone(id string) {
	f.t.Helper()
	if ok, err := f.q.FinishCommand(context.Background(), f.machine(), id, "agent-1", queue.OutcomeOK, "", nil); err != nil || !ok {
		f.t.Fatalf("FinishCommand = %v, %v", ok, err)
	}
}

// removal은 앱 행의 일시 중지·삭제 열이다.
type removal struct {
	Down, Deleting, Offline, Finished, Wanted bool
	Version, Serving, RestoreID               int64
	Reason                                    string
}

func (f *fixture) removal(app store.App) removal {
	f.t.Helper()
	var r removal
	if err := f.st.Pool().QueryRow(context.Background(), `
		SELECT taken_down_at IS NOT NULL, deleted_at IS NOT NULL, offline_at IS NOT NULL, delete_finished_at IS NOT NULL,
		       restore_wanted, removal_version, COALESCE(serving_deployment_id, 0), COALESCE(restore_deployment_id, 0),
		       COALESCE(takedown_reason, '')
		FROM apps WHERE id = $1`, app.ID).Scan(&r.Down, &r.Deleting, &r.Offline, &r.Finished, &r.Wanted,
		&r.Version, &r.Serving, &r.RestoreID, &r.Reason); err != nil {
		f.t.Fatal(err)
	}
	return r
}

// recordsOf는 앱의 배포 기록을 "ID:종류:상태"로 오래된 것부터 늘어놓는다.
func (f *fixture) recordsOf(app store.App) []string {
	f.t.Helper()
	list, err := f.st.ListDeployments(context.Background(), app.ID, 0, 200)
	if err != nil {
		f.t.Fatal(err)
	}
	out := make([]string, 0, len(list))
	for _, d := range slices.Backward(list) {
		out = append(out, fmt.Sprintf("%d:%s:%s", d.ID, d.Kind, d.Status))
	}
	return out
}

func (f *fixture) takeDown(app store.App, admin store.User) {
	f.t.Helper()
	if err := f.q.TakeDown(context.Background(), app.ID, "abuse report", admin.ID, f.removal(app).Version); err != nil {
		f.t.Fatalf("take down %s: %v", app.Name, err)
	}
}

func (f *fixture) restore(app store.App) *int64 {
	f.t.Helper()
	id, err := f.q.Restore(context.Background(), app.ID, f.removal(app).Version)
	if err != nil {
		f.t.Fatalf("restore %s: %v", app.Name, err)
	}
	return id
}

// offlineTurn은 app의 offline 차례를 잡는다.
func (f *fixture) offlineTurn(app store.App) queue.Turn {
	f.t.Helper()
	turn := f.turn()
	if turn == nil || turn.AppID != app.ID || turn.Purpose != queue.PurposeOffline {
		f.t.Fatalf("turn = %+v, want an offline turn of %s", turn, app.Name)
	}
	return *turn
}

// goOffline은 Runner가 하듯 offline 차례에서 경로와 컨테이너를 지운 것으로 적고 차례를 놓는다.
func (f *fixture) goOffline(app store.App) {
	f.t.Helper()
	ctx := context.Background()
	turn := f.offlineTurn(app)
	if r, err := f.q.BeginOffline(ctx, turn); err != nil || !r.Wanted() {
		f.t.Fatalf("BeginOffline = %+v, %v", r, err)
	}
	if r, err := f.q.MarkOffline(ctx, turn); err != nil || !r.Offline {
		f.t.Fatalf("MarkOffline = %+v, %v", r, err)
	}
	f.releaseTurn(turn, time.Hour)
}

// 기준 13: 같은 앱의 일시 중지와 삭제를 두 서버에 동시에 보내면 먼저 앱 행을 잠근 쪽만 결정되고 다른 쪽은 규칙대로 거절된다.
// 삭제가 먼저면 재개도 삭제를 멈추지 않는다.
func TestTakeDownAndDeleteRace(t *testing.T) {
	for _, tc := range []struct {
		name        string
		deleteFirst bool
	}{{"take down first", false}, {"delete first", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			other := queue.New(f.st, "server-2")
			admin, owner := f.people()
			app, _ := f.servingUserApp("site", owner)
			var downErr, deleteErr error
			takeDown := func() { downErr = f.q.TakeDown(ctx, app.ID, "abuse report", admin.ID, 0) }
			remove := func() { deleteErr = other.Delete(ctx, app.ID, owner.ID) }
			if tc.deleteFirst {
				f.raceOnApp(app.ID, remove, takeDown)
			} else {
				f.raceOnApp(app.ID, takeDown, remove)
			}
			got := f.removal(app)
			if tc.deleteFirst {
				if deleteErr != nil || !errors.Is(downErr, queue.ErrDeleting) || !got.Deleting || got.Down || got.Version != 0 {
					t.Fatalf("delete = %v, take down = %v, app = %+v; want only the delete", deleteErr, downErr, got)
				}
				if _, err := f.q.Restore(ctx, app.ID, got.Version); !errors.Is(err, queue.ErrDeleting) {
					t.Fatalf("restore of a deleting app = %v, want ErrDeleting", err)
				}
				// 이미 삭제 중인 앱의 삭제는 바꾸는 것 없이 성공한다.
				if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil || f.removal(app) != got {
					t.Fatalf("second delete = %v, app = %+v; want no change from %+v", err, f.removal(app), got)
				}
				return
			}
			if downErr != nil || !errors.Is(deleteErr, queue.ErrTakenDown) || got.Deleting || !got.Down || got.Version != 1 {
				t.Fatalf("take down = %v, delete = %v, app = %+v; want only the take down", downErr, deleteErr, got)
			}
		})
	}
}

// 기준 14, 24: 이미 처리된 일시 중지·재개를 같은 version으로 다시 보내도 그 뒤에 처리된 요청의 결과를 되돌리지 않는다.
// 남의 앱과 토큰으로 등록한 앱에는 닿지 않고, 같은 이름으로 다시 만든 앱에 옛 앱 ID의 요청이 닿지 않는다.
func TestRemovalRequestsAreConditional(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	admin, owner := f.people()
	app, first := f.servingUserApp("site", owner)
	operatorApp := f.app("ops")

	if err := f.q.TakeDown(ctx, app.ID, "abuse report", admin.ID, 0); err != nil {
		t.Fatal(err)
	}
	if got := f.removal(app); !got.Down || got.Version != 1 || got.Reason != "abuse report" || got.RestoreID != first {
		t.Fatalf("after the take down: %+v", got)
	}
	// 응답을 잃고 다시 보낸 일시 중지는 거절된다. 일시 중지한 앱을 지금 version으로 또 일시 중지하는 것도 거절된다.
	if err := f.q.TakeDown(ctx, app.ID, "again", admin.ID, 0); !errors.Is(err, queue.ErrStale) {
		t.Fatalf("resent take down = %v, want ErrStale", err)
	}
	if err := f.q.TakeDown(ctx, app.ID, "again", admin.ID, 1); !errors.Is(err, queue.ErrTakenDown) {
		t.Fatalf("take down of a taken-down app = %v, want ErrTakenDown", err)
	}
	if _, err := f.q.Restore(ctx, app.ID, 0); !errors.Is(err, queue.ErrStale) {
		t.Fatalf("restore with an old version = %v, want ErrStale", err)
	}
	if err := f.q.Delete(ctx, app.ID, owner.ID); !errors.Is(err, queue.ErrTakenDown) {
		t.Fatalf("delete of a taken-down app = %v, want ErrTakenDown", err)
	}
	if got := f.removal(app); !got.Down || got.Deleting || got.Version != 1 || got.Reason != "abuse report" {
		t.Fatalf("rejected requests changed the app: %+v", got)
	}

	if _, err := f.q.Restore(ctx, app.ID, 1); err != nil {
		t.Fatal(err)
	}
	restored := f.removal(app)
	if restored.Down || restored.Version != 2 || restored.Reason != "" {
		t.Fatalf("after the restore: %+v", restored)
	}
	// 재개한 뒤에 도착한 옛 일시 중지와 옛 재개는 재개한 상태를 바꾸지 않는다. 일시 중지하지 않은 앱의 재개도 거절된다.
	for name, err := range map[string]error{
		"resent take down":                         f.q.TakeDown(ctx, app.ID, "abuse report", admin.ID, 0),
		"stale take down":                          f.q.TakeDown(ctx, app.ID, "abuse report", admin.ID, 1),
		"resent restore":                           func() error { _, err := f.q.Restore(ctx, app.ID, 1); return err }(),
		"restore of an app that is not taken down": func() error { _, err := f.q.Restore(ctx, app.ID, 2); return err }(),
	} {
		if !errors.Is(err, queue.ErrStale) {
			t.Fatalf("%s = %v, want ErrStale", name, err)
		}
	}
	if got := f.removal(app); got != restored {
		t.Fatalf("stale requests changed the app: %+v, want %+v", got, restored)
	}

	// 주인이 아닌 사용자의 삭제와 토큰으로 등록한 앱의 일시 중지·재개·삭제는 없는 앱과 같다.
	for name, err := range map[string]error{
		"delete by another user":       f.q.Delete(ctx, app.ID, admin.ID),
		"take down of an operator app": f.q.TakeDown(ctx, operatorApp.ID, "abuse report", admin.ID, 0),
		"restore of an operator app":   func() error { _, err := f.q.Restore(ctx, operatorApp.ID, 0); return err }(),
		"delete of an operator app":    f.q.Delete(ctx, operatorApp.ID, owner.ID),
		"delete of a missing app":      f.q.Delete(ctx, 1<<40, owner.ID),
	} {
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%s = %v, want ErrNotFound", name, err)
		}
	}
	if got := f.removal(app); got != restored {
		t.Fatalf("requests of another user changed the app: %+v, want %+v", got, restored)
	}

	// 삭제가 끝난 뒤 같은 주인이 같은 이름으로 다시 만든다. 옛 앱 ID로 온 요청은 새 앱을 바꾸지 않는다.
	f.finish(*f.claim(), deploy.Succeeded) // 재개할 때 대기시킨 복원
	if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	turn := f.offlineTurn(app)
	if err := f.q.FinishDelete(ctx, turn); !errors.Is(err, queue.ErrNotOffline) {
		t.Fatalf("FinishDelete before the app is offline = %v, want ErrNotOffline", err)
	}
	if _, err := f.q.BeginOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.MarkOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if err := f.q.FinishDelete(ctx, turn); err != nil {
		t.Fatal(err)
	}
	again := f.userApp("site", owner)
	if again.ID == app.ID {
		t.Fatal("the recreated app reused the ID of the deleted app")
	}
	before := f.removal(again)
	for name, err := range map[string]error{
		"delete":    f.q.Delete(ctx, app.ID, owner.ID),
		"take down": f.q.TakeDown(ctx, app.ID, "abuse report", admin.ID, f.removal(app).Version),
		"restore":   func() error { _, err := f.q.Restore(ctx, app.ID, f.removal(app).Version); return err }(),
		"redeploy":  func() error { _, _, err := f.q.RequestRedeploy(ctx, app.ID, first); return err }(),
	} {
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%s with the ID of the deleted app = %v, want ErrNotFound", name, err)
		}
	}
	if got := f.removal(again); got != before || len(f.recordsOf(again)) != 1 {
		t.Fatalf("requests for the deleted app changed the recreated app: %+v, records %v", got, f.recordsOf(again))
	}
	// 삭제가 끝난 앱은 차례 후보가 아니다. 새 앱의 첫 배포만 시작된다.
	if job := f.claim(); job == nil || job.AppID != again.ID {
		t.Fatalf("claim = %+v, want the first deployment of the recreated app", job)
	}
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v, want nothing: the deleted app has no turn", turn)
	}
}

// 기준 7, 8, 12: 일시 중지할 때 대기 중이던 배포는 건너뛰고, 일시 중지한 동안의 네 가지 요청과 push는 배포를 시작하지 못한다.
// 재개한 뒤에는 일시 중지 전 버전의 복원만 대기하고, 일시 중지한 동안의 push는 자동 배포 재개로도 배포되지 않는다.
func TestTakenDownAppRefusesDeployments(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	admin, owner := f.people()
	app, first := f.servingUserApp("site", owner)
	queued := f.pushUser(app)
	if len(queued) != 1 || queued[0].Status != store.StatusQueued {
		t.Fatalf("push before the take down = %+v", queued)
	}

	f.takeDown(app, admin)
	if d := f.deployment(app, queued[0].ID); d.Status != store.StatusSkipped || d.FailureReason == nil || *d.FailureReason != store.TakenDownSkipReason {
		t.Fatalf("deployment queued at the take down = %+v, want skipped with the reason", d)
	}
	before := f.snapshot(app)
	for name, err := range map[string]error{
		"deploy latest": func() error { _, _, err := f.q.RequestDeployLatest(ctx, app.ID); return err }(),
		"rollback":      func() error { _, err := f.q.RequestRollback(ctx, app.ID, first); return err }(),
		"resume":        func() error { _, err := f.q.ResumeAutoDeploy(ctx, app.ID, true); return err }(),
		"redeploy":      func() error { _, _, err := f.q.RequestRedeploy(ctx, app.ID, first); return err }(),
	} {
		if !errors.Is(err, queue.ErrTakenDown) {
			t.Fatalf("%s of a taken-down app = %v, want ErrTakenDown", name, err)
		}
	}
	if got := f.snapshot(app); got != before {
		t.Fatalf("rejected requests changed the app:\n got %s\nwant %s", got, before)
	}
	during := f.pushUser(app)
	if len(during) != 1 || during[0].Status != store.StatusSkipped {
		t.Fatalf("push while taken down = %+v, want one skipped record", during)
	}
	if job := f.claimWith(workOnly); job != nil {
		t.Fatalf("claimed %+v for work on a taken-down app", job)
	}
	f.goOffline(app)

	restoreID := f.restore(app)
	if restoreID == nil {
		t.Fatal("restore queued no deployment")
	}
	if got := f.removal(app); got.Down || !got.Wanted || got.Offline || got.RestoreID != first {
		t.Fatalf("after the restore: %+v", got)
	}
	// 일시 중지한 동안의 push는 자동 배포 재개 후보가 아니다. 최신 커밋 배포로 자동 배포를 재개해도 새 기록이 생기지 않는다.
	if created, err := f.q.ResumeAutoDeploy(ctx, app.ID, true); err != nil || created != nil {
		t.Fatalf("resume after the restore = %v, %v; want no deployment of the push received while taken down", created, err)
	}
	job := f.claim()
	if job == nil || job.DeploymentID != *restoreID || job.Kind != store.KindRestore || job.Image != image(first) {
		t.Fatalf("claim = %+v, want the restore %d with the image of deployment %d", job, *restoreID, first)
	}
	f.finish(*job, deploy.Succeeded)
	if got := f.removal(app); got.Serving != *restoreID || got.Wanted || got.RestoreID != 0 {
		t.Fatalf("after the restore succeeded: %+v", got)
	}
	if job := f.claim(); job != nil {
		t.Fatalf("claimed %+v, want nothing: pushes received while taken down are not deployed", job)
	}
	// 재개한 뒤의 push는 평소처럼 대기한다.
	if after := f.pushUser(app); len(after) != 1 || after[0].Status != store.StatusQueued {
		t.Fatalf("push after the restore = %+v, want a queued record", after)
	}
}

// 기준 7, 18: 빌드·시작 단계의 배포는 일시 중지와 삭제가 취소하고 세대를 올려 그 실행이 더는 명령을 만들지 못한다.
// 삭제 중인 앱은 네 가지 요청을 거절하고 push를 받지 않는다.
func TestRemovalCancelsDeploymentBeforeSwitch(t *testing.T) {
	for _, kind := range []string{"take down", "delete"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			admin, owner := f.people()
			app, first := f.servingUserApp("site", owner)
			f.pushUser(app)
			job := f.claim()
			if job == nil {
				t.Fatal("no job")
			}
			if _, err := f.q.CreateCommand(ctx, *job, queue.CommandBuild, map[string]string{}); err != nil {
				t.Fatal(err)
			}
			if err := f.st.RequestAccessCheck(ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
			want, reason := queue.ErrTakenDown, store.TakenDownSkipReason
			if kind == "delete" {
				want, reason = queue.ErrDeleting, queue.DeletedSkipReason
				if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				f.takeDown(app, admin)
			}
			if d := f.deployment(app, job.DeploymentID); d.Status != store.StatusCanceled || d.FailureReason == nil || *d.FailureReason != reason {
				t.Fatalf("running deployment = %+v, want canceled with the reason", d)
			}
			if _, err := f.q.CreateCommand(ctx, *job, queue.CommandStart, map[string]string{}); !errors.Is(err, queue.ErrLost) {
				t.Fatalf("command of the canceled run = %v, want ErrLost", err)
			}
			if err := f.q.Finish(ctx, *job, deploy.Result{Outcome: deploy.Succeeded, Image: "img"}); !errors.Is(err, queue.ErrLost) {
				t.Fatalf("finish of the canceled run = %v, want ErrLost", err)
			}
			if !f.query(`SELECT count(*) = 1 FROM commands WHERE app_id = $1 AND kind = 'build' AND status = 'void'`, app.ID) {
				t.Fatal("the build command of the canceled run is not void")
			}
			for name, err := range map[string]error{
				"deploy latest": func() error { _, _, err := f.q.RequestDeployLatest(ctx, app.ID); return err }(),
				"rollback":      func() error { _, err := f.q.RequestRollback(ctx, app.ID, first); return err }(),
				"resume":        func() error { _, err := f.q.ResumeAutoDeploy(ctx, app.ID, false); return err }(),
				"redeploy":      func() error { _, _, err := f.q.RequestRedeploy(ctx, app.ID, first); return err }(),
			} {
				if !errors.Is(err, want) {
					t.Fatalf("%s = %v, want %v", name, err, want)
				}
			}
			if kind == "delete" {
				if created := f.pushUser(app); len(created) != 0 {
					t.Fatalf("push to a deleting app created %+v", created)
				}
				if !f.query(`SELECT access_check_requested_at IS NULL FROM apps WHERE id = $1`, app.ID) {
					t.Fatal("the access check request of the deleting app remains")
				}
			}
			// 차례가 비었으므로 바로 offline 차례를 잡는다. 서비스 중이던 기록은 지우기 직전에 비운다.
			turn := f.offlineTurn(app)
			if got := f.removal(app); got.Serving != first {
				t.Fatalf("serving = %d before the offline turn started, want %d", got.Serving, first)
			}
			if _, err := f.q.BeginOffline(ctx, turn); err != nil {
				t.Fatal(err)
			}
			if got := f.removal(app); got.Serving != 0 || got.Offline {
				t.Fatalf("after BeginOffline: %+v", got)
			}
		})
	}
}

// 전환을 보낸 배포는 일시 중지한 뒤에도 그대로 두고 실제 결과로 끝낸다. 그 실행이 끝내면 그 버전이 재개할 때 다시 띄울 버전이 되고,
// 서버가 멈췄으면 확정(settle)이 먼저 끝낸 뒤에 offline 차례가 온다.
func TestTakeDownAfterSwitchSent(t *testing.T) {
	type outcome struct {
		name    string
		settle  bool
		outcome deploy.Outcome
	}
	for _, tc := range []outcome{
		{"the run finishes", false, deploy.Succeeded},
		{"settled as succeeded", true, deploy.Succeeded},
		{"settled as failed", true, deploy.Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			ctx := context.Background()
			other := queue.New(f.st, "server-2")
			admin, owner := f.people()
			app, first := f.servingUserApp("site", owner)
			f.pushUser(app)
			job := f.claim()
			switchID := f.switchSent(*job)

			f.takeDown(app, admin)
			if got := f.status(job.DeploymentID); got != store.StatusRunning {
				t.Fatalf("deployment that sent its switch is %s after the take down, want running", got)
			}
			if turn, err := other.ClaimTurn(ctx, everything); err != nil || turn != nil {
				t.Fatalf("another server claimed %+v, %v while the deployment runs", turn, err)
			}
			want := job.DeploymentID
			if !tc.settle {
				f.commandDone(switchID)
				f.finish(*job, tc.outcome)
			} else {
				turn := f.handOver(app, other)
				if turn.Purpose != queue.PurposeSettle {
					t.Fatalf("turn after the takeover = %+v, want settle before offline", turn)
				}
				res := deploy.Result{Outcome: deploy.Succeeded, Image: image(want), Containers: []string{deploy.ContainerName(app.Name, want)}}
				if tc.outcome == deploy.Failed {
					res, want = deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "it failed"}, first
				}
				if err := other.FinishVerifying(ctx, turn, job.DeploymentID, res, time.Minute); err != nil {
					t.Fatal(err)
				}
				// 확정은 끝났는지 모르는 전환 호출도 조회로 끝낸다. 남아 있으면 그 앱은 계속 확정 차례다.
				if settled, err := other.SettleCommand(ctx, turn, switchID, json.RawMessage(`{}`)); err != nil || !settled {
					t.Fatalf("SettleCommand = %v, %v", settled, err)
				}
				if err := other.ReleaseTurn(ctx, turn, time.Hour, 0, ""); err != nil {
					t.Fatal(err)
				}
			}
			if got := f.removal(app); !got.Down || got.Serving != want || got.RestoreID != want || got.Wanted || got.Offline {
				t.Fatalf("after the deployment ended: %+v, want serving and restore %d", got, want)
			}
			// 일시 중지한 앱은 점검 기한과 상관없이 offline 차례를 잡는다. 배포 자리만으로는 잡지 않는다.
			if turn := f.claimWith(workOnly); turn != nil {
				t.Fatalf("claimed %+v with a work slot only", turn)
			}
			f.goOffline(app)
			if got := f.removal(app); got.Serving != 0 || got.RestoreID != want || !got.Offline {
				t.Fatalf("after the offline turn: %+v", got)
			}
			f.restore(app)
			if job := f.claim(); job == nil || job.Kind != store.KindRestore || job.Image != image(want) {
				t.Fatalf("claim = %+v, want a restore with the image of deployment %d", job, want)
			}
		})
	}
}

// 차례는 확정, offline, 대기 중인 기록, 점검 순서로 잡는다. 일시 중지한 앱은 지운 것을 확인한 뒤에도 점검 주기마다 offline 차례로
// 다시 고르고, 일반 점검으로는 고르지 않는다. 삭제 중인 앱은 정리가 끝날 때까지 기한과 상관없이 고른다.
func TestOfflineTurnOrder(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	admin, owner := f.people()
	down, _ := f.servingUserApp("down", owner)
	gone, _ := f.servingUserApp("gone", owner)
	f.servingUserApp("check", owner)
	verifying, _ := f.servingUserApp("verifying", owner)
	f.pushUser(verifying)
	job := f.claim()
	f.built(*job)
	if err := f.q.MarkVerifying(ctx, *job, "the agent restarted"); err != nil {
		t.Fatal(err)
	}
	f.userApp("work", owner)
	f.takeDown(down, admin)
	if err := f.q.Delete(ctx, gone.ID, owner.ID); err != nil {
		t.Fatal(err)
	}

	var order []string
	for {
		turn := f.turn()
		if turn == nil {
			break
		}
		order = append(order, turn.AppName+":"+string(turn.Purpose))
		switch turn.Purpose {
		case queue.PurposeSettle:
			res := deploy.Result{Outcome: deploy.Failed, Stage: deploy.StageSwitch, Reason: "it failed"}
			if err := f.q.FinishVerifying(ctx, *turn, job.DeploymentID, res, 0); err != nil {
				t.Fatal(err)
			}
		case queue.PurposeOffline:
			if _, err := f.q.BeginOffline(ctx, *turn); err != nil {
				t.Fatal(err)
			}
			if _, err := f.q.MarkOffline(ctx, *turn); err != nil {
				t.Fatal(err)
			}
			if turn.AppID == gone.ID {
				if err := f.q.FinishDelete(ctx, *turn); err != nil {
					t.Fatal(err)
				}
				continue
			}
		case queue.PurposeWork:
			started, err := f.q.StartNext(ctx, *turn)
			if err != nil || started == nil {
				t.Fatalf("StartNext = %+v, %v", started, err)
			}
			f.finish(*started, deploy.Succeeded)
			continue
		}
		f.releaseTurn(*turn, 30*time.Second)
	}
	// 같은 종류의 차례끼리는 순서를 정하지 않으므로 종류의 순서와 종류마다 고른 앱만 비교한다.
	want := []string{"verifying:settle", "down:offline", "gone:offline", "work:work", "check:check", "work:check"}
	if !slices.Equal(byPurpose(order), byPurpose(want)) {
		t.Fatalf("turns = %v\nwant    %v", order, want)
	}

	// 점검 주기가 지나면 일시 중지한 앱은 offline 차례로 다시 고른다(다시 맞추기). 삭제가 끝난 앱은 고르지 않는다.
	f.clock.Advance(31 * time.Second)
	f.connectAgent()
	order = nil
	for {
		turn := f.turn()
		if turn == nil {
			break
		}
		order = append(order, turn.AppName+":"+string(turn.Purpose))
		f.releaseTurn(*turn, time.Hour)
	}
	want = []string{"down:offline", "check:check", "verifying:check", "work:check"}
	if !slices.Equal(byPurpose(order), byPurpose(want)) {
		t.Fatalf("turns after the check interval = %v\nwant %v", order, want)
	}
	if got := f.removal(gone); !got.Finished {
		t.Fatalf("deleted app: %+v, want finished", got)
	}
}

// byPurpose는 "앱:종류"로 적은 차례 목록에서 같은 종류가 이어지는 구간의 앱을 이름순으로 정렬한다.
// 종류 사이의 순서는 그대로 두고, 같은 종류 안의 순서만 비교에서 뺀다.
func byPurpose(order []string) []string {
	out := slices.Clone(order)
	purpose := func(s string) string { return s[strings.LastIndex(s, ":")+1:] }
	for i := 0; i < len(out); {
		j := i + 1
		for j < len(out) && purpose(out[j]) == purpose(out[i]) {
			j++
		}
		slices.Sort(out[i:j])
		i = j
	}
	return out
}

// 삭제 중인 앱은 지운 것을 확인한 뒤에도 정리(이미지 저장소 삭제 등)가 끝날 때까지 offline 차례를 다시 잡는다.
// 실패해 미룬 동안(retry_after)에는 잡지 않는다.
func TestDeletingAppKeepsOfflineTurnUntilFinished(t *testing.T) {
	f := newTimedFixture(t)
	ctx := context.Background()
	_, owner := f.people()
	app, _ := f.servingUserApp("site", owner)
	if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	turn := f.offlineTurn(app)
	if _, err := f.q.BeginOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if r, err := f.q.MarkOffline(ctx, turn); err != nil || !r.Deleting || !r.Offline {
		t.Fatalf("MarkOffline = %+v, %v", r, err)
	}
	// 저장소 삭제가 실패해 미룬다.
	if err := f.q.ReleaseTurn(ctx, turn, time.Hour, 10*time.Second, ""); err != nil {
		t.Fatal(err)
	}
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v during the retry delay", turn)
	}
	f.clock.Advance(11 * time.Second)
	f.connectAgent()
	other := queue.New(f.st, "server-2")
	again, err := other.ClaimTurn(ctx, maintenanceOnly)
	if err != nil || again == nil || again.AppID != app.ID || again.Purpose != queue.PurposeOffline {
		t.Fatalf("turn after the delay = %+v, %v; want the offline turn on another server", again, err)
	}
	if r, err := other.Removal(ctx, *again); err != nil || !r.Deleting || !r.Offline {
		t.Fatalf("Removal = %+v, %v", r, err)
	}
	// 차례를 넘겨받은 뒤 옛 차례로는 삭제를 끝낼 수 없다.
	if err := f.q.FinishDelete(ctx, turn); !errors.Is(err, queue.ErrLost) {
		t.Fatalf("FinishDelete with the old turn = %v, want ErrLost", err)
	}
	if err := other.FinishDelete(ctx, *again); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AppByName(ctx, "site"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("AppByName after the delete finished = %v, want ErrNotFound", err)
	}
	if !f.query(`SELECT turn_holder IS NULL FROM apps WHERE id = $1`, app.ID) {
		t.Fatal("the finished delete kept the turn")
	}
}

// 일시 중지 → 재개 → 새 배포 성공 → 다시 일시 중지 → 재개에서는 새 배포가 복원된다. 복원 원본의 이미지는 일시 중지한 동안 정리 대상이 아니다.
func TestRestoreUsesTheVersionServedBeforeEachTakeDown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	admin, owner := f.people()
	app, first := f.servingUserApp("site", owner)

	f.takeDown(app, admin)
	turn := f.offlineTurn(app)
	if _, err := f.q.BeginOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.MarkOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	// 서비스 중인 기록이 없는 일시 중지한 앱도 재개할 때 다시 띄울 이미지는 남긴다.
	keep, retired, err := f.q.PrunePlan(ctx, turn, 0)
	if err != nil || !slices.Equal(keep, []string{image(first)}) || len(retired) != 0 {
		t.Fatalf("PrunePlan of a taken-down app = keep %v, retired %v, %v; want the restore image kept", keep, retired, err)
	}
	f.releaseTurn(turn, time.Hour)

	f.restore(app)
	f.finish(*f.claim(), deploy.Succeeded)
	pushed := f.pushUser(app)
	f.finish(*f.claim(), deploy.Succeeded)
	if got := f.removal(app); got.Serving != pushed[0].ID || got.RestoreID != 0 || got.Wanted {
		t.Fatalf("after the push succeeded: %+v", got)
	}

	f.takeDown(app, admin)
	if got := f.removal(app); got.RestoreID != pushed[0].ID {
		t.Fatalf("restore deployment after the second take down = %d, want %d", got.RestoreID, pushed[0].ID)
	}
	f.goOffline(app)
	id := f.restore(app)
	job := f.claim()
	if id == nil || job == nil || job.DeploymentID != *id || job.Image != image(pushed[0].ID) || job.CommitSHA != pushed[0].CommitSHA {
		t.Fatalf("claim = %+v, want the restore of deployment %d", job, pushed[0].ID)
	}
}

// 재개했는데 복원이 끝나기 전에 다시 일시 중지하면 대기 중인 복원은 건너뛰고, 재개할 때 다시 띄울 버전은 그대로다.
// 지우는 중에 풀리면 지운 것을 확인한 시각을 적지 않고, 대기 중인 복원이 그 뒤에 시작한다.
func TestTakeDownAndRestoreInARow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	admin, owner := f.people()
	app, first := f.servingUserApp("site", owner)

	f.takeDown(app, admin)
	turn := f.offlineTurn(app)
	if _, err := f.q.BeginOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	// 지우는 명령이 도는 동안 재개한다.
	restoreID := f.restore(app)
	if job := f.claim(); job != nil {
		t.Fatalf("claimed %+v while the offline turn is held", job)
	}
	if r, err := f.q.MarkOffline(ctx, turn); err != nil || r.Wanted() || r.Offline {
		t.Fatalf("MarkOffline after the restore = %+v, %v; want nothing recorded", r, err)
	}
	if r, err := f.q.BeginOffline(ctx, turn); err != nil || r.Wanted() {
		t.Fatalf("BeginOffline after the restore = %+v, %v; want nothing to take offline", r, err)
	}
	f.releaseTurn(turn, time.Hour)
	if got := f.removal(app); got.Down || got.Offline || got.Serving != 0 || !got.Wanted || got.RestoreID != first {
		t.Fatalf("after the restore during the offline turn: %+v", got)
	}

	// 복원이 시작하기 전에 다시 일시 중지한다.
	f.takeDown(app, admin)
	if got := f.removal(app); !got.Down || got.Wanted || got.RestoreID != first {
		t.Fatalf("after the second take down: %+v", got)
	}
	if got := f.status(*restoreID); got != store.StatusSkipped {
		t.Fatalf("queued restore is %s after the second take down, want skipped", got)
	}
	f.goOffline(app)
	second := f.restore(app)
	job := f.claim()
	if second == nil || job == nil || job.DeploymentID != *second || job.Image != image(first) {
		t.Fatalf("claim = %+v, want a new restore of deployment %d", job, first)
	}
	// 복원이 도는 중에 다시 일시 중지하면(전환 전) 취소되고, 재개할 때 다시 띄울 버전은 그대로다.
	f.takeDown(app, admin)
	if got := f.status(job.DeploymentID); got != store.StatusCanceled {
		t.Fatalf("running restore is %s after the take down, want canceled", got)
	}
	if got := f.removal(app); got.RestoreID != first || got.Serving != 0 {
		t.Fatalf("after the third take down: %+v", got)
	}
}

// 재개할 때 일시 중지 전에 서비스하던 버전이 없던 앱은 배포 없이 재개된다.
func TestRestoreWithoutServedVersion(t *testing.T) {
	f := newFixture(t)
	admin, owner := f.people()
	app := f.userApp("site", owner)
	f.takeDown(app, admin)
	if got := f.recordsOf(app); len(got) != 1 || !strings.HasSuffix(got[0], ":deploy_latest:skipped") {
		t.Fatalf("records after the take down = %v, want the first deployment skipped", got)
	}
	f.goOffline(app)
	if id := f.restore(app); id != nil {
		t.Fatalf("restore queued deployment %d for an app that never served", *id)
	}
	if got := f.removal(app); got.Down || got.Wanted || got.Offline {
		t.Fatalf("after the restore: %+v", got)
	}
	if turn := f.turn(); turn != nil {
		t.Fatalf("claimed %+v, want nothing to do", turn)
	}
	// 재개한 뒤의 push는 배포된다.
	f.pushUser(app)
	if job := f.claim(); job == nil || job.Kind != store.KindAuto {
		t.Fatalf("claim = %+v, want the push after the restore", job)
	}
}

// 재개보다 다른 배포가 먼저 서비스되면 복원은 그 버전을 덮지 않는다: 복원이 실패한 뒤 push가 성공하면 복원할 것이 없고,
// 전환을 보낸 채 일시 중지했다 재개한 배포가 성공하면 대기 중인 복원은 건너뛴다.
func TestRestoreDoesNotReplaceNewerDeployment(t *testing.T) {
	t.Run("push succeeds after the restore failed", func(t *testing.T) {
		f := newFixture(t)
		admin, owner := f.people()
		app, first := f.servingUserApp("site", owner)
		f.takeDown(app, admin)
		f.goOffline(app)
		f.restore(app)
		f.finish(*f.claim(), deploy.Failed)
		retry, err := f.st.ListDeployments(t.Context(), app.ID, 0, 1)
		if err != nil || len(retry) != 1 || retry[0].Kind != store.KindRestore || retry[0].Status != store.StatusQueued || retry[0].CommitMessage != "first title" {
			t.Fatalf("restore retry = %+v, %v", retry, err)
		}
		if got := f.removal(app); !got.Wanted || got.RestoreID != first || got.Serving != 0 {
			t.Fatalf("after the restore failed: %+v, want the restore still wanted", got)
		}
		pushed := f.pushUser(app)
		f.finish(*f.claim(), deploy.Succeeded)
		if got := f.removal(app); got.Wanted || got.RestoreID != 0 || got.Serving != pushed[0].ID {
			t.Fatalf("after the push succeeded: %+v, want nothing left to restore", got)
		}
	})
	t.Run("deployment that sent its switch succeeds after the restore", func(t *testing.T) {
		f := newFixture(t)
		admin, owner := f.people()
		app, _ := f.servingUserApp("site", owner)
		f.pushUser(app)
		job := f.claim()
		switchID := f.switchSent(*job)
		f.takeDown(app, admin)
		restoreID := f.restore(app)
		if restoreID == nil || f.status(*restoreID) != store.StatusQueued {
			t.Fatalf("restore = %v, want a queued restore behind the running deployment", restoreID)
		}
		f.commandDone(switchID)
		f.finish(*job, deploy.Succeeded)
		if got := f.removal(app); got.Wanted || got.RestoreID != 0 || got.Serving != job.DeploymentID {
			t.Fatalf("after the deployment succeeded: %+v", got)
		}
		if got := f.status(*restoreID); got != store.StatusSkipped {
			t.Fatalf("queued restore is %s, want skipped: a newer version serves", got)
		}
		if next := f.claim(); next != nil {
			t.Fatalf("claimed %+v, want nothing", next)
		}
	})
}

func TestRestoreSurvivesFailedRollback(t *testing.T) {
	f := newFixture(t)
	admin, owner := f.people()
	app, first := f.servingUserApp("site", owner)
	f.takeDown(app, admin)
	f.goOffline(app)
	f.restore(app)
	rollback, err := f.q.RequestRollback(t.Context(), app.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	job := f.claim()
	if job == nil || job.DeploymentID != rollback {
		t.Fatalf("rollback = %+v", job)
	}
	f.finish(*job, deploy.Failed)
	job = f.claim()
	if job == nil || job.Kind != store.KindRestore || job.Image != image(first) {
		t.Fatalf("restore = %+v", job)
	}
}

// 초 미만의 간격도 지켜야 시계를 멈춘 동안 점검이 계속 돌지 않는다.
func TestOfflineTurnFractionalDelay(t *testing.T) {
	for _, tc := range []struct {
		name         string
		check, retry time.Duration
	}{
		{"check", 300 * time.Millisecond, 0},
		{"retry", 0, 750 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTimedFixture(t)
			admin, owner := f.people()
			app, _ := f.servingUserApp("site", owner)
			f.takeDown(app, admin)
			turn := f.offlineTurn(app)
			if _, err := f.q.BeginOffline(t.Context(), turn); err != nil {
				t.Fatal(err)
			}
			if _, err := f.q.MarkOffline(t.Context(), turn); err != nil {
				t.Fatal(err)
			}
			if err := f.q.ReleaseTurn(t.Context(), turn, tc.check, tc.retry, ""); err != nil {
				t.Fatal(err)
			}
			f.clock.Advance(max(tc.check, tc.retry) - time.Microsecond)
			if got := f.turn(); got != nil {
				t.Fatalf("claimed %s before the deadline", got.Purpose)
			}
			f.clock.Advance(time.Microsecond)
			f.offlineTurn(app)
		})
	}
}

// 정리를 미룬 간격은 연달아 미룬 횟수마다 두 배가 되고 상한에서 멈춘다. offline 차례를 미루지 않고 놓거나 새 요청을
// 받으면 처음부터다. 확정 차례가 놓을 때는 그대로다(허락 뒤 실패한 retire를 닫는 차례).
func TestDeferRemovalBackoff(t *testing.T) {
	// 얼린 시계에서는 에이전트 연결 기록이 갱신되지 않으므로 간격을 짧게 둔다.
	const ms = time.Millisecond
	f := newTimedFixture(t)
	admin, owner := f.people()
	app, _ := f.servingUserApp("site", owner)
	attempts := func() (n int) {
		t.Helper()
		if err := f.st.Pool().QueryRow(t.Context(), `SELECT removal_attempts FROM apps WHERE id = $1`, app.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	f.takeDown(app, admin)
	turn := f.offlineTurn(app)
	for i, want := range []time.Duration{100 * ms, 200 * ms, 300 * ms, 300 * ms} {
		if err := f.q.DeferRemoval(t.Context(), turn, 100*ms, 300*ms, "waiting"); err != nil {
			t.Fatal(err)
		}
		if got := attempts(); got != i+1 {
			t.Fatalf("attempts = %d, want %d", got, i+1)
		}
		f.clock.Advance(want - time.Microsecond)
		if got := f.turn(); got != nil {
			t.Fatalf("attempt %d: claimed %s before %s", i, got.Purpose, want)
		}
		f.clock.Advance(time.Microsecond)
		turn = f.offlineTurn(app)
	}
	settle := turn
	settle.Purpose = queue.PurposeSettle
	f.releaseTurn(settle, 0)
	if got := attempts(); got != 4 {
		t.Fatalf("attempts after a settle release = %d, want 4", got)
	}
	turn = f.offlineTurn(app)
	f.releaseTurn(turn, 0)
	if got := attempts(); got != 0 {
		t.Fatalf("attempts after a clean offline release = %d", got)
	}
	turn = f.offlineTurn(app)
	if err := f.q.DeferRemoval(t.Context(), turn, 100*ms, 300*ms, "waiting"); err != nil {
		t.Fatal(err)
	}
	f.restore(app)
	f.takeDown(app, admin)
	if got := attempts(); got != 0 {
		t.Fatalf("attempts after a new request = %d", got)
	}
}

func TestRemovalBeforeSwitchGrant(t *testing.T) {
	for _, action := range []string{"delete", "takedown"} {
		t.Run(action, func(t *testing.T) {
			f := newFixture(t)
			admin, owner := f.people()
			app := f.userApp("site", owner)
			job := f.claim()
			id := f.create(*job, queue.CommandSwitch)[0]
			f.poll("agent-1", nil, nil)
			other := queue.New(f.st, "other")
			var err error
			if action == "delete" {
				err = other.Delete(t.Context(), app.ID, owner.ID)
			} else {
				err = other.TakeDown(t.Context(), app.ID, "reason", admin.ID, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			if granted, err := f.q.Grant(t.Context(), f.machine(), id, "agent-1", "handle", nil); err != nil || granted {
				t.Fatalf("late grant = %v, %v", granted, err)
			}
			if f.status(job.DeploymentID) != store.StatusCanceled {
				t.Fatal("deployment not canceled")
			}
			f.goOffline(app)
			if action == "takedown" && f.restore(app) != nil {
				t.Fatal("restoring an unserved image")
			}
		})
	}
}

func TestRetireExecSurvivesLostAgent(t *testing.T) {
	for _, lost := range []string{"agent", "result"} {
		t.Run(lost, func(t *testing.T) {
			f := newFixture(t)
			admin, owner := f.people()
			app, _ := f.servingUserApp("site", owner)
			f.takeDown(app, admin)
			turn := f.offlineTurn(app)
			if _, err := f.q.BeginOffline(t.Context(), turn); err != nil {
				t.Fatal(err)
			}
			id := f.grantCommand(turn.Job(), queue.CommandRetire, "proxy")
			f.releaseTurn(turn, 0)
			if lost == "agent" {
				f.heartbeat("agent-2")
			} else {
				ok, err := f.q.FinishCommand(t.Context(), f.machine(), id, "agent-1", queue.OutcomeUnknown, "timeout", nil)
				if err != nil || !ok {
					t.Fatalf("FinishCommand of the proxy removal as unknown = %v, %v; want accepted", ok, err)
				}
			}
			if open, err := f.q.CommandsOpen(t.Context(), turn); err != nil || !open {
				t.Fatalf("lost track of proxy removal: %v, %v", open, err)
			}
			f.restore(app)
			next, err := f.q.ClaimTurn(t.Context(), everything)
			if err != nil || next == nil || next.Purpose != queue.PurposeSettle {
				t.Fatalf("restore before checking remove: %+v, %v", next, err)
			}
			pending, err := f.q.Unsettled(t.Context(), *next)
			if err != nil || len(pending.OpenCalls) != 1 || pending.OpenCalls[0].Handle != "handle-1" {
				t.Fatalf("Unsettled = %+v, %v; want the open proxy removal with handle-1", pending, err)
			}
			if ok, err := f.q.SettleCommand(t.Context(), *next, id, nil); err != nil || !ok {
				t.Fatalf("SettleCommand of the proxy removal = %v, %v; want settled", ok, err)
			}
			f.releaseTurn(*next, 0)
			if job := f.claim(); job == nil || job.Kind != store.KindRestore {
				t.Fatalf("claim after settling = %+v, want the restore", job)
			}
		})
	}
}

func TestExternalBuildDeadline(t *testing.T) {
	for _, id := range []string{"", "known"} {
		f := newTimedFixture(t)
		_, owner := f.people()
		app := f.userApp("site", owner)
		job := f.claim()
		ctx := t.Context()
		if err := f.q.ReserveBuild(ctx, *job, time.Minute); err != nil {
			t.Fatal(err)
		}
		if id != "" {
			if err := f.q.RecordBuild(ctx, *job, id); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
			t.Fatal(err)
		}
		turn := f.offlineTurn(app)
		ids, starting, err := f.q.ExternalBuilds(ctx, turn)
		if err != nil || starting != (id == "") || ids[job.DeploymentID] != id {
			t.Fatalf("ExternalBuilds (build id %q) = %v, starting %t, %v; want deployment %d with that id", id, ids, starting, err, job.DeploymentID)
		}
		f.clock.Advance(time.Minute)
		ids, starting, err = f.q.ExternalBuilds(ctx, turn)
		if err != nil || starting || len(ids) > 0 {
			t.Fatalf("ExternalBuilds after the deadline (build id %q) = %v, starting %t, %v; want none blocking deletion", id, ids, starting, err)
		}
	}
}

// 보관 정책(plan의 결정): 삭제가 끝나면 그 앱의 끝난 점검 명령을 지운다. 삭제가 끝난 앱에는 점검 차례가 다시 오지 않아
// PruneCheckCommands가 지울 기회가 없기 때문이다. 보관 여부는 공개 호출로 볼 수 없어 행을 센다.
// 같은 이름으로 다시 만든 앱이 옛 앱 ID의 요청에 영향받지 않는지는 TestRemovalRequestsAreConditional이 본다.
func TestFinishDeleteRemovesMaintenanceHistory(t *testing.T) {
	f := newFixture(t)
	_, owner := f.people()
	app := f.userApp("site", owner)
	ctx := t.Context()
	if err := f.q.Delete(ctx, app.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	turn := f.offlineTurn(app)
	id := f.grantCommand(turn.Job(), queue.CommandRetire, "proxy")
	f.commandDone(id)
	if _, err := f.q.MarkOffline(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if err := f.q.FinishDelete(ctx, turn); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.st.Pool().QueryRow(ctx, "SELECT count(*) FROM commands WHERE app_id=$1 AND deployment_id IS NULL", app.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("%d maintenance commands of the deleted app remain (%v), want none", count, err)
	}
}
