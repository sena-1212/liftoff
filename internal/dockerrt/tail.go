package dockerrt

import (
	"strings"
	"unicode/utf8"
)

const outputTailBytes = 2000

// outputTail은 출력이 커져도 실패 기록에 필요한 끝부분만 보관한다.
type outputTail struct {
	buf       [outputTailBytes]byte
	next      int
	size      int
	truncated bool
}

func (t *outputTail) Write(p []byte) (int, error) {
	n := len(p)
	if n > outputTailBytes-t.size {
		t.truncated = true
	}
	if n >= outputTailBytes {
		copy(t.buf[:], p[n-outputTailBytes:])
		t.next, t.size = 0, outputTailBytes
		return n, nil
	}
	first := copy(t.buf[t.next:], p)
	copy(t.buf[:], p[first:])
	t.next = (t.next + n) % outputTailBytes
	t.size = min(t.size+n, outputTailBytes)
	return n, nil
}

func (t *outputTail) String() string {
	start := (t.next + outputTailBytes - t.size) % outputTailBytes
	first := min(t.size, outputTailBytes-start)
	s := string(t.buf[start:start+first]) + string(t.buf[:t.size-first])
	// 링 경계에서 잘린 UTF-8 문자가 실패 기록의 시작에 남지 않게 한다.
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "(no output)"
	}
	if t.truncated {
		return "..." + s
	}
	return s
}
