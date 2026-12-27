// Package nativeargs carries extra argv from keel/exec/agent to a native
// adapter's Run through the context. It is the one channel for flags that no
// exported Request field sets, so a consumer cannot append arbitrary flags
// (for example a second --permission-mode) to a native run.
//
// exec/agent's InferenceProber is the only writer: its claude recipe needs
// flags that claude.Request does not model (keel/requirement-236).
//
// DHF-REQ: keel/requirement-236
package nativeargs

import (
	"context"
	"slices"
)

type key struct{}

// With returns a context that carries args. The slice is copied.
func With(ctx context.Context, args []string) context.Context {
	return context.WithValue(ctx, key{}, slices.Clone(args))
}

// From returns the args ctx carries, or nil. The slice is a copy.
func From(ctx context.Context) []string {
	args, _ := ctx.Value(key{}).([]string)
	return slices.Clone(args)
}
