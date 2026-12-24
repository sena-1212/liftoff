// Package appaccess는 앱의 저장소 접근 권한을 GitHub에서 확인한다.
package appaccess

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

type Worker struct {
	Log      *slog.Logger
	Store    *store.Store
	App      github.App
	AdminIDs []int64
	// Interval은 알림을 놓쳐도 요청을 찾는 간격이다. 0이면 checkInterval이다.
	Interval time.Duration
}

func (w Worker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

const (
	removed   = "repository_removed"
	deleted   = "installation_deleted"
	suspended = "installation_suspended"
)

// ErrAccessLost는 저장소가 GitHub App 설치에서 빠졌거나 설치가 삭제·중지됐다는 뜻이다.
var ErrAccessLost = errors.New("appaccess: repository access lost")

func retryDelay(attempts int, err error, maxDelay time.Duration) time.Duration {
	var limit *github.RateLimitError
	if errors.As(err, &limit) {
		// 0 이하를 돌려주면 빌드 전 확인이 통과로 읽힌다.
		return max(limit.RetryAfter, time.Second)
	}
	return min(10*time.Second<<min(attempts, 5), maxDelay)
}

func (w Worker) repository(ctx context.Context, c *store.AccessCheck) (github.Repository, string, error) {
	repo, token, err := w.App.RepositoryByID(ctx, c.InstallationID, c.RepoID)
	if err != nil && (!errors.Is(err, github.ErrNotFound) || errors.Is(err, github.ErrSuspended)) {
		return github.Repository{}, "", err
	}

	// 공개 저장소는 설치에서 빠져도 읽히므로 설치를 따로 확인한다.
	// 기존 설치로 읽지 못하면 저장해 둔 이름으로 재설치를 찾는다.
	name := c.FullName
	if err == nil {
		name = repo.FullName
	}
	id, lookupErr := w.App.InstallationID(ctx, name)
	if lookupErr != nil {
		if errors.Is(err, github.ErrInstallationNotFound) && errors.Is(lookupErr, github.ErrNotFound) && !errors.Is(lookupErr, github.ErrSuspended) {
			return github.Repository{}, "", err
		}
		return github.Repository{}, "", lookupErr
	}
	if id == c.InstallationID {
		return repo, token, err
	}

	repo, token, err = w.App.RepositoryByID(ctx, id, c.RepoID)
	if err != nil {
		return github.Repository{}, "", err
	}
	// 옛 이름을 다른 저장소가 쓰고 있을 수 있어 실제 저장소의 설치를 다시 확인한다.
	if repo.FullName != name {
		current, err := w.App.InstallationID(ctx, repo.FullName)
		if err != nil {
			return github.Repository{}, "", err
		}
		if current != id {
			return github.Repository{}, "", github.ErrNotFound
		}
	}
	c.InstallationID = id
	return repo, token, nil
}

// connection은 확인한 저장소의 지금 상태다. reason이 있으면 접근이 끊겼다.
type connection struct {
	name, token, reason string
	installation        int64
	private             bool
}

// check는 접근을 확인하고, 확인이 끝난 경우에만 상태를 저장한다.
func (w Worker) check(ctx, read context.Context, c store.AccessCheck) (connection, error) {
	var reason string
	repo, token, err := w.repository(read, &c)
	switch {
	case errors.Is(err, github.ErrSuspended):
		reason = suspended
	case errors.Is(err, github.ErrInstallationNotFound):
		reason = deleted
	case errors.Is(err, github.ErrNotFound):
		reason = removed
	case err != nil:
		return connection{}, err
	default:
		c.FullName = repo.FullName
	}
	return connection{name: c.FullName, token: token, reason: reason, installation: c.InstallationID, private: repo.Private},
		w.Store.SaveAccess(ctx, c, reason)
}

// SourceToken은 앱의 저장소 하나를 읽는 토큰을 새로 만든다. 접근이 끊겼으면 상태를 저장하고 ErrAccessLost다.
// 다른 오류는 다시 시도할 수 있다. read는 GitHub를 읽는 제한 시간이다.
func (w Worker) SourceToken(ctx, read context.Context, c store.AccessCheck) (string, error) {
	token, err := w.App.SourceToken(read, c.InstallationID, c.RepoID)
	if !errors.Is(err, github.ErrNotFound) {
		return token, err
	}
	// 설치를 다시 만들었거나 저장소를 뺐다 넣었을 수 있어 다시 확인한 뒤에 정한다.
	found, err := w.check(ctx, read, c)
	if err != nil {
		return "", err
	}
	if found.reason != "" {
		return "", ErrAccessLost
	}
	return w.App.SourceToken(read, found.installation, c.RepoID)
}

func (w Worker) BeforeBuild(ctx context.Context, p queue.Pending) (queue.Decision, error) {
	owner, err := w.Store.UserByID(ctx, p.OwnerID)
	if err != nil {
		return queue.Decision{}, err
	}
	if owner.EffectiveStatus(w.AdminIDs) != store.UserApproved {
		return queue.Decision{Code: deploy.OwnerNotApproved, Failure: "app owner is no longer approved"}, nil
	}
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found, err := w.check(ctx, read, p.AccessCheck)
	if err == nil && found.reason != "" {
		return queue.Decision{Code: deploy.AccessLost, Failure: "repository access lost"}, nil
	}
	if err == nil && found.private {
		// 공개 저장소는 누구나 읽을 수 있어 비공개일 때만 주인의 권한을 본다.
		var allowed bool
		allowed, err = w.App.UserCanRead(read, found.token, found.name, owner.GitHubID)
		if err == nil && !allowed {
			return queue.Decision{Code: deploy.OwnerAccessLost, Failure: "app owner can no longer read the repository"}, nil
		}
	}
	if err == nil {
		// 롤백과 다시 배포는 접수할 때 고른 커밋을 그대로 쓴다.
		if p.Kind != store.KindAuto && p.Kind != store.KindDeployLatest {
			return queue.Decision{}, nil
		}
		sha, message, branchErr := w.App.BranchHead(read, found.token, found.name, p.Branch)
		if branchErr == nil {
			return queue.Decision{SHA: sha, Message: message, Skip: sha == p.ServingSHA}, nil
		}
		if errors.Is(branchErr, github.ErrNotFound) {
			return queue.Decision{Code: deploy.BranchMissing, Failure: "branch not found"}, nil
		}
		if errors.Is(branchErr, github.ErrUnauthorized) {
			w.log().ErrorContext(ctx, "GitHub App 설치 토큰 인증 실패")
		}
		err = branchErr
	}
	// 앱의 다음 차례를 미루면 프록시 점검과 확정도 함께 미뤄진다.
	const maxWait = time.Minute
	delay := retryDelay(p.Attempts, err, maxWait)
	if p.Attempts >= 4 || delay > maxWait {
		return queue.Decision{Code: deploy.GitHubUnavailable, Failure: "could not verify the deployment repository on GitHub"}, nil
	}
	return queue.Decision{RetryAfter: delay}, nil
}

func (w Worker) process(ctx context.Context) error {
	c, err := w.Store.ClaimAccessCheck(ctx)
	if err != nil {
		return err
	}
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = w.check(ctx, read, c)
	if err != nil {
		return w.Store.RetryAccessCheck(ctx, c, retryDelay(c.Attempts, err, 5*time.Minute))
	}
	return nil
}

const (
	// checkInterval은 알림을 놓쳐도 요청을 찾는 간격이다.
	checkInterval = time.Minute
	// checkRest는 찾기에 실패했거나 지금 할 수 있는 확인을 다른 서버가 먼저 잡았을 때 다시 찾기까지의 간격이다.
	checkRest = time.Second
)

// Run은 요청된 접근 확인을 ctx가 끝날 때까지 한다. 알림을 받거나 다음 확인을 할 수 있는 때에 찾는다.
func (w Worker) Run(ctx context.Context) {
	requested, unsubscribe := w.Store.Subscribe(store.SignalAccess)
	defer unsubscribe()
	for ctx.Err() == nil {
		err := w.process(ctx)
		if err == nil {
			continue
		}
		wait := cmp.Or(w.Interval, checkInterval)
		if errors.Is(err, store.ErrNotFound) {
			var due time.Duration
			var ok bool
			if due, ok, err = w.Store.NextAccessCheck(ctx); ok {
				wait = min(wait, due)
			}
			if due == 0 && ok {
				wait = checkRest
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				w.log().ErrorContext(ctx, "저장소 접근 확인 실패", "error", err)
			}
			wait = checkRest
		}
		select {
		case <-ctx.Done():
		case <-requested:
		case <-time.After(wait):
		}
	}
}
