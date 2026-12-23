package deploy

import (
	"bytes"
	"maps"
	"regexp"
	"strings"
	"unicode/utf8"
)

// LogStage는 빌드 로그의 단계(저장소 받기, 이미지 만들기)다.
type LogStage string

const (
	LogStageSource LogStage = "source" // 저장소 받기·체크아웃
	LogStageBuild  LogStage = "build"  // 이미지 만들기·올리기
)

func (s LogStage) Valid() bool { return s == LogStageSource || s == LogStageBuild }

// BuildLog는 빌더가 출력 원문을 단계별로 내보내는 곳이다. 전송이 느리거나 실패해도 Write를 막거나 실패시키지 않아야 한다.
type BuildLog interface {
	// Stage는 이어서 쓸 출력의 단계를 정한다.
	Stage(LogStage)
	Write(p []byte) (int, error)
}

const (
	// 저장하는 한 줄의 상한. 넘으면 여러 줄로 나눈다.
	MaxLogLine = 64 << 10
	// 실패 요약에 남기는 가린 출력 끝부분의 크기.
	LogSummaryBytes = 2000
	// 나누는 자리에 걸친 비밀값을 끝까지 보려고 더 모으는 양.
	rawLineMargin = 8 << 10
	// 줄바꿈 없는 출력을 나눌 때 앞부분 끝이 형식 규칙의 값인지 보는 범위.
	carryWindow = 4 << 10
)

var (
	keyBegin  = regexp.MustCompile(`-----BEGIN [^-]*PRIVATE KEY-----`)
	keyEnd    = regexp.MustCompile(`-----END [^-]*PRIVATE KEY-----`)
	keyMarker = []byte("PRIVATE KEY-----")
)

// LogStream은 빌드 출력 원문에서 제어 문자를 지우고 비밀값을 가려, 저장할 줄로 emit에 넘긴다.
// Write 경계에 걸친 문자와 줄을 이어 처리하고 메모리는 일정하게 쓴다. 여러 고루틴이 함께 쓰지 않는다.
type LogStream struct {
	secrets Secrets
	values  [][]byte
	margin  int
	emit    func(string)

	esc  escState
	cr   bool
	line []byte
	// line 끝의 끝나지 않은 UTF-8 문자: 받은 바이트 수, 남은 바이트 수, 다음 바이트의 범위.
	have, need int
	lo, hi     byte
	inKey      bool
	// 나눈 앞부분이 비밀값으로 끝났다는 뜻이다. 뒷부분의 첫 공백 전까지 가린다.
	carry bool
	tail  logTail
}

type escState uint8

const (
	escNone escState = iota
	escStart
	escCSI
	escString
	escStringEnd
)

// NewLogStream은 secrets로 가리는 LogStream을 만든다. emit이 nil이면 실패 요약만 남긴다.
func NewLogStream(secrets Secrets, emit func(line string)) *LogStream {
	l := &LogStream{emit: emit}
	l.setSecrets(secrets)
	return l
}

func (l *LogStream) setSecrets(secrets Secrets) {
	l.secrets, l.values, l.margin = splitMultiline(secrets), nil, rawLineMargin
	for value := range l.secrets.values {
		l.values = append(l.values, []byte(value))
		l.margin = max(l.margin, 2*len(value))
	}
}

// AddSecrets는 나중에 알게 된 값을 더한다. 처음에 받은 Secrets는 여러 빌드가 함께 쓰므로 바꾸지 않는다.
func (l *LogStream) AddSecrets(more Secrets) {
	merged := Secrets{values: maps.Clone(l.secrets.values)}
	if merged.values == nil {
		merged.values = make(map[string]string, len(more.values))
	}
	maps.Copy(merged.values, more.values)
	l.setSecrets(merged)
}

// splitMultiline은 줄 단위로 가릴 수 있게, 여러 줄 비밀값의 각 줄도 더한 사본을 돌려준다.
func splitMultiline(secrets Secrets) Secrets {
	var lines []string
	for value, mask := range secrets.values {
		if mask == "[redacted]" && strings.ContainsAny(value, "\r\n") {
			lines = append(lines, strings.FieldsFunc(value, func(r rune) bool { return r == '\r' || r == '\n' })...)
		}
	}
	if len(lines) == 0 {
		return secrets
	}
	out := Secrets{values: make(map[string]string, len(secrets.values))}
	for value, mask := range secrets.values {
		out.values[value] = mask
	}
	for _, line := range lines {
		out.Add(line)
	}
	return out
}

// InKey는 개인 키 본문을 가리는 중인지다. 다음 조각을 받는 쪽이 이어 쓴다.
func (l *LogStream) InKey() bool { return l.inKey }

// SetInKey는 앞 조각에서 이어진 개인 키 상태를 정한다. 첫 Write 전에 부른다.
func (l *LogStream) SetInKey(v bool) { l.inKey = v }

func (l *LogStream) Write(p []byte) (int, error) {
	for _, c := range p {
		if l.esc != escNone && l.skipEscape(c) {
			continue
		}
		switch c {
		case 0x1b:
			l.dropRune()
			l.esc = escStart
			l.cr = false
		case '\r':
			l.endLine()
			l.cr = true
		case '\n':
			if !l.cr {
				l.endLine()
			}
			l.cr = false
		default:
			l.cr = false
			l.addByte(c)
			if len(l.line) >= MaxLogLine+l.margin {
				l.splitLong()
			}
		}
	}
	return len(p), nil
}

// addByte는 줄에 바이트 하나를 더한다. 잘못된 UTF-8과 NUL은 비밀값을 가르지 못하게 가리기 전에 버린다.
func (l *LogStream) addByte(c byte) {
	if l.need > 0 {
		if c >= l.lo && c <= l.hi {
			l.line = append(l.line, c)
			l.have, l.need, l.lo, l.hi = l.have+1, l.need-1, 0x80, 0xbf
			if l.need == 0 {
				l.have = 0
			}
			return
		}
		l.dropRune()
	}
	need, lo, hi := 0, byte(0x80), byte(0xbf)
	switch {
	case c == 0:
		return
	case c < 0x80:
		l.line = append(l.line, c)
		return
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case c == 0xed:
		need, hi = 2, 0x9f
	case c >= 0xe1 && c <= 0xef:
		need = 2
	case c == 0xf0:
		need, lo = 3, 0x90
	case c == 0xf4:
		need, hi = 3, 0x8f
	case c >= 0xf1 && c <= 0xf3:
		need = 3
	default:
		return
	}
	l.line = append(l.line, c)
	l.have, l.need, l.lo, l.hi = 1, need, lo, hi
}

// dropRune은 줄 끝의 끝나지 않은 UTF-8 문자를 버린다.
func (l *LogStream) dropRune() {
	l.line = l.line[:len(l.line)-l.have]
	l.have, l.need = 0, 0
}

// skipEscape는 ANSI 제어 순서 안의 바이트면 true다. 끝나지 않은 제어 순서는 줄바꿈에서 끝낸다.
func (l *LogStream) skipEscape(c byte) bool {
	if c == '\n' || c == '\r' {
		l.esc = escNone
		return false
	}
	switch l.esc {
	case escStart:
		switch {
		case c == '[':
			l.esc = escCSI
		case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
			l.esc = escString
		case c >= 0x20 && c <= 0x2f: // 중간 바이트(ESC ( B 등)
		default:
			l.esc = escNone
		}
	case escCSI:
		if c >= 0x40 && c <= 0x7e {
			l.esc = escNone
		}
	default: // 문자열 제어 순서(OSC 등)는 BEL이나 ESC \로 끝난다.
		switch {
		case c == 0x07 || (l.esc == escStringEnd && c == '\\'):
			l.esc = escNone
		case c == 0x1b:
			l.esc = escStringEnd
		default:
			l.esc = escString
		}
	}
	return true
}

// Flush는 줄바꿈 없이 남은 출력을 한 줄로 내보낸다.
func (l *LogStream) Flush() {
	if len(l.line) > 0 {
		l.endLine()
	}
	l.esc, l.cr, l.carry = escNone, false, false
}

// Summary는 가린 출력의 끝 LogSummaryBytes를 돌려준다. 출력이 없으면 (no output)이다.
func (l *LogStream) Summary() string {
	l.Flush()
	return l.tail.String()
}

func (l *LogStream) endLine() {
	l.dropRune()
	l.process(l.line)
	l.line = l.line[:0]
	l.carry = false
}

// splitLong은 줄바꿈 없이 길어진 출력의 앞부분을 한 줄로 내보낸다. 나누는 자리에 걸친 비밀값은 앞 줄에 넣는다.
func (l *LogStream) splitLong() {
	cut, carry := MaxLogLine, false
	for moved := true; moved; {
		moved = false
		for _, value := range l.values {
			from := max(0, cut-len(value)+1)
			if i := bytes.Index(l.line[from:min(len(l.line), cut+len(value))], value); i >= 0 && from+i < cut {
				cut, moved = from+i+len(value), true
			}
		}
		next, reachesEnd := l.formatCut(cut)
		carry = carry || reachesEnd
		if next > cut {
			cut, moved = next, true
		}
	}
	// 끝나지 않은 문자는 뒷부분에 남긴다.
	cut = runeCut(l.line, min(cut, len(l.line)-l.have))
	piece := l.line[:cut]
	carry = carry || (l.carry && !bytes.ContainsAny(piece, " \t"))
	l.process(piece)
	l.carry = carry
	l.line = append(l.line[:0], l.line[cut:]...)
}

// formatCut은 cut에 걸친 비밀값이 끝나는 자리를 돌려준다. 값이 출력 끝까지 이어지면 cut과 true다.
// 값 앞의 이름(token= 등)과 떨어져 있을 수 있어, 걸친 값이 시작된 자리 앞 carryWindow부터 본다.
func (l *LogStream) formatCut(cut int) (int, bool) {
	start := cut
	for start > 0 && !isBlank(l.line[start-1]) {
		start--
	}
	lo := max(0, start-carryWindow)
	window := l.line[lo:]
	if !mayMatchFormat(window) && !bytes.Contains(window, keyMarker) {
		return cut, false
	}
	next, reachesEnd := cut, false
	// 개인 키 시작 표시가 앞 줄에 다 있어야 뒤의 본문을 키로 알아본다.
	for _, re := range []*regexp.Regexp{registryHost, credential, keyBegin} {
		for _, m := range re.FindAllIndex(window, -1) {
			begin, end := lo+m[0], lo+m[1]
			if begin >= cut || end <= cut {
				continue
			}
			if end == len(l.line) {
				reachesEnd = true
			} else {
				next = max(next, end)
			}
		}
	}
	return next, reachesEnd
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// runeCut은 cut이 문자 가운데면 문자 시작으로 당긴다. 잘못된 UTF-8이면 그대로 둔다.
func runeCut[T string | []byte](text T, cut int) int {
	for back := 0; back < utf8.UTFMax && cut-back > 0; back++ {
		if cut-back >= len(text) || utf8.RuneStart(text[cut-back]) {
			return cut - back
		}
	}
	return cut
}

func (l *LogStream) process(raw []byte) {
	if l.carry || l.inKey || l.needsRedact(raw) {
		out(l, l.redactPiece(string(raw)))
		return
	}
	out(l, raw)
}

// needsRedact는 가릴 것이 있는지다. 대부분의 줄은 새로 할당하지 않고 넘긴다.
func (l *LogStream) needsRedact(raw []byte) bool {
	for _, value := range l.values {
		if bytes.Contains(raw, value) {
			return true
		}
	}
	if bytes.Contains(raw, keyMarker) {
		return true
	}
	return mayMatchFormat(raw) && (registryHost.Match(raw) || credential.Match(raw))
}

// mayMatchFormat은 형식 규칙이 맞을 수 있는 줄인지 정규식 없이 먼저 거른다.
// 규칙의 값은 모두 숫자, ':', '=', '_', '@' 가운데 하나나 AKIA·ASIA를 담는다.
func mayMatchFormat(raw []byte) bool {
	for i, c := range raw {
		switch {
		case c >= '0' && c <= '9', c == ':', c == '=', c == '_', c == '@':
			return true
		case (c == 'a' || c == 'A') && i+3 < len(raw):
			k, i2, a := raw[i+1]|0x20, raw[i+2]|0x20, raw[i+3]|0x20
			if (k == 'k' || k == 's') && i2 == 'i' && a == 'a' {
				return true
			}
		}
	}
	return false
}

// redactPiece는 한 줄이나 나눈 줄의 한 부분을 가린다.
func (l *LogStream) redactPiece(text string) string {
	var prefix string
	if l.carry {
		i := strings.IndexAny(text, " \t")
		if i < 0 {
			return "[redacted]"
		}
		prefix, text = "[redacted]", text[i:]
	}
	for l.inKey {
		loc := keyEnd.FindStringIndex(text)
		if loc == nil {
			return prefix + "[redacted]"
		}
		l.inKey = false
		prefix, text = prefix+"[redacted]", text[loc[1]:]
	}
	if begins := keyBegin.FindAllStringIndex(text, -1); len(begins) > 0 {
		last := begins[len(begins)-1]
		if keyEnd.FindStringIndex(text[last[1]:]) == nil {
			l.inKey = true
			return prefix + l.secrets.Redact(text[:last[0]]) + "[redacted]"
		}
	}
	return prefix + l.secrets.Redact(text)
}

// out은 가린 줄을 MaxLogLine 안으로 나눠 내보낸다. 가리면 길어질 수 있어 가린 뒤에 나눈다.
func out[T string | []byte](l *LogStream, text T) {
	for {
		piece := text
		if len(piece) > MaxLogLine {
			piece = text[:foldAt(text)]
		}
		l.tail.add([]byte(piece))
		if l.emit != nil {
			l.emit(string(piece))
		}
		text = text[len(piece):]
		if len(text) == 0 {
			return
		}
	}
}

// foldAt은 긴 줄을 나눌 자리다. 문자나 가린 표시의 가운데에서 나누지 않는다.
func foldAt[T string | []byte](text T) int {
	cut := MaxLogLine
	for _, mark := range []string{"[redacted]", "[registry]"} {
		from := cut - len(mark) + 1
		if i := strings.Index(string(text[from:min(len(text), cut+len(mark)-1)]), mark); i >= 0 {
			cut = from + i
		}
	}
	return runeCut(text, cut)
}

// logTail은 가린 줄의 끝 LogSummaryBytes만 보관한다.
type logTail struct {
	buf       [LogSummaryBytes]byte
	next      int
	size      int
	written   bool
	truncated bool
}

func (t *logTail) add(line []byte) {
	if t.written {
		t.write([]byte{'\n'})
	}
	t.written = true
	t.write(line)
}

func (t *logTail) write(p []byte) {
	n := len(p)
	if t.size+n > LogSummaryBytes {
		t.truncated = true
	}
	if n >= LogSummaryBytes {
		copy(t.buf[:], p[n-LogSummaryBytes:])
		t.next, t.size = 0, LogSummaryBytes
		return
	}
	first := copy(t.buf[t.next:], p)
	copy(t.buf[:], p[first:])
	t.next = (t.next + n) % LogSummaryBytes
	t.size = min(t.size+n, LogSummaryBytes)
}

func (t *logTail) String() string {
	start := (t.next + LogSummaryBytes - t.size) % LogSummaryBytes
	first := min(t.size, LogSummaryBytes-start)
	s := string(t.buf[start:start+first]) + string(t.buf[:t.size-first])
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

// BuildFailure는 빌드 명령의 실패다. 원문 끝부분(raw)으로 분류하고, 사용자에게는 가린 요약(summary)을 보인다.
func BuildFailure(raw, summary string) *Failure {
	f := Secrets{}.BuildError(raw)
	summary = Redact(summary)
	f.Reason = "docker build failed: " + summary
	if f.Detail != nil {
		f.Detail = &ReasonDetail{Output: summary}
	}
	return f
}
