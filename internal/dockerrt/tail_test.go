package dockerrt

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sena-1212/liftoff/internal/deploy"
)

func TestBuilderRunReportsTailFromBothStreams(t *testing.T) {
	for _, size := range []int{1 << 10, 10 << 20} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Setenv("LIFTOFF_TEST_CHILD_OUTPUT_BYTES", strconv.Itoa(size))
			err := (&Builder{}).run(t.Context(), 10*time.Second, "test build", "", os.Args[0], "-test.run=^TestTailOutputChild$")
			var failure *deploy.Failure
			if !errors.As(err, &failure) || !strings.HasSuffix(failure.Reason, "stdout-end\nstderr-end") {
				t.Fatalf("run() = %v, want failure with both end markers", err)
			}
			if len(failure.Reason) > len("test build failed: ...")+outputTailBytes {
				t.Errorf("failure reason is %d bytes", len(failure.Reason))
			}
		})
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

func TestOutputTailCapacityAndUTF8Boundary(t *testing.T) {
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
