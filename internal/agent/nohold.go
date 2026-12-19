//go:build !liftoff_test

package agent

import "context"

type testHooks struct{}

func (*testHooks) hold(context.Context, string) {}
