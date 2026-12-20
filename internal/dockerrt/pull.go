package dockerrt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/sena-1212/liftoff/internal/agent"
)

var _ agent.ImagePuller = (*Runtime)(nil)

func (r *Runtime) EnsureImage(ctx context.Context, ref string) error {
	if _, err := r.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return r.pullFailure(ctx, "inspect local image", err, "")
	}

	auth, anonymousReason, err := readRegistryAuth(r.RegistryConfig, ref)
	if err != nil {
		return err
	}
	response, err := r.cli.ImagePull(ctx, ref, client.ImagePullOptions{RegistryAuth: auth})
	if err != nil {
		err = r.pullFailure(ctx, "request Docker pull", err, auth)
	} else if err = response.Wait(ctx); err != nil {
		err = r.pullFailure(ctx, "wait for Docker pull", err, auth)
	}
	if err != nil && anonymousReason != "" {
		return fmt.Errorf("%w (%s)", err, anonymousReason)
	}
	return err
}

func readRegistryAuth(path, ref string) (auth, anonymousReason string, err error) {
	if path == "" {
		return "", "LIFTOFF_REGISTRY_CONFIG is unset", nil
	}
	// 호스트가 갱신한 config.json을 쓰기 위해 받을 때마다 다시 연다.
	data, err := os.ReadFile(path) // #nosec G304 -- 운영자가 이미지 받기용으로 지정한 경로다.
	if errors.Is(err, os.ErrNotExist) {
		return "", "registry config file is missing", nil
	}
	if err != nil {
		return "", "", errors.New("cannot read registry config file")
	}
	var config struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if json.Unmarshal(data, &config) != nil {
		return "", "", errors.New("invalid registry config JSON")
	}

	host, _, explicit := strings.Cut(ref, "/")
	if !explicit || (host != "localhost" && !strings.ContainsAny(host, ".:")) || host == "index.docker.io" {
		host = "docker.io"
	}
	entry, ok := config.Auths[host]
	if !ok && host == "docker.io" {
		entry, ok = config.Auths["https://index.docker.io/v1/"]
	}
	if !ok {
		return "", "registry host is missing from config auths", nil
	}
	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	username, password, valid := strings.Cut(string(decoded), ":")
	if err != nil || !valid {
		return "", "", errors.New("invalid registry config auth entry")
	}
	auth, err = authconfig.Encode(registry.AuthConfig{Username: username, Password: password, ServerAddress: host})
	if err != nil {
		return "", "", errors.New("cannot encode registry authentication")
	}
	return auth, "", nil
}

// 원문에는 이미지 이름과 주소도 들어 있다. 앱 이름은 소문자·숫자·-이고 이미지 이름에서 앞에 / 나 - 가 오므로,
// 문구는 기호나 공백이 든 것으로 찾고, 한 단어로 된 것은 앞뒤가 문장의 경계일 때만 찾는다.
var (
	pullUnauthorized = pullWord("unauthorized")
	pullRateLimited  = pullWord("toomanyrequests")
	pullEOF          = pullWord("eof")
	pullDenied       = regexp.MustCompile(`(?:^|: )denied: `)
	pullHTTPStatus   = regexp.MustCompile(`unexpected (?:http )?status.*: (403|5[0-9]{2})\b` +
		`|parsing http (403|5[0-9]{2}) response` +
		`|(?:^|[ :])(403|5[0-9]{2}) (?:forbidden|internal server error|bad gateway|service unavailable|gateway time-?out)\b`)
)

func pullWord(word string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\s:"'(])` + word + `(?:$|[\s:,."')])`)
}

// Docker 원문은 인증 정보를 제거한 뒤 에이전트 로그에만 남긴다.
var (
	pullUserInfo      = regexp.MustCompile(`(https?://)[^/\s]+@`)
	pullQuery         = regexp.MustCompile(`(https?://[^?\s]+)\?[^\s]+`)
	pullAuthorization = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s]+`)
)

func (r *Runtime) pullFailure(ctx context.Context, action string, err error, header string) error {
	if r.log != nil {
		message := pullUserInfo.ReplaceAllString(err.Error(), "${1}[redacted]@")
		message = pullQuery.ReplaceAllString(message, "${1}?[redacted]")
		message = pullAuthorization.ReplaceAllString(message, "${1} [redacted]")
		if header != "" {
			auth, decodeErr := authconfig.Decode(header)
			if decodeErr != nil {
				message = "[redacted]"
			} else {
				raw := base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Password))
				for _, secret := range []string{header, raw, auth.Password, auth.Username, auth.IdentityToken, auth.RegistryToken} {
					if secret != "" {
						message = strings.ReplaceAll(message, secret, "[redacted]")
					}
				}
			}
		}
		r.log.WarnContext(ctx, action, "error", message)
	}
	return imagePullError(action, err)
}

// imagePullError는 인증 값을 담을 수 있는 Docker와 레지스트리의 원문을 보고하지 않는다.
func imagePullError(action string, err error) error {
	message := strings.ToLower(err.Error())
	// 형식마다 묶음이 따로 있고 하나만 채워진다.
	var status string
	if match := pullHTTPStatus.FindStringSubmatch(message); match != nil {
		status = strings.Join(match[1:], "")
	}
	mentions := func(phrases ...string) bool {
		return slices.ContainsFunc(phrases, func(phrase string) bool { return strings.Contains(message, phrase) })
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", action, context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", action, context.Canceled)
	case mentions("no space left on device"):
		return fmt.Errorf("%s: no space left on device", action)
	case pullRateLimited.MatchString(message), mentions("too many requests"):
		return fmt.Errorf("%s: registry rate limit exceeded", action)
	case mentions("no such host", "server misbehaving", "temporary failure in name resolution"):
		return fmt.Errorf("%s: registry host name could not be resolved", action)
	case mentions("i/o timeout", "handshake timeout", "deadline exceeded", "connection timed out", "timeout exceeded", "request canceled while waiting for connection"):
		return fmt.Errorf("%s: connection timed out", action)
	case mentions("x509:", "tls: ", "server gave http response to https client"):
		return fmt.Errorf("%s: TLS or certificate error", action)
	case mentions("connection reset by peer", "broken pipe", "use of closed network connection"), pullEOF.MatchString(message):
		return fmt.Errorf("%s: connection was interrupted", action)
	case status == "403":
		return fmt.Errorf("%s: registry denied access (HTTP 403)", action)
	case status != "":
		return fmt.Errorf("%s: registry server error (HTTP %s)", action, status)
	case errdefs.IsUnauthorized(err), errdefs.IsPermissionDenied(err),
		pullUnauthorized.MatchString(message), pullDenied.MatchString(message),
		mentions("authentication required", "no basic auth credentials", "access denied"):
		return fmt.Errorf("%s: registry authentication or access denied", action)
	case errdefs.IsNotFound(err), mentions("manifest unknown"):
		return fmt.Errorf("%s: %w", action, agent.ErrImageMissing)
	case mentions("manifest for ") && mentions("not found"):
		return fmt.Errorf("%s: image not found", action)
	case errdefs.IsUnavailable(err), mentions("connection refused"):
		return fmt.Errorf("%s: connection unavailable", action)
	default:
		return fmt.Errorf("%s: Docker returned an error", action)
	}
}
