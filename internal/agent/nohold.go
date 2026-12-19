//go:build !liftoff_test

package agent

import "context"

type testHooks struct{}

func (*Agent) hold(context.Context, string) {}
