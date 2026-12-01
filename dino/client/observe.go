package client

import (
	"context"

	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/dino/session"
)

// TurnObservation is the aggregated result of one user turn.
type TurnObservation = session.TurnObservation

// TurnCanceledError reports that a turn's context was canceled.
type TurnCanceledError = session.TurnCanceledError

// TurnSessionClosedError reports that the session closed mid-turn.
type TurnSessionClosedError = session.TurnSessionClosedError

// ObserveOneUserTurn sends in and waits for the turn to finish, returning its
// aggregated observation. See session.ObserveOneUserTurn for the bool and
// error semantics.
func ObserveOneUserTurn(ctx context.Context, s *Session, in types.AgentInput) (*TurnObservation, bool, error) {
	return session.ObserveOneUserTurn(ctx, s, in)
}
