package logship

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// 명령들의 가린 줄은 로그 폴더의 스풀에 덧붙여 쓰고, serve가 따라 읽어 보낸다(GitHub Actions runner가 출력을 디스크 페이지
// 파일에 먼저 쓰고 따로 올리는 것, GitLab Runner의 trace 임시 파일, Fluent Bit의 파일 버퍼와 같다). serve가 멈추거나 죽어도
// 명령은 기다리지 않고, 다시 돌면 줄을 잃지 않는다. 가리기 전 출력은 쓰지 않는다.
//
// 스풀은 빌드 전체에 이어지는 번호를 붙인 조각 파일들이다. run은 명령마다 상태 파일(folder.go)의 번호로 새 조각을 열고, 조각이
// segmentBytes를 넘으면 다음 파일을 만들며, 파일이 spoolSegments개를 넘으면 가장 오래된 파일을 지운다(Fluent Bit
// storage.total_limit_size처럼 오래된 것부터 버린다). serve는 다음 파일이 생긴 조각을 끝까지 읽고 지우며, 읽을 파일이
// 지워졌으면 번호를 건너뛴다(Shipper의 4MiB 큐와 같은 규칙). 기록 하나는 JSON 메시지 한 줄이고 줄바꿈으로 끝난 것만 읽는다.
// 명령마다 머리 줄 기록으로 시작해 끝 기록(done)으로 끝난다. 쓰다 죽어 끝 기록이 없으면 serve는 끝 표시를 보내지 않는다.
// 앞 명령이 남긴 조각도 상한에 들어 한 빌드의 스풀은 명령 수와 관계없이 4MiB 남짓이다.
const (
	segmentBytes  = 256 << 10
	spoolSegments = MaxQueued / segmentBytes
)

func segmentPath(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("%06d", n)) }

// spoolWriter는 run이 기록을 덧붙이는 쪽이다. 쓰기에 실패하면 더 쓰지 않는다(끝 기록이 없어 serve가 끝 표시를 보내지 않는다).
type spoolWriter struct {
	dir    string
	f      *os.File
	next   int // 다음에 열 조각 번호
	oldest int // 남아 있을 수 있는 가장 오래된 조각 번호
	size   int
	err    error
}

// newSpoolWriter는 next번 조각부터 쓰는 쪽을 만든다. 앞 명령이 남긴 조각(serve가 아직 읽지 않음)도 상한에 넣는다.
func newSpoolWriter(dir string, next int) (*spoolWriter, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	w := &spoolWriter{dir: dir, next: next, oldest: next}
	for _, e := range entries { // 이름 순서가 번호 순서다.
		if n, err := strconv.Atoi(e.Name()); err == nil && n < next {
			w.oldest = n
			break
		}
	}
	return w, nil
}

func (w *spoolWriter) add(m message) {
	if w.err != nil {
		return
	}
	if w.f == nil || w.size >= segmentBytes {
		if !w.rotate() {
			return
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		w.fail(err)
		return
	}
	n, err := w.f.Write(append(b, '\n'))
	w.size += n
	if err != nil {
		w.fail(err)
	}
}

// rotate는 다음 조각 파일을 연다. 조각이 spoolSegments개를 넘으면 오래된 것부터 지운다(serve가 이미 지웠을 수 있다).
func (w *spoolWriter) rotate() bool {
	if w.f != nil {
		err := w.f.Close()
		w.f = nil
		if err != nil {
			w.fail(err)
			return false
		}
	}
	for ; w.next-w.oldest >= spoolSegments; w.oldest++ {
		if err := os.Remove(segmentPath(w.dir, w.oldest)); err != nil && !errors.Is(err, os.ErrNotExist) {
			w.fail(err)
			return false
		}
	}
	f, err := os.OpenFile(segmentPath(w.dir, w.next), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600) // #nosec G304 -- 빌드의 로그 폴더다.
	if err != nil {
		w.fail(err)
		return false
	}
	w.f, w.size = f, 0
	w.next++
	return true
}

func (w *spoolWriter) fail(err error) {
	if w.err == nil {
		w.err = err
	}
}

func (w *spoolWriter) close() {
	if w.f != nil {
		if err := w.f.Close(); err != nil {
			w.fail(err)
		}
		w.f = nil
	}
}

// spoolReader는 serve가 스풀을 따라 읽는 쪽이다.
type spoolReader struct {
	dir  string
	cur  int
	off  int64
	part []byte // 아직 줄바꿈이 오지 않은 기록
}

// read는 지금까지 쓴 기록을 차례로 apply에 넘기고, 다 읽은 조각 파일을 지운다. 읽을 조각이 run에서 지워졌으면 apply에 Gap
// 메시지를 넘기고 남은 가장 오래된 조각부터 읽는다.
func (r *spoolReader) read(apply func(message)) error {
	for {
		_, err := os.Stat(segmentPath(r.dir, r.cur+1))
		sealed := err == nil
		data, err := readFrom(segmentPath(r.dir, r.cur), r.off)
		if errors.Is(err, os.ErrNotExist) {
			next, ok, err := r.firstAfter()
			if err != nil || !ok {
				return err // 아직 만들지 않았다.
			}
			r.cur, r.off, r.part = next, 0, nil
			apply(message{Gap: true})
			continue
		}
		if err != nil {
			return err
		}
		r.off += int64(len(data))
		r.part = append(r.part, data...)
		for {
			i := bytes.IndexByte(r.part, '\n')
			if i < 0 {
				break
			}
			var m message
			if err := json.Unmarshal(r.part[:i], &m); err != nil {
				return err
			}
			r.part = r.part[i+1:]
			apply(m)
		}
		r.part = append([]byte(nil), r.part...)
		if !sealed {
			return nil
		}
		if len(r.part) > 0 {
			return errors.New("incomplete build log spool record")
		}
		if err := os.Remove(segmentPath(r.dir, r.cur)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		r.cur, r.off = r.cur+1, 0
	}
}

// firstAfter는 r.cur보다 뒤에 남은 가장 오래된 조각 번호다.
func (r *spoolReader) firstAfter() (int, bool, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return 0, false, err
	}
	for _, e := range entries { // 이름 순서가 번호 순서다.
		if n, err := strconv.Atoi(e.Name()); err == nil && n > r.cur {
			return n, true, nil
		}
	}
	return 0, false, nil
}

func readFrom(path string, off int64) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- serve가 만든 스풀 폴더다.
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
