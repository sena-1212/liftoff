package queue_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/queue"
)

// create는 job의 명령을 종류마다 하나씩 만들고 ID를 차례대로 돌려준다.
func (f *fixture) create(job queue.Job, kinds ...queue.CommandKind) []string {
	f.t.Helper()
	ids := make([]string, len(kinds))
	for i, kind := range kinds {
		id, err := f.q.CreateCommand(context.Background(), job, kind, map[string]string{})
		if err != nil {
			f.t.Fatal(err)
		}
		ids[i] = id
	}
	return ids
}

// poll은 기본 머신의 에이전트 instance로 폴링해 받은 명령의 ID를 차례대로 돌려준다.
func (f *fixture) poll(instance string, running []string, capacity *queue.Capacity) []string {
	f.t.Helper()
	got, err := f.q.Poll(context.Background(), f.machine(), instance, running, capacity)
	if err != nil {
		f.t.Fatal(err)
	}
	ids := make([]string, len(got))
	for i, c := range got {
		ids[i] = c.ID
	}
	return ids
}

// 폴링 응답이 유실돼 에이전트가 알리지 않는 명령은 다음 폴링에서 다시 넘긴다. 에이전트가 이미 아는 명령과
// 다른 인스턴스가 가져간 명령은 다시 넘기지 않는다.
func TestPollRedeliversLostCommands(t *testing.T) {
	setup := func(t *testing.T) (*fixture, string) {
		f := newFixture(t)
		f.push(f.app("blog"))
		id := f.create(*f.claim(), queue.CommandStart)[0]
		if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{id}) {
			t.Fatalf("first poll = %v, want %s", got, id)
		}
		return f, id
	}
	wantNone := func(t *testing.T, got []string) {
		t.Helper()
		if len(got) != 0 {
			t.Fatalf("redelivered %v, want nothing", got)
		}
	}

	// 실행 중인 명령이 없는 에이전트는 빈 목록을 보내고, running 필드가 없는 요청은 nil이 된다.
	for name, running := range map[string][]string{"nil running": nil, "empty running": {}} {
		t.Run(name, func(t *testing.T) {
			f, id := setup(t)
			for range 2 { // 다시 넘긴 응답도 유실될 수 있다
				if got := f.poll("agent-1", running, nil); !slices.Equal(got, []string{id}) {
					t.Fatalf("next poll = %v, want %s again", got, id)
				}
			}
			if granted, err := f.q.Grant(context.Background(), f.machine(), id, "agent-1", "", nil); err != nil || !granted {
				t.Fatalf("grant after the redelivery = %v, %v", granted, err)
			}
		})
	}
	t.Run("running", func(t *testing.T) {
		f, id := setup(t)
		wantNone(t, f.poll("agent-1", []string{id}, nil))
		// 한 번 알린 뒤 목록에서 빠진 명령은 결과를 보내지 못한 것이다. 다시 실행시키지 않는다.
		wantNone(t, f.poll("agent-1", nil, nil))
	})
	t.Run("granted", func(t *testing.T) {
		f, id := setup(t)
		if granted, err := f.q.Grant(context.Background(), f.machine(), id, "agent-1", "", nil); err != nil || !granted {
			t.Fatalf("grant = %v, %v", granted, err)
		}
		wantNone(t, f.poll("agent-1", nil, nil))
	})
	t.Run("another instance", func(t *testing.T) {
		f, _ := setup(t)
		wantNone(t, f.poll("agent-2", nil, nil))
	})
}

// 응답이 계속 유실되면 다시 넘기면서도 유실 판정을 미루지 않는다. 판정한 뒤에는 다시 넘기지 않는다.
func TestRedeliveryDoesNotDelayAgentLost(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.push(f.app("blog"))
	id := f.create(*f.claim(), queue.CommandStart)[0]
	f.q.CommandSilence = time.Hour
	f.poll("agent-1", nil, nil)
	var delivered time.Time
	if err := f.st.Pool().QueryRow(ctx, "SELECT delivered_at FROM commands WHERE id = $1", id).Scan(&delivered); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{id}) {
			t.Fatalf("redelivery = %v, want [%s]", got, id)
		}
		if !f.query("SELECT reported_at = $2 AND delivered_at = $2 FROM commands WHERE id = $1", id, delivered) {
			t.Fatal("redelivery extended the silence deadline")
		}
	}
	if _, err := f.st.Pool().Exec(ctx, `UPDATE commands SET delivered_at = delivered_at - interval '2 hours', reported_at = reported_at - interval '2 hours' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.WaitCommand(ctx, id); !errors.Is(err, queue.ErrAgentLost) {
		t.Fatalf("WaitCommand = %v, want ErrAgentLost", err)
	}
	if got := f.poll("agent-1", nil, nil); len(got) != 0 {
		t.Fatalf("redelivered %v after CommandSilence", got)
	}
}

// 다시 넘긴 명령도 전체·빌드 자리를 쓴다. 자리보다 많이 넘기지 않고, 남은 자리에서도 뺀다.
func TestRedeliveryUsesCapacity(t *testing.T) {
	f := newFixture(t)
	f.push(f.app("blog"))
	job := *f.claim()
	lost := f.create(job, queue.CommandBuild, queue.CommandBuild, queue.CommandObserve)
	if got := f.poll("agent-1", nil, &queue.Capacity{Commands: 3, Builds: 2}); !slices.Equal(got, lost) {
		t.Fatalf("first poll = %v, want %v", got, lost)
	}
	pending := f.create(job, queue.CommandBuild, queue.CommandObserve)

	for _, tc := range []struct {
		name                     string
		capacity                 queue.Capacity
		want                     []string
		freeCommands, freeBuilds int
	}{
		{"no slots", queue.Capacity{}, []string{}, 0, 0},
		{"one command slot", queue.Capacity{Commands: 1, Builds: 1}, lost[:1], 0, 0},
		{"no build slot", queue.Capacity{Commands: 1}, lost[2:], 0, 0},
		{"one build slot", queue.Capacity{Commands: 2, Builds: 1}, []string{lost[0], lost[2]}, 0, 0},
		// 다시 넘긴 빌드가 빌드 자리를 다 쓰므로 대기 중인 빌드는 남고 조회만 넘어간다.
		{"room for pending", queue.Capacity{Commands: 8, Builds: 2}, append(slices.Clone(lost), pending[1]), 4, 0},
		// 앞에서 넘긴 조회까지 다시 넘기고, 남은 빌드 자리로 대기 중인 빌드를 넘긴다.
		{"room for all", queue.Capacity{Commands: 8, Builds: 4}, append(slices.Clone(lost), pending[1], pending[0]), 3, 1},
	} {
		if got := f.poll("agent-1", nil, &tc.capacity); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: poll = %v, want %v", tc.name, got, tc.want)
		}
		if !f.query(`SELECT free_commands = $2 AND free_builds = $3 FROM machines WHERE id = $1`,
			f.machine(), tc.freeCommands, tc.freeBuilds) {
			t.Fatalf("%s: free slots do not count the redelivered commands", tc.name)
		}
	}
}
