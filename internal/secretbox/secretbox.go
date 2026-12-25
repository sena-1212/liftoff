// Package secretbox는 DB에 저장할 비밀값을 AES-256-GCM으로 암호화한다.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	KeySize = 32
	// Overhead는 암호문이 원래 값보다 긴 바이트 수다(난수 12, 인증 태그 16).
	Overhead = 28
)

// ErrCannotOpen은 키나 용도가 다르거나 암호문이 바뀌어 풀 수 없다는 뜻이다.
var ErrCannotOpen = errors.New("secretbox: cannot open the sealed value")

// Box는 키 하나로 값을 암호화하고 푼다. 여러 고루틴이 함께 써도 된다.
type Box struct {
	aead   cipher.AEAD
	macKey []byte
}

// New는 KeySize바이트 키로 Box를 만든다. 오류에는 키가 들어 있지 않다.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secretbox: the key must be %d bytes", KeySize)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// 새 난수(nonce)를 암호문 앞에 붙여, 같은 값도 매번 다른 암호문이 된다.
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	macKey, err := hkdf.Expand(sha256.New, key, "liftoff secretbox mac", sha256.Size)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead, macKey: macKey}, nil
}

// Seal은 value를 암호화한다. purpose는 값의 주인과 종류다(예: "github_tokens.access_token/42").
// 함께 인증되어 다른 행이나 열로 옮긴 암호문은 풀리지 않는다.
func (b *Box) Seal(value, purpose string) []byte {
	return b.aead.Seal(nil, nil, []byte(value), []byte(purpose)) // #nosec G407 -- nonce는 aead가 난수로 만들고, nil만 받는다.
}

// Open은 같은 purpose로 암호화한 값을 푼다. 풀 수 없으면 ErrCannotOpen이다.
func (b *Box) Open(sealed []byte, purpose string) (string, error) {
	value, err := b.aead.Open(nil, nil, sealed, []byte(purpose))
	if err != nil {
		return "", ErrCannotOpen
	}
	return string(value), nil
}

// MAC은 값을 풀지 않고 같은지 비교할 때 쓰는 HMAC-SHA256이다. 같은 키, value, purpose면 늘 같다.
func (b *Box) MAC(value, purpose string) []byte {
	h := hmac.New(sha256.New, b.macKey)
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(purpose)))
	h.Write(size[:])
	h.Write([]byte(purpose))
	h.Write([]byte(value))
	return h.Sum(nil)
}
