// Package webhook은 GitHub push 웹훅의 서명을 확인하고 내용을 해석한다.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sena-1212/liftoff/internal/gitref"
)

const (
	// HeaderSignature는 본문의 HMAC-SHA256 서명을 담는 헤더다.
	HeaderSignature = "X-Hub-Signature-256"
	// HeaderDelivery는 전달마다 고유한 ID를 담는 헤더다. 재전송은 같은 ID를 쓴다.
	HeaderDelivery = "X-GitHub-Delivery"
	// HeaderEvent는 이벤트 종류를 담는 헤더다.
	HeaderEvent = "X-GitHub-Event"

	signaturePrefix = "sha256="
	branchRefPrefix = "refs/heads/"
)

var (
	// ErrMissingSignature는 서명 헤더가 없을 때 돌려준다.
	ErrMissingSignature = errors.New("webhook: missing signature")
	// ErrInvalidSignature는 서명이 본문과 맞지 않을 때 돌려준다.
	ErrInvalidSignature = errors.New("webhook: invalid signature")
)

// Sign은 본문의 서명 헤더 값을 만든다.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return signaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

// Verify는 서명 헤더 값이 본문과 맞는지 확인한다.
func Verify(secret, body []byte, signature string) error {
	if signature == "" {
		return ErrMissingSignature
	}
	hexSum, ok := strings.CutPrefix(signature, signaturePrefix)
	if !ok {
		return ErrInvalidSignature
	}
	got, err := hex.DecodeString(hexSum)
	if err != nil {
		return ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrInvalidSignature
	}
	return nil
}

// Push는 push 이벤트에서 배포 판단에 쓰는 값이다.
type Push struct {
	RepoID, InstallationID int64
	Ref                    string // 예: refs/heads/main
	After                  string // push 뒤에 ref가 가리키는 커밋
	Deleted                bool
	CloneURL               string
}

// ParsePush는 push 이벤트의 본문을 해석한다.
func ParsePush(body []byte) (Push, error) {
	var payload struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Deleted    bool   `json:"deleted"`
		Repository struct {
			ID       int64
			CloneURL string `json:"clone_url"`
		} `json:"repository"`
		Installation struct{ ID int64 }
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return Push{}, fmt.Errorf("webhook: parse push: %w", err)
	}
	return Push{
		RepoID: payload.Repository.ID, InstallationID: payload.Installation.ID,
		Ref:      payload.Ref,
		After:    payload.After,
		Deleted:  payload.Deleted,
		CloneURL: payload.Repository.CloneURL,
	}, nil
}

// Branch는 브랜치가 새 커밋을 가리키게 된 push일 때 그 브랜치 이름을 돌려준다.
// 태그 push와 브랜치 삭제는 ok가 false다.
func (p Push) Branch() (name string, ok bool) {
	name, isBranch := strings.CutPrefix(p.Ref, branchRefPrefix)
	if !isBranch || name == "" || p.Deleted || !gitref.IsCommitSHA(p.After) {
		return "", false
	}
	return name, true
}

// AccessTargets는 설치 변경 뒤에 다시 확인할 설치와 저장소를 고른다.
// 재설치하면 설치 ID가 달라지므로 저장소 ID도 본다.
func AccessTargets(event string, body []byte) (int64, []int64, error) {
	type repo struct{ ID int64 }
	var p struct {
		Action       string
		Installation struct{ ID int64 }
		Repositories []repo
		Added        []repo `json:"repositories_added"`
		Removed      []repo `json:"repositories_removed"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, nil, err
	}
	var installation int64
	var repos []repo
	switch event {
	case "installation":
		switch p.Action {
		case "deleted", "suspend", "unsuspend", "created", "new_permissions_accepted":
			installation = p.Installation.ID
			repos = p.Repositories
		}
	case "installation_repositories":
		switch p.Action {
		case "added":
			repos = p.Added
		case "removed":
			repos = p.Removed
		}
	}
	ids := make([]int64, 0, len(repos))
	for _, r := range repos {
		if r.ID > 0 {
			ids = append(ids, r.ID)
		}
	}
	return installation, ids, nil
}
