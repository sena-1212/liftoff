package api

import (
	"errors"
	"io"
	"net/http"

	"github.com/sena-1212/liftoff/internal/store"
	"github.com/sena-1212/liftoff/internal/webhook"
)

// GitHub은 25MB가 넘는 payload를 보내지 않는다.
const maxWebhookBody = 25 << 20

type webhookResponse struct {
	Result        string  `json:"result"` // accepted 또는 ignored
	Reason        string  `json:"reason,omitempty"`
	DeploymentIDs []int64 `json:"deployment_ids,omitempty"`
}

func ignored(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusOK, webhookResponse{Result: "ignored", Reason: reason})
}

// handleGitHubWebhook은 서명이 맞는 push에서 등록된 저장소의 배포 브랜치가 갱신됐을 때
// after 커밋의 자동 배포를 대기 상태로 만든다.
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	body := signedPayload(w, r, s.webhookSecret, s.PreviousWebhookSecret)
	if body == nil {
		return
	}
	s.acceptPush(w, r, body, false)
}

func signedPayload(w http.ResponseWriter, r *http.Request, secret, previous []byte) []byte {
	body, err := io.ReadAll(limitBody(w, r, maxWebhookBody))
	if writeIfTooLarge(w, err, "webhook payload is too large") {
		return nil
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "webhook payload could not be read")
		return nil
	}
	// 서명을 가장 먼저 확인한다. 서명이 틀린 요청의 내용은 해석하지 않는다.
	sig := r.Header.Get(webhook.HeaderSignature)
	currentOK := webhook.Verify(secret, body, sig) == nil
	previousOK := len(previous) > 0 && webhook.Verify(previous, body, sig) == nil
	if len(secret) == 0 || (!currentOK && !previousOK) {
		writeError(w, http.StatusUnauthorized, "invalid_signature", "webhook signature is missing or invalid")
		return nil
	}
	return body
}

func (s *Server) acceptPush(w http.ResponseWriter, r *http.Request, body []byte, app bool) {
	if event := r.Header.Get(webhook.HeaderEvent); event != "push" {
		ignored(w, "event is not a push")
		return
	}
	deliveryID := r.Header.Get(webhook.HeaderDelivery)
	if deliveryID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", webhook.HeaderDelivery+" header is required")
		return
	}
	push, err := webhook.ParsePush(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "push payload is not valid JSON")
		return
	}
	branch, ok := push.Branch()
	if !ok {
		ignored(w, "push does not update a branch")
		return
	}
	var repoID int64
	if app {
		repoID = push.RepoID
		deliveryID = "app:" + deliveryID
	}
	if (app && repoID <= 0) || (!app && push.CloneURL == "") {
		ignored(w, "push has no repository")
		return
	}

	deployments, err := s.store.CreateAutoDeployments(r.Context(), store.Push{
		DeliveryID: deliveryID, RepoID: repoID,
		RepoKey:   webhook.RepoKey(push.CloneURL),
		Branch:    branch,
		CommitSHA: push.After,
	})
	if errors.Is(err, store.ErrDuplicateDelivery) {
		ignored(w, "delivery was already processed")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(deployments) == 0 {
		ignored(w, "no app is registered for this repository and branch")
		return
	}
	ids := make([]int64, 0, len(deployments))
	for _, d := range deployments {
		ids = append(ids, d.ID)
	}
	s.log.InfoContext(r.Context(), "auto deployments queued", "delivery", deliveryID, "branch", branch, "commit", push.After, "deployments", ids)
	writeJSON(w, http.StatusAccepted, webhookResponse{Result: "accepted", DeploymentIDs: ids})
}
