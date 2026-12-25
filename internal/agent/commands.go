package agent

import (
	"sync"
	"time"
)

type commandState struct {
	build     bool
	reporting bool
	expires   time.Time
}

// commandTracker는 이 에이전트가 받은 명령을 기억해 같은 명령을 두 번 실행하지 않게 한다. 동시에 써도 된다.
type commandTracker struct {
	mu      sync.Mutex
	entries map[string]commandState
}

func newCommandTracker() *commandTracker {
	return &commandTracker{entries: make(map[string]commandState)}
}

// start는 새 명령을 등록한다. 이미 받은 ID면 false다.
func (t *commandTracker) start(id string, build bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.entries[id]; exists {
		return false
	}
	t.entries[id] = commandState{build: build}
	return true
}

func (t *commandTracker) reporting(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries[id] = commandState{reporting: true}
}

func (t *commandTracker) remember(id string, keep time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries[id] = commandState{expires: time.Now().Add(keep)}
}

func (t *commandTracker) forget(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, id)
}

// active는 추적하는 ID와 쓰는 자리 수를 돌려준다. 결과를 보내는 명령은 ID만 알리고 자리에는 세지 않는다.
func (t *commandTracker) active() (ids []string, commands, builds int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for id, state := range t.entries {
		if !state.expires.IsZero() {
			if now.After(state.expires) {
				delete(t.entries, id)
			}
			continue
		}
		ids = append(ids, id)
		if !state.reporting {
			commands++
			if state.build {
				builds++
			}
		}
	}
	return ids, commands, builds
}
