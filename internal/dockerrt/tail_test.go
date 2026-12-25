package dockerrt

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 출력이 커져도 보관하는 양은 같고 실패 이유에는 출력의 끝이 남는다(app-isolation-limits 완료 기준 12).
// 버퍼는 밖에서 보이지 않으므로 실패하는 명령 하나를 돌리는 동안 이 프로세스가 할당한 양을 두 출력량에서 비교한다.
func TestBuilderRunReportsTailFromBothStreams(t *testing.T) {
	allocated := map[int]uint64{}
	for _, size := range []int{1 << 10, 10 << 20} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Setenv("LIFTOFF_TEST_CHILD_OUTPUT_BYTES", strconv.Itoa(size))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := (&Builder{}).runTo(t.Context(), nil, time.Minute, "test build", "", os.Args[0], "-test.run=^TestTailOutputChild$")
			runtime.ReadMemStats(&after)
			allocated[size] = after.TotalAlloc - before.TotalAlloc
			var failure *deploy.Failure
			if !errors.As(err, &failure) || !strings.HasSuffix(failure.Reason, "stdout-end\nstderr-end") {
				t.Fatalf("runTo() = %v, want failure with both end markers", err)
			}
			if len(failure.Reason) > len("test build failed: ...")+outputTailBytes {
				t.Errorf("failure reason is %d bytes", len(failure.Reason))
			}
		})
	}
	// 출력은 두 흐름을 합해 2KiB와 20MiB다. 다 보관하면 그 차이가 할당량에 그대로 나타난다.
	if small, large := allocated[1<<10], allocated[10<<20]; large > small+1<<20 {
		t.Errorf("allocated %d bytes for 10MiB of output and %d for 1KiB; the output buffer must not grow", large, small)
	}
}

func TestTailOutputChild(t *testing.T) {
	value := os.Getenv("LIFTOFF_TEST_CHILD_OUTPUT_BYTES")
	if value == "" {
		return
	}
	size, err := strconv.Atoi(value)
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("x"), 1024)
	for range size / len(chunk) {
		os.Stdout.Write(chunk)
		os.Stderr.Write(chunk)
	}
	fmt.Fprintln(os.Stdout, "stdout-end")
	fmt.Fprintln(os.Stderr, "stderr-end")
	os.Exit(1)
}

func TestOutputTailKeepsEndOnUTF8Boundary(t *testing.T) {
	for _, size := range []int{1 << 10, 10 << 20} {
		var tail outputTail
		chunk := bytes.Repeat([]byte("a"), 1024)
		for range size / len(chunk) {
			tail.Write(chunk)
		}
		tail.Write([]byte("end"))
		want := strings.Repeat("a", min(size, outputTailBytes-3)) + "end"
		if size+3 > outputTailBytes {
			want = "..." + want
		}
		if got := tail.String(); got != want {
			t.Fatalf("after %d bytes, tail = %q, want %q", size, got, want)
		}
	}
	var tail outputTail
	tail.Write([]byte("x가"))
	tail.Write(bytes.Repeat([]byte("a"), outputTailBytes-2))
	got := tail.String()
	if !utf8.ValidString(got) || got != "..."+strings.Repeat("a", outputTailBytes-2) {
		t.Fatalf("unexpected UTF-8 tail prefix: %.8q", got)
	}
}
