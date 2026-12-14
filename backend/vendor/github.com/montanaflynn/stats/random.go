package stats

import (
	"math/rand"
	"sync"
	"time"
)

// rng is the package's own random source, seeded once. Reseeding the global
// math/rand source on every call would discard a seed the caller set and
// return identical samples for calls made in the same nanosecond. rngMu
// guards it because a *rand.Rand is not safe for concurrent use.
var (
	rngMu sync.Mutex
	rng   = rand.New(rand.NewSource(time.Now().UnixNano()))
)
