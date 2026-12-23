package logship

import (
	"errors"
	"regexp"
	"strings"
)

// HelperBinary는 처리기 이미지 안의 바이너리 경로다(Dockerfile의 buildlog 타깃).
const HelperBinary = "/liftoff-buildlog"

var imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// HelperImage는 외부 빌더가 받아 쓸 처리기 이미지 주소(<저장소>@<다이제스트>)를 만든다.
// 서버마다 자기 처리기를 가리켜, 출시 중 서버 버전이 섞여도 요청과 처리기의 스크립트가 맞는다.
func HelperImage(repository, digest string) (string, error) {
	slash := strings.LastIndex(repository, "/")
	if slash <= 0 || slash == len(repository)-1 || strings.ContainsAny(repository, "@ \t\r\n") ||
		strings.Contains(repository[slash:], ":") {
		return "", errors.New("build log helper repository must be <registry>/<path> without a tag or digest")
	}
	if !imageDigest.MatchString(digest) {
		return "", errors.New("build log helper digest must be sha256:<64 hex digits>")
	}
	return repository + "@" + digest, nil
}
