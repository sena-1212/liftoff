package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentRetriesPollAfterHTTPTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firstCanceled := make(chan struct{})
	retried := make(chan struct{})
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/agent/v1/poll" {
			t.Errorf("unexpected request: %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch polls.Add(1) {
		case 1:
			// 헤더만 보내고 본문이 멈춘 경우도 폴링 기한 안에 끊어야 한다.
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-req.Context().Done()
			close(firstCanceled)
		case 2:
			fmt.Fprint(w, `{"commands":[]}`)
			close(retried)
		default:
			fmt.Fprint(w, `{"commands":[]}`)
		}
	}))
	defer server.Close()
	client := NewHTTPServer(server.URL, "")
	client.PollTimeout = 300 * time.Millisecond
	a := &Agent{Server: client, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	stopped := make(chan struct{})
	go func() {
		a.Run(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	for _, event := range []struct {
		done <-chan struct{}
		name string
	}{{firstCanceled, "first poll cancellation"}, {retried, "next poll"}} {
		select {
		case <-event.done:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", event.name)
		}
	}
}
