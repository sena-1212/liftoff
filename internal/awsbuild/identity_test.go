package awsbuild

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cb "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	"github.com/sena-1212/liftoff/internal/deploy"
)

const (
	proofUUID   = "f4160842-4472-4d60-b24b-4377504456da"
	proofValues = "Action=GetCallerIdentity&Version=2011-06-15&X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIDEXAMPLE%2F20261223%2Fap-northeast-2%2Fsts%2Faws4_request" +
		"&X-Amz-Date=20261223T045650Z&X-Amz-Expires=60&X-Amz-SignedHeaders=host%3Bx-k8s-aws-id&X-Amz-Security-Token=session&X-Amz-Signature=signature-value"
	buildRole = "arn:aws:iam::123456789012:role/liftoff-app-build"
)

// signedURL은 aws eks get-token이 내는 값의 형식이다.
func signedURL(u string) string {
	return "k8s-aws-v1." + base64.RawURLEncoding.EncodeToString([]byte(u))
}

func callerAnswer(session string) string {
	return fmt.Sprintf(`{"GetCallerIdentityResponse":{"GetCallerIdentityResult":{"Account":"123456789012","Arn":"arn:aws:sts::%s"}}}`, session)
}

// 7단위 기준 16: 이 프로젝트에서 지금 도는 빌드가 서명한 증명만 그 빌드의 ID가 된다. AWS에 확인하지 못한 것은 거절과 구분하고,
// 그 오류에는 서명이 없다.
func TestVerifyBuild(t *testing.T) {
	session := "123456789012:assumed-role/liftoff-app-build/AWSCodeBuild-" + proofUUID
	running := cb.Build{ServiceRole: aws.String(buildRole)}
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		build   cb.Build
		readErr error
		want    string // 비어 있으면 거절
		unknown bool   // 확인하지 못함
		reason  string // 오류에 남는 까닭
	}{
		{name: "running build", status: 200, body: callerAnswer(session), build: running, want: "liftoff:" + proofUUID},
		{name: "role with a path", status: 200, body: callerAnswer(session), build: cb.Build{ServiceRole: aws.String("arn:aws:iam::123456789012:role/ci/liftoff-app-build")}, want: "liftoff:" + proofUUID},
		{name: "finished build", status: 200, body: callerAnswer(session), build: cb.Build{ServiceRole: aws.String(buildRole), BuildComplete: true}, reason: "has finished"},
		// 세션 이름은 역할을 맡는 쪽이 정한다.
		{name: "another role with the session name", status: 200, body: callerAnswer("123456789012:assumed-role/admin/AWSCodeBuild-" + proofUUID), build: running, reason: "role of build"},
		{name: "same role name in another account", status: 200, body: callerAnswer("210987654321:assumed-role/liftoff-app-build/AWSCodeBuild-" + proofUUID), build: running},
		{name: "another session of the role", status: 200, body: callerAnswer("123456789012:assumed-role/liftoff-app-build/someone"), build: running, reason: "not a CodeBuild session"},
		{name: "user", status: 200, body: callerAnswer("123456789012:user/AWSCodeBuild-" + proofUUID), build: running},
		{name: "wrong signature", status: 403, body: `{"Error":{"Code":"SignatureDoesNotMatch"}}`, build: running, reason: "SignatureDoesNotMatch"},
		{name: "expired", status: 403, body: `{"Error":{"Code":"ExpiredToken"}}`, build: running},
		{name: "redirect", status: 302, build: running, unknown: true},
		{name: "throttled", status: 400, body: `{"Error":{"Code":"Throttling"}}`, build: running, unknown: true},
		{name: "STS unavailable", status: 503, body: "<html>", build: running, unknown: true},
		{name: "CodeBuild unavailable", status: 200, body: callerAnswer(session), readErr: errors.New("unavailable"), unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" || r.URL.RawQuery != proofValues || "https://"+r.Header.Get("X-K8s-Aws-Id") != testPublicURL {
					t.Errorf("STS request = %s, server %q", r.URL, r.Header.Get("X-K8s-Aws-Id"))
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer sts.Close()
			b := withOptions(t, testBuilder(fakeBuilds{poll: func(_ context.Context, id string) (cb.Build, error) {
				if id != "liftoff:"+proofUUID {
					t.Errorf("read build %q", id)
				}
				return tc.build, tc.readErr
			}}, fakeImages{}), WithPublicURL(testPublicURL))
			b.stsURL = sts.URL + "/"
			got, err := b.VerifyBuild(t.Context(), signedURL("https://sts.ap-northeast-2.amazonaws.com/?"+proofValues))
			if got != tc.want || (err == nil) != (tc.want != "") || (err != nil && errors.Is(err, deploy.ErrBuildIdentity) == tc.unknown) {
				t.Errorf("VerifyBuild = %q, %v", got, err)
			}
			if err != nil && (!strings.Contains(err.Error(), tc.reason) || strings.Contains(err.Error(), "signature-value")) {
				t.Errorf("error = %v; want the reason %q without the signature", err, tc.reason)
			}
		})
	}

	b := withOptions(t, testBuilder(fakeBuilds{}, fakeImages{}), WithPublicURL(testPublicURL))
	b.stsURL = "http://127.0.0.1:1/"
	if _, err := b.VerifyBuild(t.Context(), signedURL("https://x/?"+proofValues)); err == nil || errors.Is(err, deploy.ErrBuildIdentity) ||
		strings.Contains(err.Error(), "signature-value") || strings.Contains(err.Error(), "session") {
		t.Errorf("error without STS = %v; want one without the signed request", err)
	}
}

// 서버는 자기에게 서명한 GetCallerIdentity만, 정해진 STS 주소에만 보낸다.
func TestVerifyBuildRejectsOtherRequests(t *testing.T) {
	asked := 0
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked++ }))
	defer sts.Close()
	b := withOptions(t, testBuilder(fakeBuilds{}, fakeImages{}), WithPublicURL(testPublicURL))
	b.stsURL = sts.URL + "/"
	const host = "https://sts.ap-northeast-2.amazonaws.com/?"
	for name, proof := range map[string]string{
		"empty":                            "",
		"not a proof":                      "build-token",
		"not base64":                       "k8s-aws-v1.***",
		"not a URL":                        signedURL("://"),
		"no query":                         signedURL("https://sts.ap-northeast-2.amazonaws.com/"),
		"another action":                   signedURL(host + strings.Replace(proofValues, "GetCallerIdentity", "GetSessionToken", 1)),
		"repeated action":                  signedURL(host + proofValues + "&Action=AssumeRole"),
		"repeated action in another case":  signedURL(host + proofValues + "&action=AssumeRole"),
		"repeated headers in another case": signedURL(host + proofValues + "&x-amz-signedheaders=host"),
		"unknown parameter":                signedURL(host + proofValues + "&RoleArn=x"),
		"no server header":                 signedURL(host + strings.Replace(proofValues, "%3Bx-k8s-aws-id", "", 1)),
		"too long":                         signedURL(host + proofValues + "&X-Amz-Extra=" + strings.Repeat("x", maxProof)),
	} {
		if id, err := b.VerifyBuild(t.Context(), proof); id != "" || !errors.Is(err, deploy.ErrBuildIdentity) {
			t.Errorf("%s: VerifyBuild = %q, %v", name, id, err)
		}
	}
	if asked != 0 {
		t.Errorf("STS was asked %d times", asked)
	}
}
