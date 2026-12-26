package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sena-1212/liftoff/internal/autobuild"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/logship"
)

// spoolRunner는 자동 빌드의 docker 명령을 실행하고 가린 출력을 스풀에 쓴다.
type spoolRunner struct {
	socket string
	docker []string // docker 앞의 env 설정까지 담은 명령
	raw    bool
	halted bool // 로그를 끝까지 쓰지 못했다. 이 뒤로는 넘기지 않는다.
}

func (r *spoolRunner) shipped(ok bool) {
	if !ok {
		r.socket, r.halted = "", true
	}
}

// wholeLines는 원문의 끝부분에서 앞이 잘린 줄을 뺀다. 잘린 값은 나중에 가릴 수 없다.
func wholeLines(text string) string {
	if len(text) < deploy.LogSummaryBytes {
		return text
	}
	_, rest, _ := strings.Cut(text[len(text)-deploy.LogSummaryBytes:], "\n")
	return rest
}

func (r *spoolRunner) Docker(ctx context.Context, logged bool, timeout time.Duration, args ...string) (autobuild.Result, error) {
	res, err := logship.Run(ctx, logship.RunOptions{Socket: r.socket, Stage: deploy.LogStageBuild, Quiet: !logged,
		Timeout: timeout, Args: slices.Concat(r.docker, args)})
	if err != nil {
		return autobuild.Result{}, err
	}
	r.shipped(res.Shipped)
	if r.raw {
		res.Summary = wholeLines(res.Raw)
	}
	return autobuild.Result{Failed: res.Outcome == logship.OutcomeFailed, TimedOut: res.Outcome == logship.OutcomeTimeout,
		Raw: res.Raw, Summary: res.Summary}, nil
}

func (r *spoolRunner) Log(text string) string {
	summary, ok := logship.WriteText(r.socket, deploy.LogStageBuild, text)
	r.shipped(ok)
	if r.raw {
		return wholeLines(text)
	}
	return summary
}

func autoBuild(flags *flag.FlagSet, args []string, socket *string) error {
	var opts autobuild.Options
	timeout := flags.Duration("timeout", 0, "time limit of the whole build")
	result := flags.String("result", "", "result file")
	previous := flags.String("previous", "", "language versions of the last automatic build (JSON)")
	raw := flags.Bool("raw", false, "put the unredacted output in the failure reason")
	flags.StringVar(&opts.Source, "source", "", "repository directory")
	flags.StringVar(&opts.Dir, "dir", "", "working directory to create")
	flags.StringVar(&opts.Intermediate, "intermediate", "", "name of the image before labelling")
	flags.StringVar(&opts.CacheKey, "cache-key", "", "name of the app's cache folders")
	flags.Func("build-arg", "NAME=VALUE of a plain variable", func(s string) error {
		name, value, ok := strings.Cut(s, "=")
		if !ok {
			return errors.New("want NAME=VALUE")
		}
		opts.Vars = append(opts.Vars, autobuild.Var{Name: name, Value: value})
		return nil
	})
	flags.Func("secret", "id=NAME,src=FILE of a secret variable", func(s string) error {
		name, file, ok := strings.Cut(strings.TrimPrefix(s, "id="), ",src=")
		if !ok {
			return errors.New("want id=NAME,src=FILE")
		}
		opts.Vars = append(opts.Vars, autobuild.Var{Name: name, File: file, Secret: true})
		return nil
	})
	for _, name := range []string{"tag", "label"} {
		flags.Func(name, "docker build --"+name+" of the image", func(s string) error {
			opts.ImageArgs = append(opts.ImageArgs, "--"+name, s)
			return nil
		})
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *result == "" || *timeout <= 0 || opts.Source == "" || opts.Dir == "" || opts.Intermediate == "" || flags.NArg() == 0 {
		return errors.New("--result, --timeout, --source, --dir, --intermediate and a docker command are required")
	}
	if *previous != "" {
		if err := json.Unmarshal([]byte(*previous), &opts.Previous); err != nil {
			return errors.New("--previous must be a JSON object")
		}
	}
	opts.Timeout = *timeout
	// 레지스트리에 앱 이미지 하나만 올린다(Dockerfile 빌드와 같다).
	opts.ImageArgs = append(opts.ImageArgs, "--provenance=false")
	runner := &spoolRunner{socket: *socket, docker: flags.Args(), raw: *raw}
	packages, err := autobuild.Build(context.Background(), runner, opts)
	outcome, code, reason := logship.OutcomeOK, deploy.ReasonCode(""), ""
	if err != nil {
		var failure *deploy.Failure
		if !errors.As(err, &failure) {
			return err
		}
		outcome, code, reason = logship.OutcomeFailed, failure.Code, strings.TrimSuffix(failure.Reason, ": ")
		if code == deploy.BuildTimeout {
			outcome = logship.OutcomeTimeout
		}
	}
	versions, err := json.Marshal(packages)
	if err != nil {
		return err
	}
	shipped := "1"
	if runner.halted {
		shipped = "0"
	}
	return writeFile(*result, fmt.Sprintf("%s\n%s\n%s\n%s\n%s", outcome, code, shipped, versions, reason))
}
