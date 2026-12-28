package session

import (
	"context"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

type duckDBCheckpointOwner interface {
	SupportsDuckDBCheckpoint() bool
	HasDuckDBCheckpointReview(string) bool
	DuckDBCheckpoint(context.Context, protocol.Command) protocol.Response
}

func duckDBCheckpointAvailable(physical adapter.Session) bool {
	owner, ok := physical.(duckDBCheckpointOwner)
	return ok && owner.SupportsDuckDBCheckpoint()
}

func matchesDuckDBCheckpoint(engine string, review string, sessions []adapter.Session) bool {
	if engine != "duckdb" || len(sessions) != 1 || !duckDBCheckpointAvailable(sessions[0]) {
		return false
	}
	return sessions[0].(duckDBCheckpointOwner).HasDuckDBCheckpointReview(review)
}
