package buildscript_test

import (
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/buildscript"
	"github.com/sena-1212/liftoff/internal/deploy"
)

// 서버는 이 문구로 새로 빌드할 실패를 알아본다. 스크립트가 다른 말을 쓰면 서버에 닿지 못한 빌드가 사용자 앱의 실패로 끝난다.
func TestBuildScriptFailsWithTheSharedWording(t *testing.T) {
	want := `fail "` + deploy.SourceCredentialUnreachable + `"` + "\n"
	if !strings.Contains(buildscript.Script("build"), want) {
		t.Errorf("build.sh has no line %q", want)
	}
}
