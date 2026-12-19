package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/deploy/deploytest"
	"github.com/sena-1212/liftoff/internal/protocol"
)

type imagePullFunc func(context.Context, string) error

func (f imagePullFunc) EnsureImage(ctx context.Context, ref string) error { return f(ctx, ref) }

func TestStartPullsBeforeGrant(t *testing.T) {
	const ref = "registry.example/blog@sha256:abc"
	for _, test := range []struct {
		name         string
		ref          string
		hasPuller    bool
		void         bool
		wantAttempts int
	}{
		{name: "retry before grant", ref: ref, hasPuller: true, wantAttempts: 3},
		{name: "rollback while pulling", ref: ref, hasPuller: true, void: true, wantAttempts: 3},
		{name: "optional puller", ref: ref},
		{name: "local image ID", ref: "sha256:abc", hasPuller: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server := newFakeServer(true)
				runtime := &deploytest.FakeRuntime{}
				a := &Agent{Server: server, Runtime: runtime, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				attempts := 0
				if test.hasPuller {
					a.ImagePuller = imagePullFunc(func(_ context.Context, got string) error {
						attempts++
						if got != ref || len(server.grants) != 0 || len(runtime.Containers()) != 0 {
							t.Fatalf("pull ref=%q grants=%v containers=%v", got, server.grants, runtime.Containers())
						}
						if attempts < 3 {
							return errors.New("temporary registry failure")
						}
						if test.void {
							server.granted = false
						}
						return nil
					})
				}
				a.execute(t.Context(), command(t, "start", protocol.KindStart, deploy.ContainerSpec{Name: "blog", Image: test.ref}))
				_, started := runtime.Containers()["blog"]
				_, reported := server.results["start"]
				if attempts != test.wantAttempts || len(server.grants) != 1 || started == test.void || reported == test.void {
					t.Fatalf("attempts=%d grants=%d started=%t reported=%t", attempts, len(server.grants), started, reported)
				}
			})
		})
	}
}

func TestStartReportsDefinitePullFailure(t *testing.T) {
	const ref = "registry.example/blog@sha256:abc"
	for _, reason := range []string{"manifest unknown", "context deadline exceeded", "context canceled"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				server := newFakeServer(true)
				runtime := &deploytest.FakeRuntime{}
				var attemptTimes []time.Duration
				started := time.Now()
				pull := imagePullFunc(func(_ context.Context, _ string) error {
					attemptTimes = append(attemptTimes, time.Since(started))
					switch reason {
					case "context canceled":
						time.AfterFunc(time.Second, cancel)
					case "context deadline exceeded":
						time.Sleep(10*time.Minute - time.Second)
					}
					return errors.New(reason)
				})
				a := &Agent{
					Server: server, Runtime: runtime, ImagePuller: pull,
					Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				}
				a.execute(ctx, command(t, "start", protocol.KindStart, deploy.ContainerSpec{Name: "blog", Image: ref}))
				got := server.results["start"]
				if got.Outcome != protocol.OutcomeFailed || !strings.Contains(got.Reason, ref) || !strings.Contains(got.Reason, reason) ||
					len(server.grants) != 0 || len(runtime.Containers()) != 0 {
					t.Fatalf("result=%+v grants=%v containers=%v", got, server.grants, runtime.Containers())
				}
				wantTimes := []time.Duration{0, 2 * time.Second, 7 * time.Second}
				wantElapsed := 7 * time.Second
				switch reason {
				case "context deadline exceeded":
					wantTimes, wantElapsed = []time.Duration{0}, 10*time.Minute
				case "context canceled":
					wantTimes, wantElapsed = []time.Duration{0}, time.Second
				}
				if !slices.Equal(attemptTimes, wantTimes) || time.Since(started) != wantElapsed {
					t.Fatalf("pull attempts at %v, finished at %s; want %v and %s",
						attemptTimes, time.Since(started), wantTimes, wantElapsed)
				}
			})
		})
	}
}
