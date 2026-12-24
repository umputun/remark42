package image

import (
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// what every Store does with an image from save to delete, for the file system and the bolt store alike; what is
// particular to each store stays in its own test file
func TestStore_SaveCommitLoadDelete(t *testing.T) {
	stores := map[string]func(t *testing.T) Store{
		"fs":   func(t *testing.T) Store { return prepareImageTest(t) },
		"bolt": func(t *testing.T) Store { return prepareBoltImageStorageTest(t) },
	}
	for name, newStore := range stores {
		// the 20-character ids of earlier versions work like new ones
		for _, id := range []string{"user1/dc0ctt0j3vck07oc07s0", "user1/" + guid()} {
			t.Run(name+"/"+id, func(t *testing.T) {
				svc := newStore(t)
				info, err := svc.Info()
				require.NoError(t, err)
				assert.True(t, info.FirstStagingImageTS.IsZero(), "nothing staged in an empty store")

				require.NoError(t, svc.Save(id, gopherPNGBytes()))
				info, err = svc.Info()
				require.NoError(t, err)
				assert.False(t, info.FirstStagingImageTS.IsZero(), "an image is staged")
				data, err := svc.Load(id)
				require.NoError(t, err, "staged")
				assert.Equal(t, gopherPNGBytes(), data)

				require.NoError(t, svc.Commit(id))
				data, err = svc.Load(id)
				require.NoError(t, err, "committed")
				assert.Equal(t, gopherPNGBytes(), data)
				assert.NoError(t, svc.Commit(id), "committed image committed again")
				assert.Error(t, svc.Commit("user1/missing_img"), "image neither staged nor committed")
				_, err = svc.Load("user1/missing_img")
				assert.Error(t, err, "image neither staged nor committed")

				require.NoError(t, svc.Delete(id))
				_, err = svc.Load(id)
				assert.Error(t, err, "deleted after commit")

				require.NoError(t, svc.Save(id, gopherPNGBytes()))
				require.NoError(t, svc.Delete(id))
				_, err = svc.Load(id)
				assert.Error(t, err, "deleted while staged")
			})
		}
	}
}

func TestStore_CleanupExcept(t *testing.T) {
	stores := map[string]func(t *testing.T) Store{
		"fs": func(t *testing.T) Store { return prepareImageTest(t) },
		"fs without partitions": func(t *testing.T) Store {
			st := prepareImageTest(t)
			st.Partitions = 0
			return st
		},
		"bolt": func(t *testing.T) Store { return prepareBoltImageStorageTest(t) },
	}
	for name, newStore := range stores {
		t.Run(name, func(t *testing.T) {
			svc := newStore(t)
			for _, id := range []string{"user1/kept", "noUser", "user1/old"} {
				require.NoError(t, svc.Save(id, gopherPNGBytes()))
			}
			st, ok := svc.(keepingStore)
			require.True(t, ok)
			// a time ahead makes the images just saved old enough
			require.NoError(t, st.CleanupExcept(t.Context(), time.Now().Add(time.Hour), func() []string {
				return []string{"user1/kept", "noUser", "user1/missing"}
			}))
			for _, id := range []string{"user1/kept", "noUser"} {
				_, err := svc.Load(id)
				require.NoError(t, err, id)
			}
			_, err := svc.Load("user1/old")
			require.Error(t, err)

			require.NoError(t, svc.Cleanup(t.Context(), -time.Hour))
			_, err = svc.Load("user1/kept")
			require.Error(t, err, "kept only while asked to")
		})
	}
}

// an image submitted while the cleanup waits for a stalled commit is kept, so keep is read after the wait
func TestStore_CleanupExceptReadsKeepAfterWait(t *testing.T) {
	fsStore, boltStore := prepareImageTest(t), prepareBoltImageStorageTest(t)
	tests := []struct {
		name string
		st   Store
		lock func() (unlock func())
	}{
		{"fs", fsStore, func() func() {
			fsStore.moveLock.Lock()
			return fsStore.moveLock.Unlock
		}},
		{"bolt", boltStore, func() func() {
			tx, err := boltStore.db.Begin(true)
			require.NoError(t, err)
			return func() { assert.NoError(t, tx.Rollback()) }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, tt.st.Save("user1/pic", gopherPNGBytes()))
			var submitted atomic.Bool
			keep := func() []string {
				if submitted.Load() {
					return []string{"user1/pic"}
				}
				return nil
			}

			unlock := tt.lock()
			cleaned := make(chan error, 1)
			go func() { cleaned <- tt.st.(keepingStore).CleanupExcept(t.Context(), time.Now().Add(time.Hour), keep) }()
			waiting := assert.Eventually(t, cleanupWaitsForLock, 10*time.Second, time.Millisecond, "cleanup doesn't wait for the lock")
			submitted.Store(true)
			unlock()
			require.NoError(t, <-cleaned)
			require.True(t, waiting)
			_, err := tt.st.Load("user1/pic")
			require.NoError(t, err)
		})
	}
}

// cleanupWaitsForLock reports whether a goroutine is blocked on a mutex inside CleanupExcept
func cleanupWaitsForLock() bool {
	buf := make([]byte, 1<<20)
	stacks := strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n")
	return slices.ContainsFunc(stacks, func(stack string) bool {
		return strings.Contains(stack, "[sync.Mutex.Lock") && strings.Contains(stack, "CleanupExcept(")
	})
}
