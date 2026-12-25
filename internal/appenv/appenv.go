// Package appenv는 앱의 환경 변수를 검사하고, 암호화해 저장할 버전으로 바꾼다.
package appenv

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/secretbox"
)

const (
	// MaxSize는 앱 하나의 이름과 값을 합친 상한(UTF-8 바이트)이다.
	MaxSize = 65536
	// PortName은 앱이 듣는 포트를 정하는 변수다.
	PortName = "PORT"
	// reservedPrefix로 시작하는 이름은 Liftoff가 쓴다.
	reservedPrefix = "LIFTOFF_"
)

var (
	namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	portPattern = regexp.MustCompile(`^[0-9]{1,5}$`)
	// 브라우저 코드에 들어가는 이름의 앞부분이다. 기본 종류가 일반 변수다.
	browserPrefixes = []string{"VITE_", "NEXT_PUBLIC_", "REACT_APP_"}
)

// Code는 변수를 넣을 수 없는 까닭이다. API 응답에 그대로 나간다.
type Code string

const (
	InvalidName       Code = "invalid_env_name"
	ReservedName      Code = "reserved_env_name"
	InvalidValue      Code = "invalid_env_value"
	InvalidPort       Code = "invalid_env_port"
	PortMustBePlain   Code = "secret_env_port"
	ValueRequired     Code = "env_value_required"
	CannotBecomePlain Code = "env_secret_to_plain"
	TooLarge          Code = "env_too_large"
)

// Error는 거절한 변수의 이름과 까닭이다. 값은 넣지 않는다. 전체 크기가 넘쳤으면 Name이 비어 있다.
type Error struct {
	Code Code
	Name string
}

func (e *Error) Error() string { return fmt.Sprintf("appenv: %s (%q)", e.Code, e.Name) }

// Set은 변수 하나를 넣거나 바꾼다.
type Set struct {
	Name string
	// nil이면 지금 값을 그대로 둔다. 새 변수에는 값이 있어야 한다.
	Value *string
	// nil이면 지금 종류를, 새 변수면 이름의 기본 종류를 쓴다.
	Secret *bool
}

// Change는 저장된 변수에 합칠 내용이다. Unset을 먼저 적용하고 Set을 순서대로 적용한다.
type Change struct {
	Set   []Set
	Unset []string
}

// Var는 암호화해 저장하는 변수 하나다.
type Var struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	Sealed []byte `json:"sealed"`
	// Check는 값을 풀지 않고 같은지 보는 값이다. 일반 변수는 HMAC, 비밀값은 넣을 때마다 새 난수다.
	Check []byte `json:"check"`
}

// Version은 앱의 변수 전체다. Vars는 이름순이고, 변수가 없으면 두 지문은 빈 문자열이다.
type Version struct {
	Vars []Var
	// Fingerprint는 변수 전체의, BuildFingerprint는 일반 변수만의 지문이다.
	Fingerprint, BuildFingerprint string
	// Port는 PORT 변수의 번호다. 없으면 nil이다.
	Port *int
}

// DefaultSecret은 종류를 고르지 않은 새 변수가 비밀값인지다.
func DefaultSecret(name string) bool {
	return name != PortName && !slices.ContainsFunc(browserPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// Apply는 current에 change를 합친 새 버전을 돌려준다. 하나라도 넣을 수 없으면 *Error다.
func Apply(box *secretbox.Box, appID int64, current Version, change Change) (Version, error) {
	vars := map[string]Var{}
	for _, v := range current.Vars {
		vars[v.Name] = v
	}
	next := Version{Port: current.Port}
	for _, name := range change.Unset {
		delete(vars, name)
	}
	for _, set := range change.Set {
		old, exists := vars[set.Name]
		secret := DefaultSecret(set.Name)
		if exists {
			secret = old.Secret
		}
		if set.Secret != nil {
			secret = *set.Secret
		}
		reject := func(code Code) (Version, error) { return Version{}, &Error{Code: code, Name: set.Name} }
		switch {
		case !namePattern.MatchString(set.Name):
			return reject(InvalidName)
		case strings.HasPrefix(set.Name, reservedPrefix):
			return reject(ReservedName)
		case set.Name == PortName && secret:
			return reject(PortMustBePlain)
		case exists && old.Secret && !secret:
			return reject(CannotBecomePlain)
		case set.Value == nil && !exists:
			return reject(ValueRequired)
		case set.Value != nil && strings.ContainsRune(*set.Value, 0):
			return reject(InvalidValue)
		}
		v := Var{Name: set.Name, Secret: secret, Sealed: old.Sealed, Check: old.Check}
		if set.Value != nil {
			if set.Name == PortName {
				port, err := strconv.Atoi(*set.Value)
				if err != nil || !portPattern.MatchString(*set.Value) || port < 1 || port > 65535 {
					return reject(InvalidPort)
				}
				next.Port = &port
			}
			v.Sealed = box.Seal(*set.Value, purpose(appID, set.Name))
			v.Check = box.MAC(*set.Value, purpose(appID, set.Name))
		}
		if secret && (set.Value != nil || !old.Secret) {
			v.Check = make([]byte, sha256.Size)
			_, _ = rand.Read(v.Check)
		}
		vars[set.Name] = v
	}
	if _, ok := vars[PortName]; !ok {
		next.Port = nil
	}
	next.Vars = slices.SortedFunc(maps.Values(vars), func(a, b Var) int { return cmp.Compare(a.Name, b.Name) })
	size := 0
	for _, v := range next.Vars {
		size += len(v.Name) + len(v.Sealed) - secretbox.Overhead
	}
	if size > MaxSize {
		return Version{}, &Error{Code: TooLarge}
	}
	next.Fingerprint = fingerprint(next.Vars)
	next.BuildFingerprint = fingerprint(slices.DeleteFunc(slices.Clone(next.Vars), func(v Var) bool { return v.Secret }))
	return next, nil
}

// Open은 변수의 값을 푼다. 하나라도 풀 수 없으면 secretbox.ErrCannotOpen이다.
func Open(box *secretbox.Box, appID int64, vars []Var) ([]deploy.EnvVar, error) {
	out := make([]deploy.EnvVar, 0, len(vars))
	for _, v := range vars {
		value, err := box.Open(v.Sealed, purpose(appID, v.Name))
		if err != nil {
			return nil, err
		}
		out = append(out, deploy.EnvVar{Name: v.Name, Value: value, Secret: v.Secret})
	}
	return out, nil
}

// purpose는 암호문을 앱과 변수 이름에 묶는다. 버전에는 묶지 않아 다음 버전으로 그대로 옮긴다.
func purpose(appID int64, name string) string {
	return fmt.Sprintf("app_env_versions.vars/%d/%s", appID, name)
}

// fingerprint는 이름순으로 놓인 변수의 이름, 종류, 비교값을 모은 해시다. 변수가 없으면 빈 문자열이다.
func fingerprint(vars []Var) string {
	if len(vars) == 0 {
		return ""
	}
	h := sha256.New()
	field := func(b []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(b)))
		h.Write(size[:])
		h.Write(b)
	}
	for _, v := range vars {
		field([]byte(v.Name))
		field([]byte(strconv.FormatBool(v.Secret)))
		field(v.Check)
	}
	return hex.EncodeToString(h.Sum(nil))
}
