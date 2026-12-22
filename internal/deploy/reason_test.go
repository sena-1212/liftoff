package deploy_test

import (
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 기준 14: 코드가 없는 실패는 Liftoff 쪽 문제다. 성공과 코드가 있는 실패는 그 값을 그대로 쓴다.
func TestFailureCodeDefaultsToLiftoff(t *testing.T) {
	for _, tc := range []struct {
		res  deploy.Result
		want deploy.ReasonCode
	}{
		{deploy.Result{Outcome: deploy.Failed}, deploy.Liftoff},
		{deploy.Result{Outcome: deploy.Failed, Code: deploy.StartFailed}, deploy.StartFailed},
		{deploy.Result{Outcome: deploy.Succeeded}, ""},
		{deploy.Result{Outcome: deploy.Unknown}, ""},
	} {
		if got := tc.res.FailureCode(); got != tc.want {
			t.Errorf("%+v.FailureCode() = %q, want %q", tc.res, got, tc.want)
		}
	}
}

// 기준 10·14·16: 사용자 코드의 빌드 실패는 가린 출력 끝과 함께 build_failed이고, Docker·레지스트리 쪽 실패는 코드 없이(Liftoff 쪽)
// 빌드 출력도 사용자 세부값으로 내보내지 않는다. 어느 쪽이든 내부 문구의 자격 증명은 가린다.
func TestBuildErrorSeparatesUserAndLiftoffFailures(t *testing.T) {
	user := deploy.BuildError("RUN make\nerror: undefined: foo AKIAIOSFODNN7EXAMPLE")
	if user.Code != deploy.BuildFailed || user.Detail == nil || user.Detail.Output != "RUN make\nerror: undefined: foo [redacted]" {
		t.Fatalf("user failure = %+v %+v", user, user.Detail)
	}
	// Dockerfile 단계가 실패했으면 그 단계가 연결 오류를 출력했어도 사용자 코드 실패다.
	for _, output := range []string{
		"#9 [5/6] RUN go test ./...\ndial tcp [::1]:6379: connect: connection refused\nERROR: process \"/bin/sh -c go test ./...\" did not complete successfully: exit code: 1",
		"Step 5/6 : RUN bundle exec rake assets:precompile\nPG::ConnectionBad: connection refused\nThe command '/bin/sh -c bundle exec rake assets:precompile' returned a non-zero code: 1",
		"#9 [5/6] RUN npm ci\nwrite /var/lib/docker/tmp: no space left on device\nERROR: process \"/bin/sh -c npm ci\" did not complete successfully: exit code: 1",
	} {
		if f := deploy.BuildError(output); f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output == "" {
			t.Errorf("BuildError(%q) = code %q detail %+v, want a user build failure with output", output, f.Code, f.Detail)
		}
	}
	for _, output := range []string{
		"Cannot connect to the Docker daemon at unix:///var/run/docker.sock",
		"error during connect: Post http://docker/build",
		"write /var/lib/docker/tmp: no space left on device",
		"failed to authorize: 123456789012.dkr.ecr.ap-northeast-2.amazonaws.com denied",
		"failed to fetch oauth token: unexpected status",
		"toomanyrequests: You have reached your pull rate limit",
		"net/http: TLS handshake timeout",
		"dial tcp 10.0.3.7:443: connect: connection refused",
		"failed to dial gRPC",
	} {
		f := deploy.BuildError(output)
		if f.Code != "" || f.Detail != nil {
			t.Errorf("BuildError(%q) = code %q detail %+v, want a Liftoff failure", output, f.Code, f.Detail)
		}
		for _, secret := range []string{"123456789012", "10.0.3.7"} {
			if strings.Contains(f.Reason, secret) {
				t.Errorf("BuildError(%q).Reason = %q leaks %s", output, f.Reason, secret)
			}
		}
	}
}

func TestBuildErrorUsesOriginalOutput(t *testing.T) {
	var secrets deploy.Secrets
	secrets.Add("returned a non-zero code")
	f := secrets.BuildError("connection refused\nreturned a non-zero code 1")
	if f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != "connection refused\n[redacted] 1" || strings.Contains(f.Reason, "returned") {
		t.Errorf("user failure = %+v", f)
	}
	if f := deploy.BuildError("token=connection refused"); f.Code != "" || f.Detail != nil || strings.Contains(f.Reason, "connection") {
		t.Errorf("platform failure = %+v", f)
	}
}
