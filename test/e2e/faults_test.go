//go:build e2e

package e2e

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

// 서버 두 대에서 배포를 되풀이하면서 무작위로 고장을 낸다. 5분 안에 끝나지만 기본 실행에서는 건너뛰고,
// LIFTOFF_E2E_FAULTS=1(make e2e-faults)일 때만 돈다. 배포 이어받기, 앱의 작업 차례, 서버 종료 코드를 고칠 때 돌린다.
// 고장의 순서는 LIFTOFF_E2E_SEED(make e2e-faults SEED=1)로 정하고, 없으면 새로 뽑아 출력한다.

type faultKind string

const (
	faultKill      faultKind = "server killed"
	faultKillAgain faultKind = "server killed while taking over" // 앞의 강제 종료를 포함해 고장 두 번이다
	faultCutDB     faultKind = "DB connection cut"
)

// plannedFault는 앱 하나의 배포가 중단 지점에 멈췄을 때 그 배포를 맡은 서버에 내는 고장이다.
type plannedFault struct {
	Kind  faultKind
	Point string
	App   int
	// Cut은 DB 연결을 끊어 두는 시간이다. 임대(3초)보다 짧을 수도 길 수도 있다.
	Cut time.Duration
	// Superseded면 고장 뒤에 두 번 더 push해, 앞의 것은 건너뛰고 뒤의 것이 이어서 배포되는지도 본다.
	Superseded bool
}

func (f plannedFault) String() string {
	out := fmt.Sprintf("%s at %q of app %d", f.Kind, f.Point, f.App+1)
	if f.Kind == faultCutDB {
		out += " for " + f.Cut.String()
	}
	if f.Superseded {
		out += ", then two more pushes"
	}
	return out
}

// planFaults는 seed로 고장의 순서를 정한다. 종류마다 한 번 이상 들어가고 고장은 모두 8번 이상이다.
func planFaults(seed uint64, apps int) []plannedFault {
	r := rand.New(rand.NewPCG(seed, 0))
	kinds := []faultKind{faultKill, faultKillAgain, faultCutDB}
	for len(kinds) < 7 {
		kinds = append(kinds, kinds[r.IntN(3)])
	}
	r.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
	points := []string{"build", "started", "switch", "switched"}
	plan := make([]plannedFault, len(kinds))
	for i, kind := range kinds {
		plan[i] = plannedFault{Kind: kind, Point: points[r.IntN(len(points))], App: r.IntN(apps),
			Cut: time.Duration(1000+r.IntN(5000)) * time.Millisecond, Superseded: r.IntN(3) == 0}
	}
	return plan
}

// 기준 16: 무작위 고장이 이어져도 모든 배포가 성공하거나 더 새 커밋 때문에 건너뛴 것으로 끝나고, 앱은 끊김 없이 앞으로만 바뀐다.
func TestRandomFaults(t *testing.T) {
	if os.Getenv("LIFTOFF_E2E_FAULTS") != "1" {
		t.Skip("random faults on two servers; run with LIFTOFF_E2E_FAULTS=1 (make e2e-faults) " +
			"after changing how deployments are taken over, app turns or the server shutdown")
	}
	const appCount, limit = 3, 5 * time.Minute
	seed := rand.Uint64N(1 << 32)
	if v := os.Getenv("LIFTOFF_E2E_SEED"); v != "" {
		var err error
		if seed, err = strconv.ParseUint(v, 10, 64); err != nil {
			t.Fatalf("LIFTOFF_E2E_SEED: %v", err)
		}
	}
	plan := planFaults(seed, appCount)
	if !slices.Equal(plan, planFaults(seed, appCount)) {
		t.Fatal("the same seed planned different faults")
	}
	// 실패해도 다시 돌릴 수 있게 먼저 출력한다.
	fmt.Printf("random faults: SEED=%d\n", seed)
	for i, f := range plan {
		fmt.Printf("  %d. %s\n", i+1, f)
	}

	start := time.Now()
	opts := twoServerOptions
	opts.cutDB = true
	// 모든 앱의 배포를 빌드에서 함께 멈출 수 있게 빌드 자리를 앱 수만큼 둔다. 기본 2개면 셋째 앱은 자리를 기다린다.
	opts.maxBuilds = strconv.Itoa(appCount)
	s := newSystem(t, opts)
	b := s.balance()
	apps := s.liveApps(appCount)
	done := map[string]int{}
	kill := func(app *liveApp, name string) {
		srv := s.waitHolder(app.name)
		srv.proc.kill()
		done[name]++
		s.replaceKilled(b, srv)
	}
	for i, f := range plan {
		target := apps[f.App]
		s.hold(f.Point)
		var waiting []int64
		for _, a := range apps {
			waiting = append(waiting, a.push())
		}
		target.waitHeld(waiting[f.App], f.Point)
		// 전환 여부를 확인하는 동안 두 번째 고장을 낼 수 있게, 확정에 쓰는 조회도 붙잡는다.
		if f.Kind == faultKillAgain {
			s.hold("observe")
		}
		switch f.Kind {
		case faultCutDB:
			srv := s.waitHolder(target.name)
			srv.db.Cut()
			time.Sleep(f.Cut)
			srv.db.Restore()
			done[string(faultCutDB)]++
		case faultKill:
			kill(target, "server killed")
		case faultKillAgain:
			kill(target, "server killed")
			kill(target, string(faultKillAgain))
		}
		if f.Superseded {
			target.push()
			waiting[f.App] = target.push()
		}
		s.releaseAll()
		for j, a := range apps {
			a.wait(waiting[j], "succeeded")
		}
		fmt.Printf("  %d. done after %s\n", i+1, time.Since(start).Round(time.Second))
	}
	for _, a := range apps {
		a.wantUndisturbed()
	}

	total := 0
	for _, kind := range []string{string(faultKill), string(faultKillAgain), string(faultCutDB)} {
		if done[kind] == 0 {
			t.Errorf("no fault of kind %q", kind)
		}
		total += done[kind]
	}
	fmt.Printf("random faults: SEED=%d, %d faults %v in %s\n", seed, total, done, time.Since(start).Round(time.Second))
	if total < 8 {
		t.Errorf("%d faults, want at least 8", total)
	}
	if took := time.Since(start); took > limit {
		t.Errorf("took %s, want at most %s", took, limit)
	}
}
