package logship

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/sena-1212/liftoff/internal/deploy"
)

// 처리기 프로세스(serve, run, secret)는 로그 폴더(0700)의 파일로만 상태를 넘긴다. serve가 죽어도 run은 가리고 쓴다.
// - secrets: 가릴 값. 한 줄이라도 읽지 못하면 파일 전체를 읽지 못한 것으로 본다.
// - state: 다음 명령이 쓸 스풀 조각 번호와 앞 명령에서 이어진 개인 키 상태.
// - spool/: 가린 줄의 스풀(spool.go).
const (
	secretsFile = "secrets"
	stateFile   = "state"
	spoolDir    = "spool"
	// 가릴 값 파일의 상한.
	maxSecretsFile = 1 << 20
)

// secretRecord는 가릴 값 파일의 기록 하나다. 잘못된 UTF-8도 바뀌지 않게 바이트로 둔다.
type secretRecord struct {
	// 있으면 로그인 값(deploy.Secrets.AddBasic)이다.
	User  []byte `json:"user,omitempty"`
	Value []byte `json:"value,omitempty"`
	// 레지스트리 호스트와 그 계정. 둘 다 가린다.
	Registry        string `json:"registry,omitempty"`
	RegistryAccount string `json:"registry_account,omitempty"`
}

// runState는 명령 사이에 넘기는 상태다.
type runState struct {
	Segment int  `json:"segment"`
	InKey   bool `json:"in_key"`
}

// initFolder는 로그 폴더에 가릴 값 파일, 첫 상태, 빈 스풀 폴더를 만든다.
func initFolder(dir string, initial []secretRecord) error {
	var b bytes.Buffer
	for _, r := range initial {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b.Write(append(line, '\n'))
	}
	if err := writeAtomic(dir, secretsFile, b.Bytes()); err != nil {
		return err
	}
	if err := writeState(dir, runState{}); err != nil {
		return err
	}
	spool := filepath.Join(dir, spoolDir)
	if err := os.RemoveAll(spool); err != nil {
		return err
	}
	return os.Mkdir(spool, 0o700)
}

// appendSecret은 가릴 값 하나를 한 번의 write로 덧붙인다. 파일이 없으면 만들지 않고 오류다.
func appendSecret(dir string, r secretRecord) error {
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, secretsFile), os.O_WRONLY|os.O_APPEND, 0) // #nosec G304 -- 빌드의 로그 폴더다.
	if err != nil {
		return err
	}
	n, err := f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != len(line)+1 {
		err = io.ErrShortWrite
	}
	return err
}

// readSecrets는 가릴 값 파일을 읽는다. 기록 하나라도 온전하지 않으면 오류다.
func readSecrets(dir string) (deploy.Secrets, error) {
	var s deploy.Secrets
	f, err := os.Open(filepath.Join(dir, secretsFile)) // #nosec G304 -- 빌드의 로그 폴더다.
	if err != nil {
		return s, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSecretsFile+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxSecretsFile {
		return s, errors.New("build log secrets file is too large")
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return s, errors.New("incomplete build log secret record")
	}
	for line := range bytes.Lines(data) {
		var r secretRecord
		if err := json.Unmarshal(line, &r); err != nil {
			return deploy.Secrets{}, err
		}
		switch {
		case r.Registry != "":
			s.AddRegistry(r.Registry, r.RegistryAccount)
		case len(r.User) > 0:
			s.AddBasic(string(r.User), string(r.Value))
		default:
			s.Add(string(r.Value))
		}
	}
	return s, nil
}

func readState(dir string) (runState, error) {
	var st runState
	data, err := os.ReadFile(filepath.Join(dir, stateFile)) // #nosec G304 -- 빌드의 로그 폴더다.
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, err
	}
	if st.Segment < 0 {
		return st, errors.New("invalid build log state")
	}
	return st, nil
}

func writeState(dir string, st runState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(dir, stateFile, data)
}

// writeAtomic은 임시 파일(0600)에 쓴 뒤 이름을 바꿔, 반쯤 쓴 파일이 읽히지 않게 한다.
func writeAtomic(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
