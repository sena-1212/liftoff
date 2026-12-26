// liftoff-buildlog은 외부 빌더 안에서 빌드 스크립트를 내주고 로그를 다루는 처리기다. 출력 원문과 비밀값은 표준 출력·오류에 쓰지 않는다.
// serve --socket S --url U [--registry HOST] [--registry-account ACCOUNT]
//
//	표준 입력의 로그 토큰으로 스풀의 줄을 보낸다. 준비되면 ready를 쓴다.
//
// run --socket S --stage source|build --what 이름 --timeout 300s --result 파일 -- 명령 [인자...]
//
//	명령을 실행하고 가린 출력을 스풀에 쓴다. 결과 파일의 줄: 결과(ok|failed|timeout), 사유 코드, 로그를 끝까지 넘겼는지(1|0), 가린 요약.
//
// auto-build --socket S --timeout 1200s --result 파일 --source 폴더 --dir 폴더 --intermediate 이미지 --cache-key 키 [--previous JSON] [--raw]
// [--build-arg 이름=값]... [--secret id=이름,src=파일]... [--tag 이미지] [--label 이름=값]... -- docker 명령
//
//	Dockerfile이 없는 저장소를 감지해 이미지를 만든다. 결과 파일의 줄: run과 같은 세 줄, 쓴 언어 버전(JSON), 실패 이유.
//	--raw면 이유에 가리지 않은 출력을 담는다. 가릴 값을 셸만 아는, 로그를 끈 빌드에서 쓰고 셸이 가린다.
//
// secret --socket S [--user U]
//
//	표준 입력의 값을 가릴 값에 더한다. 로그인 암호면 그 사용자를 --user로 준다.
//
// flush --socket S
//
//	남은 로그를 보내고 serve를 끝낸다. 다 가지 못했으면 그 까닭(logship의 Cut…)을 쓴다.
//
// script start|build|finish
//
//	그 단계에서 실행할 셸 스크립트를 쓴다.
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

	"github.com/sena-1212/liftoff/internal/buildscript"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

// 가릴 값 하나의 상한.
const maxSecret = 64 << 10

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "liftoff-buildlog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: liftoff-buildlog serve|run|auto-build|secret|flush --socket S, or script start|build|finish")
	}
	if args[0] == "script" {
		var script string
		if len(args) == 2 {
			script = buildscript.Script(args[1])
		}
		if script == "" {
			return errors.New("usage: liftoff-buildlog script start|build|finish")
		}
		_, err := io.WriteString(os.Stdout, script)
		return err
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
		// 빌드 단계의 셸이 끝나도 살아 있고, 닫힌 표준 출력에 쓰다 죽지 않는다.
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
	case "auto-build":
		return autoBuild(flags, args[1:], socket)
	case "secret":
		user := flags.String("user", "", "login user of the value")
		if err := parse(flags, args, socket); err != nil {
			return err
		}
		// 잘린 값을 등록하면 나머지가 드러나므로 상한을 넘으면 등록하지 않는다.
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
