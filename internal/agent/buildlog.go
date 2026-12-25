package agent

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
	"github.com/sena-1212/liftoff/internal/protocol"
)

// LogServer는 빌드 로그 조각을 받는 서버다. Server가 구현하지 않으면 로그를 보내지 않는다.
type LogServer interface {
	BuildLog(ctx context.Context, commandID string, chunk protocol.LogChunk) (accepted bool, err error)
}

const (
	// 빌드가 끝난 뒤 남은 조각과 끝 표시를 보내는 시간.
	logDrainTimeout = time.Minute
)

// buildLogShipper는 빌드 출력을 가려 logship.Shipper로 보낸다. deploy.BuildLog를 구현한다.
// 전송이 느리거나 실패해도 Write는 기다리지 않는다.
type buildLogShipper struct {
	mu      sync.Mutex
	stream  *deploy.LogStream
	shipper *logship.Shipper
	closed  bool
}

var _ deploy.BuildLog = (*buildLogShipper)(nil)

// shipBuildLog는 빌드 명령의 로그 전송을 시작한다. Close 뒤 logDrainTimeout이 지나거나 ctx가 끝나면 멈춘다.
func (a *Agent) shipBuildLog(server LogServer, commandID string) *buildLogShipper {
	shipper := logship.NewShipper(logSender{server: server, commandID: commandID}, logship.Options{
		Retryable: retryable,
		NotFound:  func(err error) bool { return statusOf(err) == http.StatusNotFound },
		Log:       a.Log.With("command", commandID),
	})
	s := &buildLogShipper{shipper: shipper}
	s.stream = deploy.NewLogStream(a.BuildSecrets, shipper.AddLine)
	ctx := a.logCtx
	if ctx == nil {
		ctx = context.Background()
	}
	a.logs.Go(func() { shipper.Run(ctx) })
	return s
}

// addCredential은 빌드 도중에 받은 자격 증명을 가릴 값에 더한다. git이 쓰기 전에 부른다.
func (s *buildLogShipper) addCredential(credential string) {
	var secrets deploy.Secrets
	secrets.AddBasic(deploy.SourceUser, credential)
	s.addSecrets(secrets)
}

// addEnv는 비밀값인 환경 변수를 가릴 값에 더한다. docker build가 쓰기 전에 부른다.
func (s *buildLogShipper) addEnv(vars []deploy.EnvVar) {
	var secrets deploy.Secrets
	for _, v := range vars {
		if v.Secret {
			secrets.Add(v.Value)
		}
	}
	s.addSecrets(secrets)
}

func (s *buildLogShipper) addSecrets(secrets deploy.Secrets) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream.AddSecrets(secrets)
}

func (s *buildLogShipper) Stage(stage deploy.LogStage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream.Flush()
	s.shipper.Stage(stage)
}

func (s *buildLogShipper) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		_, _ = s.stream.Write(p)
	}
	return len(p), nil
}

// Close는 남은 출력을 조각으로 끊고 끝 표시를 붙인다. 보내기는 기다리지 않는다.
func (s *buildLogShipper) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.stream.Flush()
	s.closed = true
	s.shipper.Close(time.Now().Add(logDrainTimeout))
}

type logSender struct {
	server    LogServer
	commandID string
}

func (l logSender) Send(ctx context.Context, c protocol.LogChunk) (bool, error) {
	return l.server.BuildLog(ctx, l.commandID, c)
}

func statusOf(err error) int {
	var response *responseError
	if errors.As(err, &response) {
		return response.status
	}
	return 0
}
