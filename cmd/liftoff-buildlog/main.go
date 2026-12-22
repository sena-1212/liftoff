// liftoff-buildlog은 외부 빌더(지금은 CodeBuild) 안에서 빌드 스크립트(internal/buildscript/build.sh)가 쓰는 빌드 로그
// 처리기다. main-ci가 작은 컨테이너 이미지로 게시하고, 빌더가 pre_build에서 받아 내용 해시를 확인한 뒤 실행한다.
// GitHub Actions runner·Buildkite agent처럼 처리기가 명령을 실행하고, 전송은 빌드마다 하나 뜨는 serve가 맡는다.
//
//	liftoff-buildlog serve --socket S --url U [--registry HOST] [--registry-account ACCOUNT]
//	    표준 입력으로 로그 토큰을 받는다. 소켓의 폴더(로그 폴더, 0700)에 가릴 값 파일(secrets, 토큰·레지스트리)·상태 파일
//	    (state)·스풀(spool/)을 만들고 소켓을 연 뒤 표준 출력에 ready를 쓴다. 명령들이 스풀에 쓴 가린 줄을 명령 사이에도
//	    보낸다. 스풀은 4MiB를 넘으면 오래된 것부터 버린다.
//	liftoff-buildlog run --socket S --stage source|build --what 이름 --timeout 300s --result 파일 -- 명령 [인자...]
//	    명령을 자식으로 실행해 종료값·시간 초과를 재고, 원문 끝으로 분류하고, 로그 폴더의 가릴 값으로 가린 줄을 스풀에
//	    덧붙인다. 개인 키 상태는 상태 파일로 다음 명령에 넘긴다. serve에 묻거나 기다리지 않고 네트워크도 쓰지 않는다. 가릴 값
//	    파일이나 상태 파일을 읽지 못하면 로그를 넘기지 않는다(가리지 않은 출력은 어디에도 쓰지 않는다).
//	    결과 파일: 결과(ok|failed|timeout), 사유 코드, 로그를 끝까지 넘겼는지(1|0), 가린 요약 순서의 줄.
//	    명령을 시작하지 못하는 등 결과를 낼 수 없으면 결과 파일 없이 0이 아닌 값으로 끝난다.
//	liftoff-buildlog secret --socket S --user U
//	    표준 입력의 값을 로그 폴더의 가릴 값 파일에 덧붙인다(serve에 묻지 않는다).
//	liftoff-buildlog flush --socket S
//	    남은 조각과 끝 표시를 10초 안에 보내고 serve를 끝낸다. 로그가 서버에 다 가지 못했으면 그 까닭을 분류 단어 하나로
//	    표준 출력에 쓴다(serve_dead, serve_unresponsive, log_halted, log_dropped, log_unsent). 다 보냈으면 아무것도 쓰지 않는다.
//
// 출력 원문과 비밀값은 표준 출력·오류에 쓰지 않는다.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

// maxSecret은 가릴 값 하나의 상한이다.
const maxSecret = 64 << 10

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "liftoff-buildlog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: liftoff-buildlog serve|run|secret|flush --socket S")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	socket := flags.String("socket", "", "unix socket of the build's log server")
	switch args[0] {
	case "serve":
		url := flags.String("url", "", "build log API URL")
		registry := flags.String("registry", "", "registry host to redact")
		account := flags.String("registry-account", "", "registry account to redact")
		if err := parse(flags, args, socket); err != nil {
			return err
		}
		token, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<10))
		if err != nil {
			return err
		}
		// 빌드 단계가 끝나도(셸이 끝나도) 살아 있고, ready를 읽은 쪽이 닫은 표준 출력에 쓰다 죽지 않는다.
		signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
		return logship.Serve(context.Background(), logship.ServeOptions{Socket: *socket, URL: *url,
			Token: strings.TrimSpace(string(token)), Registry: *registry, RegistryAccount: *account, Ready: func() {
				_, _ = os.Stdout.WriteString("ready\n")
				_ = os.Stdout.Close()
			}})
	case "run":
		stage := flags.String("stage", "", "log stage (source or build)")
		what := flags.String("what", "", "command name for the header line and classification")
		timeout := flags.Duration("timeout", 0, "time limit of the command")
		result := flags.String("result", "", "result file")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *result == "" || *timeout <= 0 || flags.NArg() == 0 {
			return errors.New("--result, --timeout and a command are required")
		}
		r, err := logship.Run(context.Background(), logship.RunOptions{Socket: *socket, Stage: deploy.LogStage(*stage),
			What: *what, Timeout: *timeout, Args: flags.Args()})
		if err != nil {
			return err
		}
		shipped := "0"
		if r.Shipped {
			shipped = "1"
		}
		return writeFile(*result, fmt.Sprintf("%s\n%s\n%s\n%s", r.Outcome, r.Code, shipped, r.Summary))
	case "secret":
		user := flags.String("user", "", "login user of the value")
		if err := parse(flags, args, socket); err != nil {
			return err
		}
		// 잘린 값을 등록하면 나머지가 드러나므로 상한을 넘는 값은 등록하지 않는다(빌드 스크립트가 로그를 끈다).
		value, err := io.ReadAll(io.LimitReader(os.Stdin, maxSecret+1))
		if err != nil {
			return err
		}
		if len(value) > maxSecret {
			return errors.New("secret value is too long")
		}
		return logship.AddSecret(*socket, []byte(*user), value)
	case "flush":
		if err := parse(flags, args, socket); err != nil {
			return err
		}
		_, err := io.WriteString(os.Stdout, logship.Finish(*socket, logship.FlushTimeout))
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// parse는 옵션을 읽고 소켓이 있는지 본다.
func parse(flags *flag.FlagSet, args []string, socket *string) error {
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *socket == "" {
		return errors.New("--socket is required")
	}
	return nil
}

func writeFile(path, content string) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil { // #nosec G703 -- 빌드 스크립트가 준 작업 폴더의 경로다.
		return err
	}
	return os.Rename(tmp, path) // #nosec G703 -- 빌드 스크립트가 준 작업 폴더의 경로다.
}
