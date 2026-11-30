package claims

import internal "github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/internal/models"

// Re-export the internal types so other modules can use them safely.
type (
	Context = internal.Context
	Actor   = internal.Actor
	Run     = internal.Run
	Cnf     = internal.Cnf
)
