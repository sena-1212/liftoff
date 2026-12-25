package protocol_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// 서버와 에이전트는 따로 출시되고 명령은 DB에도 남는다. 명령의 내용과 결과가 지금 오가는 글자 그대로인지 본다.
// 이 시험이 실패하면 기대값이 아니라 형식을 되돌린다. 새 필드는 없어도 되는 값으로만 더한다.
func TestCommandJSONIsFixed(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, tt := range map[string]struct {
		value any
		json  string
	}{
		"build": {
			deploy.BuildRequest{DeploymentID: 7, AppID: 3, AppName: "blog", RepoURL: "https://github.com/o/r", Branch: "main", CommitSHA: "abc", NeedsSourceCredential: true},
			`{"DeploymentID":7,"AppID":3,"AppName":"blog","RepoURL":"https://github.com/o/r","Branch":"main","CommitSHA":"abc","NeedsSourceCredential":true}`,
		},
		"build with variables": {
			deploy.BuildRequest{HasEnv: true},
			`{"DeploymentID":0,"AppID":0,"AppName":"","RepoURL":"","Branch":"","CommitSHA":"","HasEnv":true}`,
		},
		"build without values": {
			deploy.BuildRequest{},
			`{"DeploymentID":0,"AppID":0,"AppName":"","RepoURL":"","Branch":"","CommitSHA":""}`,
		},
		"build result": {
			protocol.BuildResult{Timing: &deploy.BuildTiming{StartedAt: at, FinishedAt: at, Waived: true}, Code: deploy.BuildFailed, Detail: &deploy.ReasonDetail{Output: "make"}, Image: "blog:abc", CommitSHA: "abc"},
			`{"timing":{"started_at":"2026-01-02T03:04:05Z","finished_at":"2026-01-02T03:04:05Z","waived":true},"code":"build_failed","detail":{"output":"make"},"image":"blog:abc","commit_sha":"abc"}`,
		},
		"start": {
			deploy.ContainerSpec{Port: 8080, Name: "liftoff-blog-7", Image: "blog:abc", AppID: 3, AppName: "blog", DeploymentID: 7},
			`{"Port":8080,"Name":"liftoff-blog-7","Image":"blog:abc","AppID":3,"AppName":"blog","DeploymentID":7}`,
		},
		"start with variables": {
			deploy.ContainerSpec{HasEnv: true},
			`{"Port":0,"Name":"","Image":"","AppID":0,"AppName":"","DeploymentID":0,"HasEnv":true}`,
		},
		"start without values": {
			deploy.ContainerSpec{},
			`{"Port":0,"Name":"","Image":"","AppID":0,"AppName":"","DeploymentID":0}`,
		},
		"start result": {
			protocol.StartResult{Interruption: protocol.Interruption{Interrupted: true}, Code: deploy.StartFailed, ImageMissing: true},
			`{"interrupted":true,"code":"start_failed","image_missing":true}`,
		},
		"switch and register": {
			protocol.SwitchPayload{DeploymentID: 7, AppName: "blog", Host: "blog.localhost", Container: "liftoff-blog-7", Port: 8080, HealthPath: "/up", DeployTimeout: 45 * time.Second},
			`{"DeploymentID":7,"AppName":"blog","Host":"blog.localhost","Container":"liftoff-blog-7","Port":8080,"HealthPath":"/up","DeployTimeout":45000000000}`,
		},
		"switch result": {
			protocol.SwitchResult{Code: deploy.HealthFailed, Call: deploy.CallRejected, Reason: "unhealthy", ProxyInstance: "p1", CallProxy: "p2", TargetKnown: true, Target: "liftoff-blog-6"},
			`{"code":"health_failed","Call":"rejected","Reason":"unhealthy","ProxyInstance":"p1","CallProxy":"p2","TargetKnown":true,"Target":"liftoff-blog-6"}`,
		},
		"switch result without values": {
			protocol.SwitchResult{},
			`{"Call":"","Reason":"","ProxyInstance":"","CallProxy":"","TargetKnown":false,"Target":""}`,
		},
		"observe result": {
			protocol.ObserveResult{SwitchResult: protocol.SwitchResult{Call: deploy.CallMissing, TargetKnown: true}, Container: &protocol.ContainerStatus{State: protocol.ContainerRunning}},
			`{"Call":"missing","Reason":"","ProxyInstance":"","CallProxy":"","TargetKnown":true,"Target":"","container":{"state":"running"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.json {
				t.Errorf("sent %s\nwant %s", data, tt.json)
			}
			read := reflect.New(reflect.TypeOf(tt.value))
			if err := json.Unmarshal([]byte(tt.json), read.Interface()); err != nil {
				t.Fatal(err)
			}
			if got := read.Elem().Interface(); !reflect.DeepEqual(got, tt.value) {
				t.Errorf("read %+v, want %+v", got, tt.value)
			}
		})
	}
}

// 명령에는 환경 변수가 있다는 표시만 있고 이름과 값은 없다.
func TestCommandsCarryNoEnv(t *testing.T) {
	vars := []deploy.EnvVar{{Name: "API_KEY", Value: "SECRET", Secret: true}}
	for _, v := range []any{
		deploy.BuildRequest{HasEnv: true, Env: func(context.Context) ([]deploy.EnvVar, error) { return vars, nil }},
		deploy.ContainerSpec{HasEnv: true, Env: vars},
	} {
		data, err := json.Marshal(v)
		if err != nil || !strings.Contains(string(data), `"HasEnv":true`) || strings.Contains(string(data), "SECRET") || strings.Contains(string(data), "API_KEY") {
			t.Errorf("%T = %s, %v", v, data, err)
		}
	}
}
