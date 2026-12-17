// Package secretbox는 DB에 저장할 비밀값을 AES-256-GCM으로 암호화한다.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
)

// KeySize는 암호화 키의 바이트 수다.
const KeySize = 32

// ErrCannotOpen은 키나 용도가 다르거나 암호문이 바뀌어 풀 수 없을 때 돌려준다.
var ErrCannotOpen = errors.New("secretbox: cannot open the sealed value")

// Box는 키 하나로 값을 암호화하고 푼다. 여러 고루틴이 함께 써도 된다.
type Box struct {
	aead cipher.AEAD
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
	// 암호화할 때마다 새 난수(nonce)를 만들어 암호문 앞에 붙인다. 같은 값도 매번 다른 암호문이 된다.
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal은 value를 암호화한다. purpose는 값의 주인과 종류(예: "github_tokens.access_token/42")다.
// 암호문에 함께 인증되어, 다른 행이나 열로 옮긴 암호문은 풀리지 않는다.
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
