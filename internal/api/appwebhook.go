package api

import (
	"net/http"

	"github.com/sena-1212/liftoff/internal/webhook"
)

func (s *Server) handleAppWebhook(w http.ResponseWriter, r *http.Request) {
	body := signedPayload(w, r, s.AppWebhookSecret, s.PreviousAppWebhookSecret)
	if body == nil {
		return
	}
	event := r.Header.Get(webhook.HeaderEvent)
	switch event {
	case "push":
		s.acceptPush(w, r, body, true)
	case "installation", "installation_repositories":
		installation, repos, err := webhook.AccessTargets(event, body)
		if err != nil {
			writeError(w, 400, "invalid_request", "invalid installation event")
			return
		}
		if installation == 0 && len(repos) == 0 {
			ignored(w, "no affected repositories")
			return
		}
		if err = s.store.RequestAccessCheck(r.Context(), installation, repos); err != nil {
			s.internalError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		ignored(w, "unsupported event")
	}
}
