package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// appWork는 받아서 아직 끝내지 않은 명령(자리를 기다리는 것 포함)을 앱 ID와 함께 적어 둔다.
type appWork struct {
	mu      sync.Mutex
	entries map[string]*workEntry // 명령 ID → 진행 중인 명령
}

type workEntry struct {
	appID  int64
	cancel func()
	done   chan struct{}
}

// 서버의 취소나 retire가 그 명령만 멈췄다는 표시. 에이전트가 멈춰서 끝난 것과 구분한다.
var errCommandCanceled = errors.New("command canceled")

// appOf는 명령의 내용에서 앱 ID를 읽는다(build·start는 "AppID", 나머지는 "app_id"). 없으면 0이다.
func appOf(cmd protocol.CommandMessage) int64 {
	var payload struct {
		AppID  int64 `json:"app_id"`
		Legacy int64 `json:"AppID"`
	}
	if json.Unmarshal(cmd.Payload, &payload) != nil {
		return 0
	}
	if payload.AppID != 0 {
		return payload.AppID
	}
	return payload.Legacy
}

// begin은 받은 명령을 적고 그 명령만 취소할 수 있는 ctx를 돌려준다. 앱 ID를 모르는 명령은 적지 않는다.
func (w *appWork) begin(ctx context.Context, cmd protocol.CommandMessage) context.Context {
	appID := appOf(cmd)
	if appID == 0 {
		return ctx
	}
	ctx, cancel := context.WithCancelCause(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.entries == nil {
		w.entries = map[string]*workEntry{}
	}
	w.entries[cmd.ID] = &workEntry{appID: appID, cancel: func() { cancel(errCommandCanceled) }, done: make(chan struct{})}
	return ctx
}

// end는 명령의 실행이 끝났다고 적는다.
func (w *appWork) end(commandID string) {
	w.mu.Lock()
	entry := w.entries[commandID]
	delete(w.entries, commandID)
	w.mu.Unlock()
	if entry != nil {
		entry.cancel()
		close(entry.done)
	}
}

// stopOthers는 그 앱의 다른 명령(except 제외)을 취소하고 모두 끝날 때까지 기다린다. ctx가 먼저 끝나면 오류다.
func (w *appWork) stopOthers(ctx context.Context, appID int64, except string) error {
	w.mu.Lock()
	var waiting []*workEntry
	for id, entry := range w.entries {
		if entry.appID == appID && id != except {
			entry.cancel()
			waiting = append(waiting, entry)
		}
	}
	w.mu.Unlock()
	for _, entry := range waiting {
		select {
		case <-entry.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// retire는 일시 중지하거나 삭제하는 앱의 경로와 컨테이너를, RemoveImages면 이미지와 네트워크도 지우고 남은 것을 알린다.
// 이미 없는 것은 지운 것으로 보므로 다시 받아도 이어서 끝낸다. DryRun이면 읽기만 한다.
// grantWindow 안에 시작하지 못하면 지우지 않고, 시작했으면 시간을 넘겨도 끝까지 한다.
func (a *Agent) retire(ctx context.Context, cmd protocol.CommandMessage) (result any, skipped bool, err error) {
	var payload protocol.RetirePayload
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return nil, false, deploy.Failf("invalid retire payload: %v", err)
	}
	switch {
	case a.Containers == nil:
		return nil, false, deploy.Failf("nothing removed: this agent cannot list containers")
	case payload.RemoveImages && a.Resources == nil:
		return nil, false, deploy.Failf("nothing removed: this agent cannot remove the images and networks of an app")
	}
	var handle string
	var remove func(context.Context) error
	if !payload.DryRun {
		prepare, cancel := context.WithTimeout(ctx, callTimeout)
		handle, remove, err = a.Proxy.PrepareRemove(prepare, payload.AppName)
		cancel()
		if err != nil || handle == "" || remove == nil {
			return nil, false, deploy.Failf("nothing removed: could not prepare proxy removal: %v", err)
		}
	}
	asked := time.Now()
	if granted, err := a.grant(ctx, cmd.ID, handle, nil, "granted"); err != nil || !granted {
		return nil, !granted && err == nil, err
	}
	if payload.DryRun {
		res, err := a.retireRemaining(ctx, payload)
		if err != nil {
			return nil, false, deploy.Failf("nothing removed: %v", err)
		}
		return res, false, nil
	}
	if payload.RemoveImages {
		// 무효가 된 명령이 이 정리 뒤에 끝나 이미지를 남기지 않게 먼저 멈춘다.
		stopCtx, cancel := context.WithDeadline(ctx, asked.Add(grantWindow))
		err := a.work.stopOthers(stopCtx, payload.AppID, cmd.ID)
		cancel()
		if err != nil {
			return nil, false, deploy.Failf("nothing removed: other commands of the app did not stop in time: %v", err)
		}
	}
	if elapsedSince(asked) > grantWindow {
		return nil, false, deploy.Failf("nothing removed: more than %s passed since permission was requested", grantWindow)
	}
	a.hold(ctx, "retire")
	// 일부만 지워졌을 수 있어 오류를 확실한 실패로 알리지 않는다. 서버가 다시 보낸다.
	if err := a.retireApp(ctx, payload, remove); err != nil {
		return nil, false, err
	}
	res, err := a.retireRemaining(ctx, payload)
	if err != nil {
		return nil, false, err
	}
	return res, false, nil
}

// retireApp은 경로, 컨테이너, 이미지와 네트워크 순서로 지운다. 경로를 지우지 못하면 멈춘다.
// 컨테이너가 하나라도 남으면 이미지와 네트워크는 다음에 지운다.
func (a *Agent) retireApp(ctx context.Context, payload protocol.RetirePayload, remove func(context.Context) error) error {
	call := func(what string, f func(context.Context) error) error {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		if err := f(callCtx); err != nil {
			return fmt.Errorf("%s: %v", what, err) // %v: 확실한 실패(deploy.Failure)로 전해지지 않게 한다
		}
		return nil
	}
	if err := call("remove the proxy route", remove); err != nil {
		return err
	}
	var names []string
	if err := call("list containers", func(ctx context.Context) (err error) {
		names, err = a.Containers.List(ctx, payload.AppID, payload.AppName)
		return err
	}); err != nil {
		return err
	}
	var failed []error
	for _, name := range names {
		stop := payload.StopTimeouts[name]
		removeCtx, cancel := context.WithTimeout(ctx, removeTimeout(stop))
		err := a.Runtime.Remove(removeCtx, name, deploy.WithStopTimeout(stop))
		cancel()
		if err != nil {
			a.Log.Warn("retire could not remove a container", "container", name, "error", err)
			failed = append(failed, fmt.Errorf("remove container %s: %v", name, err))
		}
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	if !payload.RemoveImages {
		return nil
	}
	if err := call("remove images", func(ctx context.Context) error {
		return a.Resources.RemoveAppImages(ctx, payload.AppID, payload.AppName)
	}); err != nil {
		return err
	}
	return call("remove the app network", func(ctx context.Context) error {
		return a.Resources.RemoveAppNetworks(ctx, payload.AppID, payload.AppName)
	})
}

// retireRemaining은 앱의 남은 경로·컨테이너·이미지·네트워크를 읽는다.
func (a *Agent) retireRemaining(ctx context.Context, payload protocol.RetirePayload) (protocol.RetireResult, error) {
	res := protocol.RetireResult{Targets: []string{}, Containers: []string{}, Images: []string{}, Networks: []string{}}
	read := func(what string, into *[]string, f func(context.Context) ([]string, error)) error {
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		got, err := f(callCtx)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v", what, err)
		}
		if got != nil {
			*into = got
		}
		return nil
	}
	if err := read("proxy target", &res.Targets, func(ctx context.Context) ([]string, error) {
		return a.Proxy.Targets(ctx, payload.AppName)
	}); err != nil {
		return res, err
	}
	if err := read("containers", &res.Containers, func(ctx context.Context) ([]string, error) {
		return a.Containers.List(ctx, payload.AppID, payload.AppName)
	}); err != nil {
		return res, err
	}
	if !payload.RemoveImages {
		return res, nil
	}
	if err := read("images", &res.Images, func(ctx context.Context) ([]string, error) {
		return a.Resources.AppImages(ctx, payload.AppID, payload.AppName)
	}); err != nil {
		return res, err
	}
	err := read("networks", &res.Networks, func(ctx context.Context) ([]string, error) {
		return a.Resources.AppNetworks(ctx, payload.AppID, payload.AppName)
	})
	return res, err
}

// cancel은 명령을 취소한다. 이미 끝난 명령에는 영향이 없다.
func (w *appWork) cancel(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if entry := w.entries[id]; entry != nil {
		entry.cancel()
	}
}
