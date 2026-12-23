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
	"net/url"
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

// installationToken은 설치 토큰을 만든다. body가 nil이면 설치의 저장소와 권한 전체를 쓴다.
func (a App) installationToken(ctx context.Context, installation int64, body any) (string, error) {
	jwt, err := a.jwt(time.Now())
	if err != nil {
		return "", err
	}
	var auth struct{ Token string }
	_, err = a.request(ctx, http.MethodPost, jwt, "create installation token", fmt.Sprintf("/app/installations/%d/access_tokens", installation), body, &auth)
	if errors.Is(err, ErrNotFound) {
		return "", ErrInstallationNotFound
	}
	// 403만으로는 설치 중지를 알 수 없어 설치 ID로 확인한다.
	if errors.Is(err, errForbidden) {
		_, checkErr := a.installation(ctx, fmt.Sprintf("/app/installations/%d", installation))
		if errors.Is(checkErr, ErrSuspended) {
			return "", ErrSuspended
		}
		if errors.Is(checkErr, ErrNotFound) {
			return "", ErrInstallationNotFound
		}
		if checkErr != nil {
			return "", checkErr
		}
	}
	if err != nil {
		return "", appError(err)
	}
	if auth.Token == "" {
		return "", errors.New("github: missing installation token")
	}
	return auth.Token, nil
}

// SourceToken은 저장소 하나의 내용을 읽는 설치 토큰을 만든다. 1시간 뒤 만료된다.
// 설치에서 빠진 저장소면 GitHub가 422로 답한다(문서에 없음). ErrNotFound로 돌려주며, 부르는 쪽이 접근을 다시 확인한다.
func (a App) SourceToken(ctx context.Context, installation, repo int64) (string, error) {
	token, err := a.installationToken(ctx, installation, map[string]any{
		"repository_ids": []int64{repo},
		"permissions":    map[string]string{"contents": "read", "metadata": "read"},
	})
	if errors.Is(err, errUnprocessable) {
		return "", fmt.Errorf("github: create installation token: %w: %w", errUnprocessable, ErrNotFound)
	}
	return token, err
}

// UserCanRead는 GitHub 계정이 저장소를 읽을 수 있는지 확인한다. 확인하지 못하면 오류다.
// 이름은 바뀌고 다른 계정이 가져갈 수 있어 숫자 ID로 맞춰 본다.
func (a App) UserCanRead(ctx context.Context, token, fullName string, userID int64) (bool, error) {
	var user struct {
		ID    int64
		Login string
	}
	_, err := a.get(ctx, token, "read user", fmt.Sprintf("/user/%d", userID), &user)
	if errors.Is(err, ErrNotFound) {
		return false, nil // 계정이 삭제됐다.
	}
	if err != nil {
		return false, appError(err)
	}
	if user.ID != userID || user.Login == "" {
		return false, errors.New("github: invalid user")
	}
	var result struct {
		Permission string
		User       struct{ ID int64 }
	}
	_, err = a.get(ctx, token, "read repository permission", "/repos/"+fullName+"/collaborators/"+url.PathEscape(user.Login)+"/permission", &result)
	if errors.Is(err, ErrNotFound) {
		// 404는 두 요청 사이에 이름이 바뀌었다는 뜻일 수 있다. 권한이 없는 계정은 200과 none이다.
		return false, errors.New("github: read repository permission: status 404")
	}
	if err != nil {
		return false, appError(err)
	}
	if result.User.ID != userID || result.Permission == "" {
		return false, errors.New("github: permission of another user")
	}
	return result.Permission != "none", nil
}

// RepositoryByID는 설치 토큰으로 저장소의 현재 이름을 읽는다.
// 공개 저장소는 설치에서 빠져도 읽히므로, 접근은 InstallationID로 따로 확인해야 한다.
func (a App) RepositoryByID(ctx context.Context, installation, repo int64) (Repository, string, error) {
	token, err := a.installationToken(ctx, installation, nil)
	if err != nil {
		return Repository{}, "", err
	}
	var result Repository
	_, err = a.get(ctx, token, "read installed repository", fmt.Sprintf("/repositories/%d", repo), &result)
	if err != nil {
		return Repository{}, "", appError(err)
	}
	if result.ID != repo || result.FullName == "" {
		return Repository{}, "", errors.New("github: invalid installed repository")
	}
	return result, token, nil
}
