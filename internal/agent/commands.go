package agent

import (
	"sync"
	"time"
)

// CommandTracker는 에이전트 인스턴스 하나가 받은 명령을 추적한다.
// 폴링과 실행 고루틴에서 동시에 쓴다. Start는 이미 받은 ID면 false를 돌려준다.
type CommandTracker interface {
	Start(id string, build bool) bool
	Reporting(id string)
	Remember(id string, keep time.Duration)
	Forget(id string)
	Active() (ids []string, commands, builds int)
}

type commandState struct {
	build     bool
	reporting bool
	expires   time.Time
}

type memoryCommands struct {
	mu      sync.Mutex
	entries map[string]commandState
}

func (m *memoryCommands) Start(id string, build bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.entries[id]; exists {
		return false
	}
	m.entries[id] = commandState{build: build}
	return true
}

func (m *memoryCommands) Reporting(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[id] = commandState{reporting: true}
}

func (m *memoryCommands) Remember(id string, keep time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[id] = commandState{expires: time.Now().Add(keep)}
}

func (m *memoryCommands) Forget(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, id)
}

// Active는 결과 전송 중에도 ID를 보고하되 실행 자리에는 세지 않는다.
// 전송에 성공하거나 포기한 ID는 폴링할 때 만료시켜 별도 정리 작업이 필요 없다.
func (m *memoryCommands) Active() (ids []string, commands, builds int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for id, state := range m.entries {
		if !state.expires.IsZero() {
			if now.After(state.expires) {
				delete(m.entries, id)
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
