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

// 처리기 프로세스끼리는 빌드의 로그 폴더(소켓이 있는 폴더, 0700)의 파일로만 상태를 넘긴다. 명령을 실행하는 run은 serve에
// 묻지 않고 이 파일들을 읽고 써서, serve가 멈추거나 죽어도 가리고 스풀에 쓴다(GitHub Actions runner가 작업 시작 때 받은
// 비밀값과 add-mask로 더한 값으로 직접 가리고 디스크에 쓰는 것, Tekton entrypoint가 단계 사이를 파일로 넘기는 것과 같다).
//
//   - secrets: 가릴 값. serve가 뜰 때 이 빌드의 토큰·레지스트리로 만들고(임시 파일 뒤 이름 바꾸기), 로그인 값은 secret이
//     JSON 한 줄씩 덧붙인다. 줄바꿈으로 끝나지 않았거나 읽지 못하는 기록이 있으면 파일 전체를 읽지 못한 것으로 본다.
//   - state: 다음 명령이 쓸 스풀 조각 번호와 앞 명령에서 이어진 개인 키 상태. serve가 처음 만들고 run이 명령을 끝까지
//     넘긴 뒤 바꾼다(임시 파일 뒤 이름 바꾸기).
//   - spool/: 가린 줄의 스풀(spool.go).
const (
	secretsFile = "secrets"
	stateFile   = "state"
	spoolDir    = "spool"
	// maxSecretsFile은 가릴 값 파일의 상한이다. 로그인 값은 64KiB까지이고 빌드에 몇 번만 등록한다.
	maxSecretsFile = 1 << 20
)

// secretRecord는 가릴 값 파일의 기록 하나다. 값은 바이트 그대로다(JSON base64, 잘못된 UTF-8도 바뀌지 않는다).
type secretRecord struct {
	// User가 있으면 로그인 값(deploy.Secrets.AddBasic)이다.
	User  []byte `json:"user,omitempty"`
	Value []byte `json:"value,omitempty"`
	// Registry는 레지스트리 호스트이고 RegistryAccount는 그 계정이다. 둘 다 가린다.
	Registry        string `json:"registry,omitempty"`
	RegistryAccount string `json:"registry_account,omitempty"`
}

// runState는 명령 사이에 넘기는 상태다.
type runState struct {
	Segment int  `json:"segment"`
	InKey   bool `json:"in_key"`
}

// initFolder는 serve가 뜰 때 로그 폴더에 가릴 값 파일, 첫 상태, 빈 스풀 폴더를 만든다.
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

// appendSecret은 가릴 값 하나를 기록 한 줄로 덧붙인다. 한 번의 write로 쓰고, 다 쓰지 못하면 오류다. 파일이 없으면 만들지
// 않는다(serve가 만든 토큰·레지스트리 기록 없이 가리게 된다).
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

// readSecrets는 가릴 값 파일을 읽는다. 기록 하나라도 온전하지 않으면 오류다(그 값을 모른 채 가리지 않는다).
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

// writeAtomic은 임시 파일(0600)에 쓴 뒤 이름을 바꿔, 읽는 쪽이 반쯤 쓴 파일을 보지 않게 한다.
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
