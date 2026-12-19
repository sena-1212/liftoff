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
		if i > 0 {
			f.clock.Advance(time.Microsecond)
		}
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
		f := newTimedFixture(t)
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
	t.Run("clock returns to delivery time", func(t *testing.T) {
		f, id := setup(t)
		f.clock.Advance(-time.Second)
		wantNone(t, f.poll("agent-1", []string{id}, nil))
		f.clock.Advance(time.Second)
		wantNone(t, f.poll("agent-1", []string{id}, &queue.Capacity{}))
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
// 첫 전달에서 침묵 한도(1시간)가 지나기 전에 다시 넘기고, 첫 전달에서 한도는 지났지만 다시 넘긴 때에서는 지나지 않았을 때 본다.
func TestRedeliveryDoesNotDelayAgentLost(t *testing.T) {
	f := newTimedFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.push(f.app("blog"))
	id := f.create(*f.claim(), queue.CommandStart)[0]
	f.q.CommandSilence = time.Hour
	f.poll("agent-1", nil, nil)
	f.clock.Advance(50 * time.Minute)
	for range 2 {
		if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{id}) {
			t.Fatalf("redelivery = %v, want [%s]", got, id)
		}
	}
	f.clock.Advance(20 * time.Minute)
	if _, err := f.q.WaitCommand(ctx, id); !errors.Is(err, queue.ErrAgentLost) {
		t.Fatalf("WaitCommand = %v, want ErrAgentLost an hour after the first delivery", err)
	}
	if got := f.poll("agent-1", nil, nil); len(got) != 0 {
		t.Fatalf("redelivered %v after CommandSilence", got)
	}
}

// 다시 넘긴 명령도 전체·빌드 자리를 쓴다. 자리보다 많이 넘기지 않고, 남은 자리에서도 뺀다.
func TestRedeliveryUsesCapacity(t *testing.T) {
	f := newTimedFixture(t)
	f.push(f.app("blog"))
	job := *f.claim()
	lost := f.create(job, queue.CommandBuild, queue.CommandBuild, queue.CommandObserve)
	if got := f.poll("agent-1", nil, &queue.Capacity{Commands: 3, Builds: 2}); !slices.Equal(got, lost) {
		t.Fatalf("first poll = %v, want %v", got, lost)
	}
	f.clock.Advance(time.Microsecond)
	pending := f.create(job, queue.CommandBuild, queue.CommandObserve)

	f.push(f.app("shop"))
	for _, tc := range []struct {
		name                     string
		capacity                 queue.Capacity
		want                     []string
		freeCommands, freeBuilds bool
	}{
		{"no slots", queue.Capacity{}, []string{}, false, false},
		{"one command slot", queue.Capacity{Commands: 1, Builds: 1}, lost[:1], false, false},
		{"no build slot", queue.Capacity{Commands: 1}, lost[2:], false, false},
		{"one build slot", queue.Capacity{Commands: 2, Builds: 1}, []string{lost[0], lost[2]}, false, false},
		// 다시 넘긴 빌드가 빌드 자리를 다 쓰므로 대기 중인 빌드는 남고 조회만 넘어간다.
		{"room for pending", queue.Capacity{Commands: 8, Builds: 2}, append(slices.Clone(lost), pending[1]), true, false},
		// 앞에서 넘긴 조회까지 다시 넘기고, 남은 빌드 자리로 대기 중인 빌드를 넘긴다.
		{"room for all", queue.Capacity{Commands: 8, Builds: 4}, append(slices.Clone(lost), pending[1], pending[0]), true, true},
	} {
		if got := f.poll("agent-1", nil, &tc.capacity); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: poll = %v, want %v", tc.name, got, tc.want)
		}
		free, err := f.q.HasFreeCommands(t.Context(), f.machine())
		if err != nil || free != tc.freeCommands {
			t.Fatalf("%s: free commands = %v, %v", tc.name, free, err)
		}
		turn, err := f.q.ClaimTurn(t.Context(), workOnly)
		if err != nil || (turn != nil) != tc.freeBuilds {
			t.Fatalf("%s: next build turn = %+v, %v", tc.name, turn, err)
		}
	}
}

// B가 전달한 명령을 A가 이어서 처리한다. 최초 전달 형식만 시험 데이터로 준비한다.
func leasedCommand(t *testing.T) (*fixture, queue.Job, string) {
	t.Helper()
	f := newTimedFixture(t)
	f.push(f.app("blog"))
	job := *f.claim()
	id := f.create(job, queue.CommandObserve)[0]
	if _, err := f.st.Pool().Exec(t.Context(), `
 UPDATE commands SET status='delivered', agent_instance_id='agent-1', delivered_at=$2, reported_at=$2,
 acknowledged=false, ack_deadline=$2::timestamptz + interval '2 seconds' WHERE id=$1`, id, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	return f, job, id
}

func TestPollAcknowledgesLeasedCommand(t *testing.T) {
	for _, offset := range []time.Duration{-time.Second, 0, 2 * time.Second, 3 * time.Second} {
		t.Run(offset.String(), func(t *testing.T) {
			f, _, id := leasedCommand(t)
			f.clock.Advance(offset)
			if got := f.poll("agent-1", []string{id}, &queue.Capacity{}); len(got) != 0 {
				t.Fatal(got)
			}
			f.clock.Advance(5 * time.Second)
			if got := f.poll("agent-1", nil, nil); len(got) != 0 {
				t.Fatalf("redelivered acknowledged command: %v", got)
			}
		})
	}
}

func TestRedeliveryLeaseAcrossServers(t *testing.T) {
	f, _, id := leasedCommand(t)
	machine := f.machine()
	if got := f.poll("other", []string{id}, nil); len(got) != 0 {
		t.Fatal(got)
	}
	f.clock.Advance(2*time.Second - time.Microsecond)
	if got := f.poll("agent-1", nil, nil); len(got) != 0 {
		t.Fatalf("early redelivery: %v", got)
	}
	f.clock.Advance(time.Microsecond)
	type response struct {
		commands []queue.Command
		err      error
	}
	replies := make(chan response, 2)
	start := make(chan struct{})
	for _, q := range []*queue.Queue{f.q, queue.New(f.st, "server-2")} {
		go func() {
			<-start
			cmds, err := q.Poll(t.Context(), machine, "agent-1", nil, nil)
			replies <- response{cmds, err}
		}()
	}
	close(start)
	var got []queue.Command
	for range 2 {
		r := <-replies
		if r.err != nil {
			t.Error(r.err)
		}
		got = append(got, r.commands...)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("simultaneous polls = %v, want %s once", got, id)
	}
	f.clock.Advance(2 * time.Second)
	if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{id}) {
		t.Fatalf("second expiry = %v, want %s", got, id)
	}
	f.clock.Advance(17 * time.Second)
	if got := f.poll("agent-1", nil, nil); len(got) != 0 {
		t.Fatalf("redelivery extended silence: %v", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := f.q.WaitCommand(ctx, id); !errors.Is(err, queue.ErrAgentLost) {
		t.Fatalf("WaitCommand = %v", err)
	}
}

func TestExpiredDeliveryRespectsCapacityAndGeneration(t *testing.T) {
	f, job, id := leasedCommand(t)
	other := f.create(job, queue.CommandBuild)[0]
	if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{other}) {
		t.Fatalf("before expiry: %v", got)
	}
	f.clock.Advance(2 * time.Second)
	if got := f.poll("agent-1", nil, &queue.Capacity{}); len(got) > 0 {
		t.Fatalf("no slots: %v", got)
	}
	if got := f.poll("agent-1", nil, &queue.Capacity{Commands: 1}); !slices.Equal(got, []string{id}) {
		t.Fatalf("non-build slot: %v", got)
	}
	if got := f.poll("agent-1", nil, nil); !slices.Equal(got, []string{other}) {
		t.Fatalf("legacy redelivery: %v", got)
	}
	if err := f.q.MarkVerifying(t.Context(), job, "lost turn"); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(2 * time.Second)
	if got := f.poll("agent-1", nil, nil); len(got) > 0 {
		t.Fatalf("redelivery after generation change: %v", got)
	}
}
