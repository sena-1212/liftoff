package deploy_test

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// streamLines는 chunks를 차례로 쓰고 끝까지 내보낸 줄과 요약을 돌려준다.
func streamLines(secrets deploy.Secrets, chunks ...string) ([]string, string) {
	var lines []string
	s := deploy.NewLogStream(secrets, func(line string) { lines = append(lines, line) })
	for _, c := range chunks {
		s.Write([]byte(c))
	}
	summary := s.Summary()
	return lines, summary
}

func TestLogStreamControlCharactersAndLineBreaks(t *testing.T) {
	lines, _ := streamLines(deploy.Secrets{},
		"\x1b[31mred\x1b[0m plain\n", "progress 1\rprogress 2\r\n", "title\x1b]0;window\x07 after\n", "\x1b[", "1mbold\n", "tail")
	want := []string{"red plain", "progress 1", "progress 2", "title after", "bold", "tail"}
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

func TestLogStreamRedactsAcrossBoundaries(t *testing.T) {
	const value = "hunter2-secret-value"
	var secrets deploy.Secrets
	secrets.Add(value)
	long := strings.Repeat("a", deploy.MaxLogLine-5) + value + strings.Repeat("b", deploy.MaxLogLine) + "\n"
	cases := map[string][]string{
		"split write":      {"login hun", "ter2-secret-value done\n"},
		"color in value":   {"login hunter2-\x1b[1msecret\x1b[0m-value done\n"},
		"format rule":      {"curl -H 'Authorization: Bearer ghp_abcdefghijklmn' done\n"}, // gitleaks:allow 가리기 시험용 가짜 값
		"line limit":       {long},
		"split at limit":   {long[:deploy.MaxLogLine], long[deploy.MaxLogLine:]},
		"no newline limit": {strings.Repeat("c", deploy.MaxLogLine-3) + value + strings.Repeat("d", 3*deploy.MaxLogLine)},
	}
	for name, chunks := range cases {
		t.Run(name, func(t *testing.T) {
			lines, summary := streamLines(secrets, chunks...)
			all := strings.Join(lines, "\n")
			for _, fragment := range []string{"hunter2", "secret-value", "ter2-sec", "ghp_abc"} {
				if strings.Contains(all, fragment) || strings.Contains(summary, fragment) {
					t.Fatalf("%q left in lines or summary:\n%.200q\nsummary %.200q", fragment, all, summary)
				}
			}
			if !strings.Contains(all, "[redacted]") {
				t.Fatalf("nothing was redacted: %.200q", all)
			}
			for _, line := range lines {
				if len(line) > deploy.MaxLogLine {
					t.Fatalf("line of %d bytes", len(line))
				}
			}
		})
	}
}

func TestLogStreamSplitsLongLinesWithoutLosingBytes(t *testing.T) {
	input := strings.Repeat("가", deploy.MaxLogLine) // 3바이트 문자라 한도가 문자 가운데에 걸린다.
	lines, _ := streamLines(deploy.Secrets{}, input, "\n")
	if len(lines) < 3 || strings.Join(lines, "") != input {
		t.Fatalf("got %d lines that do not join back to the input", len(lines))
	}
	for _, line := range lines {
		if len(line) > deploy.MaxLogLine || !strings.HasPrefix(line, "가") {
			t.Fatalf("line of %d bytes starting %.6q", len(line), line)
		}
	}
}

func TestLogStreamPrivateKeyBody(t *testing.T) {
	body := strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n", 60)
	lines, summary := streamLines(deploy.Secrets{},
		"before\n-----BEGIN PRIVATE KEY-----\n", body, "-----END PRIVATE KEY----- after\nlast line\n") // gitleaks:allow 가리기 시험용 가짜 값
	all := strings.Join(lines, "\n")
	if strings.Contains(all, "MIIEvQ") || strings.Contains(summary, "MIIEvQ") {
		t.Fatalf("key body left:\n%s\nsummary %q", all, summary)
	}
	// 줄 수는 그대로라 서버의 줄 번호와 맞는다.
	if len(lines) != 2+60+2 || lines[0] != "before" || lines[len(lines)-1] != "last line" || !strings.HasSuffix(lines[len(lines)-2], " after") {
		t.Fatalf("lines = %d, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
	// 원문의 끝 2000바이트에는 BEGIN 줄이 없지만 요약의 본문은 가려져 있다.
	if !strings.HasSuffix(summary, "last line") {
		t.Fatalf("summary = %q", summary)
	}
}

func TestLogStreamPrivateKeyAcrossChunks(t *testing.T) {
	first := deploy.NewLogStream(deploy.Secrets{}, nil)
	first.Write([]byte("-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n"))
	first.Flush()
	if !first.InKey() {
		t.Fatal("key state is not carried over")
	}
	var lines []string
	next := deploy.NewLogStream(deploy.Secrets{}, func(line string) { lines = append(lines, line) })
	next.SetInKey(true)
	next.Write([]byte("MIIdef\n-----END RSA PRIVATE KEY-----\nvisible\n"))
	if strings.Join(lines, "|") != "[redacted]|[redacted]|visible" {
		t.Fatalf("lines = %q", lines)
	}
}

func TestLogStreamSummary(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", " \n\n", "(no output)"},
		{"short", "one\ntwo\n", "one\ntwo"},
		{"long line keeps its end", strings.Repeat("x", 5000) + "end", "..." + strings.Repeat("x", deploy.LogSummaryBytes-3) + "end"},
		{"partial first line", "first\n" + strings.Repeat("0", 2010) + "\nlast line\n", "..." + strings.Repeat("0", deploy.LogSummaryBytes-10) + "\nlast line"},
		{"redacted before tail", "token=" + strings.Repeat("s", 3000) + "\nend", "[redacted]\nend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, got := streamLines(deploy.Secrets{}, tc.input); got != tc.want {
				t.Fatalf("summary = %.80q (%d bytes), want %.80q", got, len(got), tc.want)
			}
		})
	}
}

func TestBuildFailureClassifiesRawAndShowsSummary(t *testing.T) {
	f := deploy.BuildFailure("token=x\nERROR: process did not complete successfully: exit code: 1", "[redacted]\nERROR: failed")
	if f.Code != deploy.BuildFailed || f.Detail == nil || f.Detail.Output != "[redacted]\nERROR: failed" || f.Reason != "docker build failed: [redacted]\nERROR: failed" {
		t.Fatalf("failure = %+v", f)
	}
	if f := deploy.BuildFailure("Cannot connect to the Docker daemon", "Cannot connect"); f.Code != "" || f.Detail != nil {
		t.Fatalf("platform failure = %+v", f)
	}
}

func TestLogStreamRedactsMultilineSecret(t *testing.T) {
	var secrets deploy.Secrets
	secrets.Add("hunter2-\nsecret-value")
	for name, input := range map[string]string{
		"lf":   "login hunter2-\nsecret-value done\n",
		"crlf": "login hunter2-\r\nsecret-value done\n",
	} {
		t.Run(name, func(t *testing.T) {
			lines, summary := streamLines(secrets, input)
			all := strings.Join(lines, "\n")
			for _, fragment := range []string{"hunter2", "secret-value"} {
				if strings.Contains(all, fragment) || strings.Contains(summary, fragment) {
					t.Fatalf("%q left: %q, summary %q", fragment, all, summary)
				}
			}
		})
	}
}

// 줄바꿈 없는 출력을 MaxLogLine에서 나눌 때 형식 규칙의 값이 어디에 걸쳐도 드러나지 않는다.
func TestLogStreamFormatRuleAcrossLineSplit(t *testing.T) {
	const value = "QZXQZXQZXQZX"
	pad := func(n int) string { return strings.Repeat("a ", n/2) + strings.Repeat("a", n%2) }
	cases := map[string]string{
		"keyword ends at limit":   pad(deploy.MaxLogLine-len("token=")) + "token=" + value,
		"split inside keyword":    pad(deploy.MaxLogLine-3) + "token=" + value,
		"split inside value":      pad(deploy.MaxLogLine-len("token=")-4) + "token=" + value,
		"value longer than limit": pad(1000) + "token=" + strings.Repeat(value, (deploy.MaxLogLine+2000)/len(value)),
		"separator at limit":      pad(deploy.MaxLogLine-len("password ")) + "password = " + value,
	}
	for name, prefix := range cases {
		t.Run(name, func(t *testing.T) {
			lines, summary := streamLines(deploy.Secrets{}, prefix+" visible "+strings.Repeat("b", 3*deploy.MaxLogLine)+"\n")
			all := strings.Join(lines, "\n")
			if strings.Contains(all, "QZX") || strings.Contains(summary, "QZX") {
				t.Fatalf("value left in lines")
			}
			if !strings.Contains(all, " visible ") {
				t.Fatalf("text after the value was redacted too")
			}
			for _, line := range lines {
				if len(line) > deploy.MaxLogLine {
					t.Fatalf("line of %d bytes", len(line))
				}
			}
		})
	}
}

// 잘못된 UTF-8이 길게 이어져도 버퍼를 비우며 나아간다.
func TestLogStreamInvalidUTF8MakesProgress(t *testing.T) {
	var lines []string
	s := deploy.NewLogStream(deploy.Secrets{}, func(line string) { lines = append(lines, line) })
	input := bytes.Repeat([]byte{0x80}, deploy.MaxLogLine+(8<<10)+1000)
	s.Write(input)
	s.Write([]byte("ok\n"))
	// 잘못된 UTF-8은 지우므로 그 뒤의 줄만 남는다.
	if len(lines) != 1 || lines[0] != "ok" {
		t.Fatalf("lines = %q, want only %q", lines, "ok")
	}
}

// 저장하는 줄에는 NUL과 잘못된 UTF-8이 없고, 그 바이트를 지워 다시 붙은 등록값과 개인 키 시작 표시도 가린다. Write 경계와
// MaxLogLine 경계에 걸쳐도 같다.
func TestLogStreamRemovedBytesDoNotRevealSecrets(t *testing.T) {
	var secrets deploy.Secrets
	secrets.Add("hunter2-secret")
	pad := strings.Repeat("a ", (deploy.MaxLogLine-8)/2)
	for _, tc := range []struct {
		name   string
		chunks []string
	}{
		{"NUL", []string{"pw hunter2-\x00secret end\n"}},
		{"invalid UTF-8", []string{"pw hunter2-\xff\xc3secret end\n"}},
		{"across writes", []string{"pw hunter2-\xe2", "\x00secret end\n"}},
		{"across the line split", []string{pad + "hunter2-\x00\x00secret" + strings.Repeat("b", 9<<10) + " end\n"}},
		{"private key marker", []string{"-----BEGIN PRIVATE\x00 KEY-----\n", "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n", "-----END PRIVATE KEY-----\nvisible end\n"}},
	} {
		lines, summary := streamLines(secrets, tc.chunks...)
		all := strings.Join(lines, "\n")
		for _, leaked := range []string{"hunter2", "secret", "MIIEvQ", "\x00", "\xff"} {
			if strings.Contains(all, leaked) || strings.Contains(summary, leaked) {
				t.Errorf("%s: %q left in lines %.200q or summary %.200q", tc.name, leaked, all[max(0, len(all)-200):], summary)
			}
		}
		if !utf8.ValidString(all) || !strings.HasSuffix(all, " end") {
			t.Errorf("%s: lines are not valid UTF-8 or lost the rest of the line: %.80q", tc.name, all[max(0, len(all)-80):])
		}
	}
}

// 개인 키 시작 표시가 MaxLogLine에서 나뉘어도 본문을 가린다.
func TestLogStreamPrivateKeyBeginAtLineSplit(t *testing.T) {
	const begin = "-----BEGIN PRIVATE KEY-----" // gitleaks:allow 가리기 시험용 가짜 값
	for _, at := range []int{3, len(begin) - 3} {
		input := strings.Repeat("a ", (deploy.MaxLogLine-at)/2) + strings.Repeat("a", (deploy.MaxLogLine-at)%2) + begin +
			strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7", 400) + "\nMIIEvQnext\n-----END PRIVATE KEY-----\nvisible\n"
		lines, summary := streamLines(deploy.Secrets{}, input)
		all := strings.Join(lines, "\n")
		if strings.Contains(all, "MIIEvQ") || strings.Contains(summary, "MIIEvQ") || lines[len(lines)-1] != "visible" {
			t.Fatalf("split %d bytes into the marker: key body left or text lost (last line %q)", at, lines[len(lines)-1])
		}
	}
}
