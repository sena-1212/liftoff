package autobuild

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// buildInfo는 railpack prepare가 --info-out에 쓰는 결과에서 쓰는 부분이다.
type buildInfo struct {
	ResolvedPackages map[string]struct {
		ResolvedVersion string `json:"resolvedVersion"`
		Source          string `json:"source"`
	} `json:"resolvedPackages"`
	Logs     []struct{ Level, Msg string } `json:"logs"`
	Metadata struct{ Providers string }    `json:"metadata"`
}

func (i buildInfo) isJava() bool {
	return slices.Contains(strings.Split(i.Metadata.Providers, ","), "java")
}

// previousVersion은 --previous로 준 버전을 썼을 때 Railpack이 적는 출처다.
const previousVersion = "previous installed version"

// detection은 감지 한 번의 결과다.
type detection struct {
	code           int
	output         string
	info           buildInfo
	hasInfo        bool
	phpUnavailable bool
	// Java면 mise가 설치할 수 있는 JDK의 목록과, 저장소의 버전 파일에서 mise가 읽은 버전.
	jdks, jdk string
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
	jdks, _ := readFile(filepath.Join(dir, "jdks"))
	jdk, _ := readFile(filepath.Join(dir, "jdk"))
	d.jdks, d.jdk = string(jdks), string(jdk)
	return d, nil
}

// verdict는 감지의 결과를 가른다. missed면 Liftoff가 정해 받아 오는 것을 받지 못했으므로 다시 시도한다.
func (d detection) verdict() (missed bool, failure *deploy.Failure) {
	if d.code == 0 && d.hasInfo {
		return d.info.isJava() && strings.TrimSpace(d.jdks) == "", nil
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
// 문구는 언어마다 달라, 목록을 받지 못한 것이 아닌 오류에 그 언어와 버전이 함께 있는지로 본다.
func (d detection) missingVersion(previous map[string]string) string {
	if missed, failure := d.verdict(); missed || failure == nil || failure.Code != deploy.BuildFailed {
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(previous)) {
		for _, log := range d.info.Logs {
			if log.Level == "error" && hasWord(log.Msg, name) && hasWord(log.Msg, previous[name]) {
				return name
			}
		}
	}
	return ""
}

// installGone은 mise와 mise가 부르는 설치 도구가 그 버전을 받을 곳이 없을 때 쓰는 문구다.
var installGone = regexp.MustCompile(`404 Not Found|\(404 from |no metadata found for version|definition not found|could not download nonexistent|Could not find `)

// miseInstall은 언어를 설치하는 단계가 실패했을 때 BuildKit이 쓰는 문구다.
var miseInstall = regexp.MustCompile(`process ".*\bmise install\b.*" did not complete successfully`)

// goneVersion은 이미지를 만들다 이어 쓰던 버전을 받을 곳이 없어 실패한 언어의 이름이다. 아니면 빈 문자열이다.
func (b *build) goneVersion(d *detection, output string) string {
	installFailed := miseInstall.MatchString(output)
	for _, name := range slices.Sorted(maps.Keys(b.Previous)) {
		source := d.info.ResolvedPackages[name].Source
		if source != previousVersion && (name != "rust" || source != rustVersion || b.setting(rustVersion) != "") {
			continue
		}
		versions := []string{b.Previous[name]}
		if name == "java" {
			versions = append(versions, findJRE(d.jdks, b.Previous[name]))
		}
		for line := range strings.Lines(output) {
			gone := slices.ContainsFunc(versions, func(version string) bool {
				_, rest, installs := strings.Cut(line, name+"@"+version)
				return installs && strings.IndexAny(rest, ": ") == 0 && installGone.MatchString(rest)
			})
			if installFailed && gone ||
				name == "php" && strings.Contains(line, "dunglas/frankenphp:php"+b.Previous[name]+"-") && strings.Contains(line, ": not found") {
				return name
			}
		}
	}
	return ""
}

// railpackConfig는 저장소에 둔 Railpack 설정의 원문이다. 없으면 비어 있다.
func (b *build) railpackConfig() string {
	name := cmp.Or(b.setting("RAILPACK_CONFIG_FILE"), "railpack.json")
	data, _ := readSource(b.Source, name)
	return string(data)
}

func hasWord(text, word string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("`'\"@:,()", r) }),
		func(field string) bool { return strings.TrimRight(field, ".") == word })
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

// railpackImages는 Liftoff와 Railpack이 정한 이미지의 앞부분이다. 바뀌면 TestAutoBuildLanguages가 알린다.
var railpackImages = []string{"ghcr.io/railwayapp/", "docker.io/dunglas/frankenphp/"}

// RailpackImage는 이미지가 Liftoff와 Railpack이 정한 것인지다.
func RailpackImage(ref string) bool {
	path := strings.NewReplacer(":", "/", "@", "/").Replace(ref) + "/"
	return slices.ContainsFunc(railpackImages, func(prefix string) bool { return strings.HasPrefix(path, prefix) })
}

// 받지 못한 이미지는 이름이나 레지스트리 주소, 토큰 주소 가운데 하나로 오류에 나온다.
var imageRef = regexp.MustCompile(`source metadata for ([^\s:]+(?::\d+/[^\s:]+)?)|https?://([^/\s]+)/v2/([^\s"?]+)/(?:manifests|blobs)/|https?://([^/\s]+)/token\?\S*scope=repository%3A(\S+?)%3Apull`)

// imageDenied는 레지스트리가 이미지가 없거나 볼 수 없다고 답한 문구다.
var imageDenied = regexp.MustCompile(`: not found|pull access denied|unexpected status from .*: 40[134]\b`)

// imageFailure는 이미지를 받지 못한 실패를 가른다. missed면 Liftoff나 Railpack이 정한 이미지여서 다시 시도하고,
// denied면 저장소가 정한(config에 이름이 있는) 이미지가 없거나 비공개다.
func imageFailure(output, config string) (missed, denied bool) {
	lower := strings.ToLower(output)
	if strings.Contains(lower, "did not complete successfully: exit code") ||
		!slices.ContainsFunc(pullErrors, func(phrase string) bool { return strings.Contains(lower, phrase) }) {
		return false, false
	}
	for _, m := range imageRef.FindAllStringSubmatch(output, -1) {
		ref := m[1]
		if ref == "" {
			ref = m[2] + m[4] + "/" + strings.ReplaceAll(m[3]+m[5], "%2F", "/")
			ref = strings.NewReplacer("registry-1.docker.io/", "docker.io/", "auth.docker.io/", "docker.io/").Replace(ref)
		}
		if !RailpackImage(ref) || namesImage(config, ref) {
			return false, imageDenied.MatchString(output)
		}
	}
	return true, false
}

// namesImage는 Railpack 설정에 ref와 이름이 같은(태그는 보지 않는다) 이미지가 있는지다. 설정에는 주석이 있을 수 있어 JSON으로 읽지 않는다.
func namesImage(config, ref string) bool {
	name, _, _ := strings.Cut(strings.TrimPrefix(ref, "docker.io/"), "@")
	return regexp.MustCompile(`"(?:docker\.io/)?` + regexp.QuoteMeta(name) + `[:@"]`).MatchString(strings.ReplaceAll(config, `\/`, "/"))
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
