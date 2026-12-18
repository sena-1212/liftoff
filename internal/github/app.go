package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

type App struct {
	Login
	PrivateKey *rsa.PrivateKey
}

func (a App) jwt(now time.Time) (string, error) {
	if a.PrivateKey == nil {
		return "", errors.New("github: missing app key")
	}
	claims, _ := json.Marshal(map[string]any{"iss": a.ClientID, "iat": now.Unix() - 60, "exp": now.Unix() + 540})
	encode := base64.RawURLEncoding.EncodeToString
	data := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(data))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.PrivateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("github: cannot sign app JWT")
	}
	return data + "." + encode(sig), nil
}

// App 인증 실패로 사용자의 로그인 토큰을 지우지 않는다.
func appError(err error) error {
	if errors.Is(err, ErrUnauthorized) {
		slog.Error("GitHub App 인증 실패")
		return errors.New("github: app authentication failed")
	}
	return err
}

var (
	ErrSuspended            = fmt.Errorf("github: installation suspended: %w", ErrNotFound)
	ErrInstallationNotFound = fmt.Errorf("github: installation: %w", ErrNotFound)
)

func (a App) InstallationID(ctx context.Context, fullName string) (int64, error) {
	return a.installation(ctx, "/repos/"+fullName+"/installation")
}

func (a App) installation(ctx context.Context, path string) (int64, error) {
	jwt, err := a.jwt(time.Now())
	if err != nil {
		return 0, err
	}
	var result struct {
		ID          int64
		SuspendedAt *string `json:"suspended_at"`
	}
	_, err = a.get(ctx, jwt, "find installation", path, &result)
	if err != nil {
		return 0, appError(err)
	}
	if result.SuspendedAt != nil {
		return 0, ErrSuspended
	}
	if result.ID <= 0 {
		return 0, errors.New("github: invalid installation")
	}
	return result.ID, nil
}

// RepositoryByID는 설치 토큰으로 현재 이름을 읽는다. 공개 저장소는 설치에서 빠져도
// 읽을 수 있으므로 접근을 허용하기 전에 현재 이름으로 InstallationID를 확인해야 한다.
func (a App) RepositoryByID(ctx context.Context, installation, repo int64) (Repository, string, error) {
	jwt, err := a.jwt(time.Now())
	if err != nil {
		return Repository{}, "", err
	}
	var auth struct{ Token string }
	_, err = a.request(ctx, http.MethodPost, jwt, "create installation token", fmt.Sprintf("/app/installations/%d/access_tokens", installation), &auth)
	if errors.Is(err, ErrNotFound) {
		return Repository{}, "", ErrInstallationNotFound
	}
	// 토큰 발급의 403만으로는 설치 중지를 알 수 없어 설치 ID로 확인한다.
	if errors.Is(err, errForbidden) {
		_, checkErr := a.installation(ctx, fmt.Sprintf("/app/installations/%d", installation))
		if errors.Is(checkErr, ErrSuspended) {
			return Repository{}, "", ErrSuspended
		}
		if errors.Is(checkErr, ErrNotFound) {
			return Repository{}, "", ErrInstallationNotFound
		}
		if checkErr != nil {
			return Repository{}, "", checkErr
		}
	}
	if err != nil {
		return Repository{}, "", appError(err)
	}
	if auth.Token == "" {
		return Repository{}, "", errors.New("github: missing installation token")
	}
	var result Repository
	_, err = a.get(ctx, auth.Token, "read installed repository", fmt.Sprintf("/repositories/%d", repo), &result)
	if err != nil {
		return Repository{}, "", appError(err)
	}
	if result.ID != repo || result.FullName == "" {
		return Repository{}, "", errors.New("github: invalid installed repository")
	}
	return result, auth.Token, nil
}
