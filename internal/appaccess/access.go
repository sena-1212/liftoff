// Package appaccess는 설치 알림을 받은 뒤와 배포를 시작하기 전에 GitHub에서 현재 접근 권한을 확인한다.
package appaccess

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sena-1212/liftoff/internal/github"
	"github.com/sena-1212/liftoff/internal/queue"
	"github.com/sena-1212/liftoff/internal/store"
)

type Worker struct {
	Store    *store.Store
	App      github.App
	AdminIDs []int64
}

const (
	removed   = "repository_removed"
	deleted   = "installation_deleted"
	suspended = "installation_suspended"
	private   = "private_repository"
)

func retryDelay(attempts int, err error, maxDelay time.Duration) time.Duration {
	var limit *github.RateLimitError
	if errors.As(err, &limit) {
		return limit.RetryAfter
	}
	return min(10*time.Second<<min(attempts, 5), maxDelay)
}

// check는 확인이 끝난 경우에만 접근 상태를 저장한다. 설치 토큰은 이 확인에서만 쓴다.
func (w Worker) check(ctx, read context.Context, c store.AccessCheck) (name, token, reason string, err error) {
	repo, token, err := w.App.InstalledRepository(read, c.InstallationID, c.RepoID)
	if errors.Is(err, github.ErrNotFound) && !errors.Is(err, github.ErrSuspended) {
		// 재설치로 설치 ID가 바뀌었을 때만 새 설치의 토큰으로 같은 저장소를 다시 읽는다.
		id, lookupErr := w.App.InstallationID(read, c.FullName)
		switch {
		case errors.Is(lookupErr, github.ErrSuspended):
			err = lookupErr
		case lookupErr != nil && !errors.Is(lookupErr, github.ErrNotFound):
			return "", "", "", lookupErr
		case lookupErr == nil && id != c.InstallationID:
			repo, token, err = w.App.InstalledRepository(read, id, c.RepoID)
			if err == nil {
				c.InstallationID = id
			}
		}
	}
	switch {
	case errors.Is(err, github.ErrSuspended):
		reason = suspended
	case errors.Is(err, github.ErrInstallationNotFound):
		reason = deleted
	case errors.Is(err, github.ErrNotFound):
		reason = removed
	case err != nil:
		return "", "", "", err
	default:
		c.FullName = repo.FullName
		if repo.Private {
			reason = private
		}
	}
	return c.FullName, token, reason, w.Store.SaveAccess(ctx, c, reason)
}

func (w Worker) BeforeBuild(ctx context.Context, p queue.Pending) (queue.Decision, error) {
	owner, err := w.Store.UserByID(ctx, p.OwnerID)
	if err != nil {
		return queue.Decision{}, err
	}
	if owner.EffectiveStatus(w.AdminIDs) != store.UserApproved {
		return queue.Decision{Failure: "주인의 승인이 취소되었습니다."}, nil
	}
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	name, token, reason, err := w.check(ctx, read, p.AccessCheck)
	if err == nil && reason != "" {
		if reason == private {
			return queue.Decision{Failure: "비공개 저장소는 지원하지 않습니다."}, nil
		}
		return queue.Decision{Failure: "저장소 접근이 끊겼습니다."}, nil
	}
	if err == nil {
		// 롤백과 다시 배포는 접수할 때 고른 커밋을 그대로 쓴다.
		if p.Kind != store.KindAuto && p.Kind != store.KindDeployLatest {
			return queue.Decision{}, nil
		}
		sha, branchErr := w.App.BranchHead(read, token, name, p.Branch)
		if branchErr == nil {
			return queue.Decision{SHA: sha, Skip: sha == p.ServingSHA}, nil
		}
		if errors.Is(branchErr, github.ErrNotFound) {
			return queue.Decision{Failure: "브랜치를 찾을 수 없습니다."}, nil
		}
		if errors.Is(branchErr, github.ErrUnauthorized) {
			slog.Error("GitHub App 설치 토큰 인증 실패")
		}
		err = branchErr
	}
	// 앱의 다음 차례를 미루면 프록시 점검과 확정도 함께 미뤄진다.
	const maxWait = time.Minute
	delay := retryDelay(p.Attempts, err, maxWait)
	if p.Attempts >= 4 || delay > maxWait {
		return queue.Decision{Failure: "GitHub에서 배포할 저장소를 확인하지 못했습니다."}, nil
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
	_, _, _, err = w.check(ctx, read, c)
	if err != nil {
		return w.Store.RetryAccessCheck(ctx, c, retryDelay(c.Attempts, err, 5*time.Minute))
	}
	return nil
}

func (w Worker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := w.process(ctx)
		if err == nil {
			continue
		}
		if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
			slog.Error("저장소 접근 확인 실패", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
