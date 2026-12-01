package task

import (
	"context"

	"github.com/xichan96/cortex/session"
)

type SessionSwapper interface {
	Current() *session.Session
	Handoff(ctx context.Context, t *Task) error
}
