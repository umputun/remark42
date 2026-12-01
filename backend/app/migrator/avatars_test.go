package migrator

import (
	"image/color"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAvatars_SizeCapPerSource(t *testing.T) {
	image := append(testPNG(t, color.Black), make([]byte, 3<<20)...) // between the two caps

	f := newFakeDisqus(t)
	f.images["alice"] = image
	disqus, _, _ := testAvatars(t, f)
	assert.Len(t, disqus.fetch([]string{"alice"}), 1, "disqus takes avatars up to 10 MB")

	hosts := newPhotoHosts(t)
	hosts.serve("http://203.0.113.1/alice.png", image)
	commento, _, _ := testCommentoAvatars(t)
	assert.Empty(t, commento.fetch([]avatarJob{{userID: "commento_alice", url: "http://203.0.113.1/alice.png"}}),
		"commento takes photos up to 2 MB")
}
