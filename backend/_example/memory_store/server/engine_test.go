package server

import (
	"testing"

	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/engine/enginetest"
)

// TestRPC_Engine runs the shared engine test set over the wire: the calls of the remote engine reach the store
// through the handlers here and come back
func TestRPC_Engine(t *testing.T) {
	enginetest.Run(t, func(t *testing.T) engine.Interface { return &engine.RPC{Client: prepTestStore(t)} })
}
