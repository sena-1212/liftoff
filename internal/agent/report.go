package agent

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/protocol"
)

const (
	// DefaultReportInterval은 머신의 상태를 보고하는 간격이다. 실제로는 앞뒤로 10%까지 흩어 보낸다.
	DefaultReportInterval = 10 * time.Second
	// 상태를 읽는 시간과 보내는 요청의 제한. 보고가 한 번 실패해도 서버가 끊긴 것으로 보기(25초) 전에 다시 보고할 수 있어야 한다.
	stateReadTimeout   = 10 * time.Second
	stateReportTimeout = 5 * time.Second
)

// ErrReportTooLarge는 상태 보고가 서버가 받는 크기를 넘었다는 뜻이다.
var ErrReportTooLarge = errors.New("the state report exceeds the request size limit")

// AppLister는 머신에 있는 Liftoff 앱 전체의 컨테이너 상태를 읽는다. 하나라도 읽지 못하면 오류다.
type AppLister interface {
	ListApps(ctx context.Context) ([]protocol.AppState, error)
}

// ProxyTargets는 프록시에 등록된 앱 전체의 대상 컨테이너를 앱 이름별로 읽는다.
type ProxyTargets interface {
	AllTargets(ctx context.Context) (instance string, targets map[string][]string, err error)
}

// reportState는 폴링이 상태 보고에 알리는 것이다.
type reportState struct {
	mu     sync.Mutex
	dbTime time.Time
	due    chan struct{} // 간격을 기다리지 않고 보고하게 한다
}

// polled는 폴링이 성공했을 때 부른다. connected면 처음 연결됐거나 끊겼다가 돌아온 것이라 바로 보고하게 한다.
func (s *reportState) polled(dbTime time.Time, connected bool) {
	if !dbTime.IsZero() {
		s.mu.Lock()
		s.dbTime = dbTime
		s.mu.Unlock()
	}
	if connected {
		select {
		case s.due <- struct{}{}:
		default:
		}
	}
}

// reportStates는 폴링이 처음 성공한 뒤부터 ctx가 끝날 때까지 상태를 하나씩 보고한다.
func (a *Agent) reportStates(ctx context.Context) {
	var next <-chan time.Time
	for seq := int64(1); ; seq++ {
		select {
		case <-ctx.Done():
			return
		case <-a.reports.due:
		case <-next:
		}
		started := time.Now()
		err := a.reportState(ctx, seq)
		if ctx.Err() != nil {
			return
		}
		wait := time.Duration(float64(a.ReportInterval)*(0.9+0.2*rand.Float64())) - time.Since(started) // #nosec G404 -- 간격을 흩는 데만 쓴다.
		if err != nil {
			a.Log.Warn("state report failed", "error", err)
			if !errors.Is(err, ErrReportTooLarge) {
				wait = time.Second + rand.N(2*time.Second) // #nosec G404 -- 간격을 흩는 데만 쓴다.
			}
		}
		next = time.After(wait)
	}
}

// reportState는 머신의 상태를 읽어 한 번 보고한다. 하나라도 읽지 못하면 보내지 않는다.
func (a *Agent) reportState(ctx context.Context, seq int64) error {
	a.reports.mu.Lock()
	report := protocol.StateReport{InstanceID: a.InstanceID, Seq: seq, Since: a.reports.dbTime, Interval: a.ReportInterval}
	a.reports.mu.Unlock()

	readCtx, cancel := context.WithTimeout(ctx, stateReadTimeout)
	defer cancel()
	apps, err := a.Apps.ListApps(readCtx)
	if err != nil {
		return err
	}
	instance, targets, err := a.ProxyTargets.AllTargets(readCtx)
	if err != nil {
		return err
	}
	report.ProxyInstance = instance
	known := map[string]bool{}
	for i := range apps {
		apps[i].Targets = targets[apps[i].Name]
		known[apps[i].Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		if !known[name] {
			apps = append(apps, protocol.AppState{Name: name, Targets: targets[name]})
		}
	}
	report.Apps = apps

	sendCtx, cancelSend := context.WithTimeout(ctx, stateReportTimeout)
	defer cancelSend()
	return a.Server.Report(sendCtx, report)
}
