package logship

import (
	"errors"
	"regexp"
	"strings"
)

// HelperBinary는 처리기 이미지 안에서 처리기 바이너리의 경로다(Dockerfile의 buildlog 타깃).
const HelperBinary = "/liftoff-buildlog"

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Helper는 외부 빌더가 받아 쓸 처리기다. 어느 클라우드에도 묶이지 않는다: Image는 컨테이너 레지스트리의 이미지 참조이고,
// SHA256은 꺼낸 바이너리(HelperBinary)의 내용 해시다. 받는 방법은 클라우드별 빌더 패키지가 정하고, 꺼낸 바이너리의 해시가
// 다르면 쓰지 않는다.
type Helper struct {
	Image  string
	SHA256 string
}

// NewHelper는 처리기 이미지 저장소와 바이너리 해시로 Helper를 만든다. 태그는 내용 해시라 같은 태그는 언제나 같은 바이너리다
// (저장소는 태그를 덮어쓰지 못하게 둔다). 서버 버전이 섞여 출시되는 동안에도 서버마다 자기 처리기를 가리킨다.
func NewHelper(repository, sum string) (Helper, error) {
	sum = strings.TrimSpace(sum)
	slash := strings.LastIndex(repository, "/")
	if slash <= 0 || slash == len(repository)-1 || strings.ContainsAny(repository, "@ \t\r\n") ||
		strings.Contains(repository[slash:], ":") {
		return Helper{}, errors.New("build log helper repository must be <registry>/<path> without a tag or digest")
	}
	if !sha256Hex.MatchString(sum) {
		return Helper{}, errors.New("invalid build log helper SHA-256")
	}
	return Helper{Image: repository + ":" + sum, SHA256: sum}, nil
}
