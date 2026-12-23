package image

import (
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
			// a negative ttl makes the images just saved old enough
			require.NoError(t, st.CleanupExcept(t.Context(), -time.Hour, []string{"user1/kept", "noUser", "user1/missing"}))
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
