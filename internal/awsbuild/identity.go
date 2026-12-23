package awsbuild

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	"github.com/sena-1212/liftoff/internal/deploy"
)

// 빌드의 신원 증명은 빌드가 자기 역할로 미리 서명한 STS GetCallerIdentity 주소다. EKS 로그인 토큰(aws eks get-token)과 형식이
// 같고, 서버가 그 주소를 STS에 보내 누가 서명했는지 묻는다. 서명은 서버의 호스트를 넣은 헤더도 덮어, 다른 서비스에 보낸 증명을
// 여기에 쓰거나 그 반대로 쓸 수 없다. STS는 서명한 지 15분이 지난 주소를 거절한다.
// https://github.com/kubernetes-sigs/aws-iam-authenticator#api-authorization-from-outside-a-cluster
const (
	proofPrefix = "k8s-aws-v1."
	proofHeader = "x-k8s-aws-id"
	maxProof    = 16 << 10
)

var (
	// CodeBuild는 역할의 세션 이름을 AWSCodeBuild-<빌드 ID의 UUID>로 정한다. 문서에는 없고 실제 빌드에서 확인했다(2026-12-23).
	buildSession = regexp.MustCompile(`^arn:aws:sts::([0-9]{12}):assumed-role/([^/]+)/AWSCodeBuild-([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)
	serviceRole  = regexp.MustCompile(`^arn:aws:iam::([0-9]{12}):role/(?:.+/)?([^/]+)$`)
	// stsClient는 넘겨받은 서명을 다른 주소로 다시 보내지 않게 이동 응답을 따르지 않는다.
	stsClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
)

var _ deploy.BuildVerifier = (*Builder)(nil)

// VerifyBuild는 증명에 서명한 것이 이 프로젝트에서 지금 도는 빌드인지 확인하고 그 빌드 ID를 돌려준다. 세션 이름은 역할을 맡는
// 쪽이 정하므로, 역할도 CodeBuild가 그 빌드에 쓴 것과 같아야 한다. 그 역할은 CodeBuild만 맡을 수 있다(liftoff-infra).
func (b *Builder) VerifyBuild(ctx context.Context, proof string) (string, error) {
	query, err := proofQuery(proof)
	if err != nil {
		return "", refuse("%v", err)
	}
	arn, err := b.callerARN(ctx, query)
	if err != nil {
		return "", err
	}
	session := buildSession.FindStringSubmatch(arn)
	if session == nil {
		return "", refuse("the caller %q is not a CodeBuild session", arn)
	}
	id := b.project + ":" + session[3]
	out, err := b.builds.BatchGetBuilds(ctx, &codebuild.BatchGetBuildsInput{Ids: []string{id}})
	if err != nil {
		return "", fmt.Errorf("read the build of the caller: %w", err)
	}
	if out == nil || len(out.Builds) != 1 || aws.ToString(out.Builds[0].Id) != id {
		return "", refuse("no build %q", id)
	}
	if out.Builds[0].BuildComplete {
		return "", refuse("build %q has finished", id)
	}
	role := serviceRole.FindStringSubmatch(aws.ToString(out.Builds[0].ServiceRole))
	if role == nil || role[1] != session[1] || role[2] != session[2] {
		return "", refuse("the caller %q does not have the role of build %q", arn, id)
	}
	return id, nil
}

// refuse는 거절한 까닭을 붙인 ErrBuildIdentity다. 서버 로그에 남으므로 증명이나 서명을 넣지 않는다.
func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", deploy.ErrBuildIdentity, fmt.Sprintf(format, args...))
}

// proofQuery는 증명에서 STS에 보낼 쿼리만 꺼낸다. 주소는 서버가 정하므로 증명이 다른 곳을 가리켜도 그곳에 보내지 않고,
// GetCallerIdentity가 아닌 요청이나 서버 헤더를 서명하지 않은 요청은 받지 않는다.
func proofQuery(proof string) (string, error) {
	encoded, ok := strings.CutPrefix(proof, proofPrefix)
	if !ok || len(proof) > maxProof {
		return "", errors.New("not a signed caller identity request")
	}
	// 디코딩·주소 오류의 원문에는 서명이 들어갈 수 있어 쓰지 않는다.
	malformed := errors.New("malformed caller identity request")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", malformed
	}
	u, err := url.Parse(string(raw))
	if err != nil {
		return "", malformed
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", malformed
	}
	// 이름의 대소문자만 다른 값도 중복이다. 서버가 본 값과 STS가 쓰는 값이 갈리지 않게 한다(aws-iam-authenticator의 CVE-2022-2385).
	seen := map[string]bool{}
	for name, values := range query {
		name = strings.ToLower(name)
		switch name {
		case "action", "version", "x-amz-algorithm", "x-amz-credential", "x-amz-date", "x-amz-expires", "x-amz-security-token",
			"x-amz-signature", "x-amz-signedheaders":
		default:
			return "", errors.New("unexpected parameter")
		}
		if len(values) != 1 || seen[name] {
			return "", errors.New("repeated parameter")
		}
		seen[name] = true
	}
	signed := strings.Split(query.Get("X-Amz-SignedHeaders"), ";")
	if query.Get("Action") != "GetCallerIdentity" || !slices.Contains(signed, proofHeader) {
		return "", errors.New("not a caller identity request for this server")
	}
	return u.RawQuery, nil
}

// callerARN은 서명한 요청을 STS에 보내 서명한 역할 세션을 묻는다. 오류에는 서명이 든 주소를 넣지 않는다.
func (b *Builder) callerARN(ctx context.Context, query string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.stsURL+"?"+query, nil)
	if err != nil {
		return "", refuse("malformed caller identity request")
	}
	server, _, _ := strings.Cut(strings.TrimPrefix(b.logURL, "https://"), "/")
	req.Header.Set(proofHeader, server)
	req.Header.Set("Accept", "application/json")
	resp, err := stsClient.Do(req)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return "", fmt.Errorf("ask AWS STS for the caller: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", fmt.Errorf("read the AWS STS response: %w", err)
	}
	var answer struct {
		Error struct {
			Code string
		}
		GetCallerIdentityResponse struct {
			GetCallerIdentityResult struct {
				Arn string
			}
		}
	}
	parsed := json.Unmarshal(body, &answer)
	_, throttled := retry.DefaultThrottleErrorCodes[answer.Error.Code]
	switch {
	case resp.StatusCode == http.StatusOK && parsed == nil:
		return answer.GetCallerIdentityResponse.GetCallerIdentityResult.Arn, nil
	case resp.StatusCode/100 == 4 && resp.StatusCode != http.StatusTooManyRequests && !throttled:
		return "", refuse("AWS STS refused the signature: status %d, code %q", resp.StatusCode, answer.Error.Code)
	default:
		return "", fmt.Errorf("AWS STS answered with status %d", resp.StatusCode)
	}
}
