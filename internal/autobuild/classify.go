package autobuild

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// buildInfo는 railpack prepare가 --info-out에 쓰는 결과에서 쓰는 부분이다.
type buildInfo struct {
	ResolvedPackages map[string]struct {
		ResolvedVersion string `json:"resolvedVersion"`
	} `json:"resolvedPackages"`
	Logs []struct{ Level, Msg string } `json:"logs"`
}

// detection은 감지 한 번의 결과다.
type detection struct {
	code           int
	output         string
	info           buildInfo
	hasInfo        bool
	phpUnavailable bool
}

func readDetection(dir string) (detection, error) {
	var d detection
	raw, err := readFile(filepath.Join(dir, "code"))
	if err == nil {
		d.code, err = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	if err != nil {
		return d, fmt.Errorf("read the detection result: %w", err)
	}
	output, err := readFile(filepath.Join(dir, "output"))
	if err != nil {
		return d, fmt.Errorf("read the detection output: %w", err)
	}
	d.output = strings.Trim(string(output), "\n")
	info, err := readFile(filepath.Join(dir, "info.json"))
	switch {
	case err == nil:
		// 쓰다 끊긴 파일이면 결과가 없는 것과 같다.
		d.hasInfo = json.Unmarshal(info, &d.info) == nil
	case !errors.Is(err, os.ErrNotExist):
		return d, fmt.Errorf("read the detection result: %w", err)
	}
	_, err = os.Lstat(filepath.Join(dir, "php-unavailable"))
	d.phpUnavailable = err == nil
	return d, nil
}

// verdict는 감지의 결과를 가른다. unavailable이면 Liftoff가 정해 받아 오는 것을 받지 못했으므로 다시 시도한다.
func (d detection) verdict() (unavailable bool, failure *deploy.Failure) {
	if d.code == 0 && d.hasInfo {
		return false, nil
	}
	if !d.hasInfo {
		return true, nil
	}
	for _, log := range d.info.Logs {
		if log.Level != "error" {
			continue
		}
		switch {
		case strings.HasPrefix(log.Msg, "Railpack could not determine how to build the app"):
			return false, deploy.Failf("could not find how to build the app").WithCode(deploy.BuildMethodMissing)
		case strings.HasPrefix(log.Msg, "No start command detected"):
			return false, deploy.Failf("could not find the start command").WithCode(deploy.StartCommandMissing)
		case versionsUnavailable(log.Msg), d.phpUnavailable:
			return true, nil
		}
	}
	return false, deploy.Failf("the automatic build could not be planned").WithCode(deploy.BuildFailed)
}

// missingVersion은 이어 쓰던 버전(previous)이 없어서 실패한 언어의 이름이다. 아니면 빈 문자열이다.
func (d detection) missingVersion(previous map[string]string) string {
	if d.code == 0 {
		return ""
	}
	for name, version := range previous {
		for _, log := range d.info.Logs {
			if log.Level == "error" && log.Msg == "failed to resolve version "+version+" of "+name {
				return name
			}
		}
	}
	return ""
}

// miseNetworkError는 mise가 버전 목록을 받지 못했을 때 마지막 오류에 쓰는 문구다. 없는 버전은 오류 없이 빈 목록으로 온다.
var miseNetworkError = regexp.MustCompile(`(?i)error sending request|timed out|timeout|connection (reset|refused|closed)|dns error|rate limit|HTTP status server error|\((403|408|429) `)

func versionsUnavailable(message string) bool {
	if !strings.Contains(message, "failed to run mise command") {
		return false
	}
	return slices.ContainsFunc(strings.Split(message, "\n"), func(line string) bool {
		return strings.Contains(line, "mise ERROR") && miseNetworkError.MatchString(line)
	})
}

// 이미지를 받지 못했을 때 BuildKit이 쓰는 문구.
var pullErrors = []string{"failed to resolve source metadata", "failed to do request", "failed to copy: ", "failed to authorize", "failed to fetch anonymous token", "failed to fetch oauth token", "unexpected status from", "toomanyrequests", "tls handshake timeout", "i/o timeout", "connection reset by peer", "unexpected eof"}

var imageRef = regexp.MustCompile(`docker-image://([^\s:]+(?::\d+/[^\s:@]+)?(?::[\w.-]+)?)|source metadata for ([^\s:]+(?::\d+/[^\s:@]+)?(?::[\w.-]+)?)`)

// imageUnavailable은 Liftoff나 Railpack이 정한 이미지를 받지 못한 실패인지다. 빌드 명령이 실패했거나,
// 받지 못한 이미지를 저장소의 railpack.json(config)이 정했으면 아니다.
func imageUnavailable(output, config string) bool {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "did not complete successfully: exit code") ||
		!slices.ContainsFunc(pullErrors, func(phrase string) bool { return strings.Contains(lower, phrase) }) {
		return false
	}
	for _, m := range imageRef.FindAllStringSubmatch(output, -1) {
		ref := strings.TrimPrefix(strings.TrimPrefix(m[1]+m[2], "docker.io/"), "library/")
		if strings.Contains(config, `"`+ref) || strings.Contains(config, "/"+ref) {
			return false
		}
	}
	return true
}

// languages는 이어 쓸 언어의 버전이다.
func (i *buildInfo) languages() map[string]string {
	versions := make(map[string]string, len(i.ResolvedPackages))
	for name, p := range i.ResolvedPackages {
		versions[name] = p.ResolvedVersion
	}
	return Languages(versions)
}

var (
	languageNames = []string{"bun", "deno", "dotnet", "elixir", "erlang", "gleam", "go", "java", "node", "php", "python", "ruby", "rust", "zig"}
	versionFormat = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
)

// Languages는 언어의 버전만 남긴다. 웹 서버 같은 도구는 이어 쓰지 않아 Railpack을 올리면 함께 바뀐다.
func Languages(versions map[string]string) map[string]string {
	kept := make(map[string]string, len(versions))
	for name, version := range versions {
		if slices.Contains(languageNames, name) && versionFormat.MatchString(version) {
			kept[name] = version
		}
	}
	return kept
}
