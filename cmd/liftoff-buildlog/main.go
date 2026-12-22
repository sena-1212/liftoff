// liftoff-buildlog은 CodeBuild 안에서 빌드 스크립트(internal/awsbuild/build.sh)가 쓰는 빌드 로그 처리기다. 서버 이미지에
// 들어 있고, 빌드가 시작할 때 서버에서 받아 SHA-256을 확인한 뒤 실행한다.
//
//	liftoff-buildlog pipe --dir <로그 폴더> --stage source|build --what <명령> --result <파일>
//	    표준 입력(명령 출력 원문)을 가려 서버로 보내고, 실패 분류 코드(첫 줄)와 가린 요약을 결과 파일에 쓴다.
//	liftoff-buildlog flush --dir <로그 폴더>
//	    post_build에서 남은 조각과 끝 표시를 보낸다.
//
// 출력 원문과 비밀값은 표준 출력·오류에 쓰지 않는다.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "liftoff-buildlog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: liftoff-buildlog pipe|flush --dir DIR")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := flags.String("dir", "", "log directory")
	stage := flags.String("stage", "", "log stage (source or build)")
	what := flags.String("what", "", "command name for the header line")
	result := flags.String("result", "", "file for the failure code and summary")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dir == "" {
		return fmt.Errorf("--dir is required")
	}
	ctx := context.Background()
	switch args[0] {
	case "pipe":
		if *result == "" {
			return fmt.Errorf("--result is required")
		}
		r, err := logship.Pipe(ctx, *dir, deploy.LogStage(*stage), *what, os.Stdin, logship.Options{})
		if err != nil {
			return err
		}
		tmp := *result + ".new"
		if err := os.WriteFile(tmp, []byte(string(r.Code)+"\n"+r.Summary), 0o600); err != nil { // #nosec G703 -- 빌드 스크립트가 준 작업 폴더의 경로다.
			return err
		}
		return os.Rename(tmp, *result) // #nosec G703 -- 빌드 스크립트가 준 작업 폴더의 경로다.
	case "flush":
		return logship.Flush(ctx, *dir, logship.Options{})
	}
	return fmt.Errorf("unknown command %q", args[0])
}
