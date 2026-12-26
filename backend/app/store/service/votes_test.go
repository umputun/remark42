package service

import (
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
)

func TestService_Vote(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	t.Logf("%+v", res[0])
	assert.NoError(t, err)
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "no votes initially")

	// vote +1 as user1
	req := VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       true,
	}
	c, err := b.Vote(req)
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 1, c.Vote)
	assert.Equal(t, map[string]bool{"user1": true}, c.Votes, "user voted +")
	// check result as user1
	c, err = b.Get(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, store.User{ID: "user1"})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 1, c.Vote, "can see own vote result")
	assert.Nil(t, c.Votes)
	assert.Nil(t, c.VotedIPs)
	// check result as user2
	c, err = b.Get(store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, res[0].ID, store.User{ID: "user2"})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score)
	assert.Equal(t, 0, c.Vote, "can't see other user vote result")
	assert.Nil(t, c.Votes)
	assert.Nil(t, c.VotedIPs)

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user",
		UserIP:    "123",
		Val:       true,
	}
	c, err = b.Vote(req)
	assert.Error(t, err, "self-voting not allowed")

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       true,
	}
	_, err = b.Vote(req)
	assert.Error(t, err, "double-voting rejected")
	assert.True(t, strings.HasPrefix(err.Error(), "user user1 already voted"))

	// check in last as user1
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user1"})
	assert.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 1, res[0].Score)
	assert.Equal(t, 1, res[0].Vote)
	assert.Equal(t, 0.0, res[0].Controversy)

	// check in last as user2
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user2"})
	assert.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 1, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, 0.0, res[0].Controversy)

	req = VoteReq{
		Locator:   store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
		CommentID: res[0].ID,
		UserID:    "user1",
		UserIP:    "123",
		Val:       false,
	}
	_, err = b.Vote(req)
	assert.NoError(t, err, "vote reset")
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	assert.NoError(t, err)
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, 0, res[0].Vote)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "vote reset ok")
	assert.Equal(t, map[string]store.VotedIPInfo(nil), res[0].VotedIPs, "vote reset ok")
}

func TestService_VoteNegative(t *testing.T) {
	const secret = "secret 123"
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore(secret), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}

	c, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-1", UserID: "user2", Val: false})
	require.NoError(t, err)
	assert.Equal(t, -1, c.Score)
	assert.Equal(t, -1, c.Vote)
	assert.Equal(t, map[string]bool{"user2": false}, c.Votes)

	stored, err := eng.Get(getReq(locator, "id-1"))
	require.NoError(t, err)
	assert.Equal(t, -1, stored.Score)
	assert.Equal(t, -1, stored.Vote)
	assert.Equal(t, map[string]bool{"user2": false}, stored.Votes)
	ipVote, ok := stored.VotedIPs[store.HashValue("", secret)]
	require.True(t, ok)
	assert.Equal(t, "user2", ipVote.UserID)
	assert.False(t, ipVote.Value)

	// another vote changes the stored vote and the score, while user2 still sees their own vote
	c, err = b.Vote(VoteReq{Locator: locator, CommentID: "id-1", UserID: "user3", Val: true})
	require.NoError(t, err, "two missing addresses do not count as the same address")
	assert.Equal(t, 1, c.Vote)

	c, err = b.Get(locator, "id-1", store.User{ID: "user2"})
	require.NoError(t, err)
	assert.Zero(t, c.Score)
	assert.Equal(t, -1, c.Vote)
	assert.Nil(t, c.Votes)
	assert.Nil(t, c.VotedIPs)
}

func TestService_VoteLimit(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: 2}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.NoError(t, err)

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user3", Val: true})
	assert.NoError(t, err)

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: true})
	assert.Error(t, err, "vote limit reached")
	assert.True(t, strings.HasPrefix(err.Error(), "maximum number of votes exceeded for comment id-1"))

	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user4", Val: true})
	assert.NoError(t, err)

	// a voter at the cap takes the vote back, which frees a place for another one
	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	require.NoError(t, err, "a vote at the cap can be taken back")
	assert.Equal(t, 1, c.Score)
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: true})
	assert.NoError(t, err, "the freed place")
}

func TestService_VotesDisabled(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: 0}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.EqualError(t, err, "maximum number of votes exceeded for comment id-1")

	// a vote cast before voting was turned off can't be taken back either
	b.MaxVotes = -1
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	require.NoError(t, err)
	b.MaxVotes = 0
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.EqualError(t, err, "maximum number of votes exceeded for comment id-1", "taking a vote back")
}

func TestService_VoteAggressive(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)

	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 0, res[0].Score)
	assert.Equal(t, map[string]bool(nil), res[0].Votes, "no votes initially")

	// add a vote as user2
	_, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
		UserID: "user2", Val: true})
	require.NoError(t, err)

	// crazy vote +1 as user1
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() {
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: "user1", Val: true})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{ID: "user1"})
	require.NoError(t, err)

	t.Logf("%+v", res[0])
	require.Equal(t, 3, len(res))
	assert.Equal(t, 2, res[0].Score, "add single +1")
	assert.Equal(t, 1, res[0].Vote, "user1 voted +1")
	assert.Equal(t, 0, len(res[0].Votes), "votes hidden")
	assert.Equal(t, 0, len(res[0].VotedIPs), "vote ips hidden")

	// random +1/-1 result should be [0..2]
	for range 100 {
		wg.Go(func() {
			val := rand.Intn(2) > 0
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: "user1", Val: val})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	require.Equal(t, 3, len(res))
	t.Logf("%+v %d", res[0], res[0].Score)
	assert.True(t, res[0].Score >= 0 && res[0].Score <= 2, "unexpected score %d", res[0].Score)
}

func TestService_VoteConcurrent(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	comment := store.Comment{
		Text:    "text",
		User:    store.User{IP: "192.168.1.1", ID: "user", Name: "name"},
		Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"},
	}
	_, err := b.Create(comment)
	assert.NoError(t, err)
	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)

	// concurrent vote +1 as multiple users for the same comment
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			_, _ = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: res[0].ID,
				UserID: fmt.Sprintf("user1-%d", i), Val: true})
		})
	}
	wg.Wait()
	res, err = b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, 100, res[0].Score, "should have 100 score")
	assert.Equal(t, 0, len(res[0].Votes), "should hide votes")
	assert.Equal(t, 0, len(res[0].VotedIPs), "should hide vote ips")
	assert.Equal(t, 0.0, res[0].Controversy, "should have 0 controversy")
}

func TestService_VoteReleasesScopedLocks(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	require.NoError(t, err)
	assert.Empty(t, b.scopedLocks.locks, "lock of the voted post released")

	// concurrent votes for posts which don't exist, each with its own url
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			_, e := b.Vote(VoteReq{Locator: store.Locator{URL: fmt.Sprintf("https://radio-t.com/no-such-post-%d", i),
				SiteID: "radio-t"}, CommentID: "id-1", UserID: "user2", Val: true})
			assert.Error(t, e)
		})
	}
	wg.Wait()
	assert.Empty(t, b.scopedLocks.locks, "no locks kept for unknown posts")
}

func TestService_VotePositive(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
		MaxVotes: -1, PositiveScore: true} // allow positive voting only

	_, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.EqualError(t, err, "minimal score reached for comment id-1")

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user3", Val: true})
	assert.NoError(t, err, "minimal score doesn't affect positive vote")
	assert.Equal(t, 1, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: true})
	assert.NoError(t, err, "vote set to +2")
	assert.Equal(t, 2, c.Score)

	// check +, -, -
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: true})
	assert.NoError(t, err, "user5 +1, score 3")
	assert.Equal(t, 3, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: false})
	assert.NoError(t, err, "user5 -1, score reset to 2")
	assert.Equal(t, 2, c.Score)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user5", Val: false})
	assert.NoError(t, err, "user5 -1, score 1")
	assert.Equal(t, 1, c.Score)

	// allow negative voting
	b.PositiveScore = false
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user2", Val: false})
	assert.NoError(t, err, "minimal score ignored")
	assert.Equal(t, 0, c.Score)
	assert.Equal(t, 2.0, c.Controversy)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-1",
		UserID: "user4", Val: false})
	assert.NoError(t, err, "minimal score ignored")
	assert.Equal(t, -1, c.Score)
}

func TestService_VoteControversy(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, -1, c.Score, "should have -1 score")
	assert.InDelta(t, 0.00, c.Controversy, 0.01)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 0, c.Score, "should have 0 score")
	assert.InDelta(t, 2.00, c.Controversy, 0.01)

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user4", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score, "should have 1 score")
	assert.InDelta(t, 1.73, c.Controversy, 0.01)

	// check if stored
	res, err := b.Last("radio-t", 0, time.Time{}, store.User{})
	require.NoError(t, err)
	assert.Equal(t, 1, res[0].Score, "should have 1 score")
	assert.InDelta(t, 1.73, res[0].Controversy, 0.01)
}

func TestService_VoteSameIP(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true

	c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: true})
	assert.NoError(t, err)
	assert.Equal(t, 1, c.Score, "should have 1 score")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: true})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, 1, c.Score, "still have 1 score, rejected")

	// another user on the same address is refused in the opposite direction too
	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: false})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, 1, c.Score, "still have 1 score, opposite vote of another user rejected")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, 0, c.Score, "reset to 0 score, the user's own opposite vote allowed")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user2", UserIP: "123", Val: false})
	assert.NoError(t, err)
	assert.Equal(t, -1, c.Score, "set to -1 score, correction vote allowed")

	c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
		UserID: "user3", UserIP: "123", Val: true})
	assert.EqualError(t, err, "the same ip already voted for id-2")
	assert.Equal(t, -1, c.Score, "still have -1 score")
}

// an IPv6 visitor holds a whole /64 network, so its addresses count as one for the same-ip check
func TestService_VoteSameIPv6Network(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(user, ip string) (store.Comment, error) {
		return b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: ip, Val: true})
	}

	_, err := vote("user2", "2001:db8:1:2::1")
	require.NoError(t, err)
	for i, ip := range []string{"2001:db8:1:2::2", "2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:DB8:1:2:0:0:0:5"} {
		_, err = vote(fmt.Sprintf("user%d", i+3), ip)
		assert.EqualError(t, err, "the same ip already voted for id-2", ip)
	}
	c, err := vote("user6", "2001:db8:1:3::1")
	require.NoError(t, err, "the next /64 is another network")
	assert.Equal(t, 2, c.Score)

	// a zone is not part of the network
	_, err = vote("user7", "fe80::2")
	require.NoError(t, err)
	_, err = vote("user8", "fe80::1%eth0")
	assert.EqualError(t, err, "the same ip already voted for id-2")

	// an IPv4 address mapped into IPv6 is that IPv4 address, and IPv4 addresses count one by one
	_, err = vote("user9", "192.0.2.1")
	require.NoError(t, err)
	_, err = vote("user10", "::ffff:192.0.2.1")
	assert.EqualError(t, err, "the same ip already voted for id-2")
	c, err = vote("user11", "192.0.2.2")
	require.NoError(t, err)
	assert.Equal(t, 5, c.Score, "user2, user6, user7, user9 and user11")
}

func TestService_voterNetwork(t *testing.T) {
	for _, tc := range []struct{ ip, want string }{
		{"192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"2001:db8:1:2::", "2001:db8:1:2::/64"},
		{"fe80::1%eth0", "fe80::/64"},
		{"123", "123"},
		{"", ""},
	} {
		assert.Equal(t, tc.want, voterNetwork(tc.ip), tc.ip)
	}
}

// several users on one address must not add up: each used to vote against the standing vote and then change
// their vote, which freed the address for the next one
func TestService_VoteSameIPManyUsers(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	b.RestrictSameIPVotes.Enabled = true
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}

	c, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: "user2", UserIP: "123", Val: true})
	require.NoError(t, err)
	require.Equal(t, 1, c.Score)

	for _, user := range []string{"user3", "user4", "user5"} {
		for _, val := range []bool{false, true, true} {
			_, err = b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: "123", Val: val})
			assert.EqualError(t, err, "the same ip already voted for id-2", "%s, vote %v", user, val)
		}
	}

	c, err = b.Engine.Get(getReq(locator, "id-2"))
	require.NoError(t, err)
	assert.Equal(t, 1, c.Score, "single vote from the ip")
	assert.Equal(t, map[string]bool{"user2": true}, c.Votes)

	// a user on another address is not affected
	c, err = b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: "user6", UserIP: "456", Val: true})
	require.NoError(t, err)
	assert.Equal(t, 2, c.Score)
}

// the record of an address belongs to the vote it was written for: a user taking their vote back frees the address
// of that vote only, whatever address the change comes from
func TestService_VoteSameIPRecordBelongsToVoter(t *testing.T) {
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(b *DataStore, user, ip string, val bool) (store.Comment, error) {
		return b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: user, UserIP: ip, Val: val})
	}
	prep := func(t *testing.T) *DataStore {
		eng := prepStoreEngine(t)
		b := &DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
		b.RestrictSameIPVotes.Enabled = true
		return b
	}
	const sameIP = "the same ip already voted for id-2"

	t.Run("change from another address", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "456", true)
		require.NoError(t, err)
		_, err = vote(b, "user3", "123", true)
		require.NoError(t, err)

		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "user2 takes the vote back from the address user3 voted from")
		assert.Equal(t, 1, c.Score)

		_, err = vote(b, "user4", "123", true)
		assert.EqualError(t, err, sameIP, "the vote of user3 still stands for the address")
		_, err = vote(b, "user2", "123", false)
		assert.EqualError(t, err, sameIP, "user2 can't add a vote there either")

		c, err = vote(b, "user5", "456", true)
		require.NoError(t, err, "the address of the vote taken back is free")
		assert.Equal(t, 2, c.Score)
	})

	t.Run("correction through another address", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		_, err = vote(b, "user2", "456", false)
		require.NoError(t, err)
		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "the user's first address is free once the vote is taken back")
		assert.Equal(t, -1, c.Score)
	})

	t.Run("record stored without its voter", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		require.Len(t, c.VotedIPs, 1)
		for ipHash, rec := range c.VotedIPs { // as records were stored before they named the voter
			require.Equal(t, "user2", rec.UserID)
			rec.UserID = ""
			c.VotedIPs[ipHash] = rec
		}
		require.NoError(t, b.Engine.Update(c))

		_, err = vote(b, "user3", "123", false)
		assert.EqualError(t, err, sameIP)
		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "the user takes the vote back")
		assert.Equal(t, 0, c.Score)
		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "and votes the other way from the same address")
		assert.Equal(t, -1, c.Score)
	})

	// stripVoters stores the records the way they were stored before they named the voter
	stripVoters := func(t *testing.T, b *DataStore) {
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		for ipHash, rec := range c.VotedIPs {
			rec.UserID = ""
			c.VotedIPs[ipHash] = rec
		}
		require.NoError(t, b.Engine.Update(c))
	}

	t.Run("named record next to one stored without its voter", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		stripVoters(t, b)
		_, err = vote(b, "user3", "456", true)
		require.NoError(t, err)

		c, err := vote(b, "user3", "123", false)
		require.NoError(t, err, "user3 takes the vote back from the address of user2")
		assert.Equal(t, 1, c.Score)
		_, err = vote(b, "user4", "123", true)
		assert.EqualError(t, err, sameIP, "the vote of user2 still stands for its address")
		c, err = vote(b, "user5", "456", true)
		require.NoError(t, err, "the address of the vote taken back is free")
		assert.Equal(t, 2, c.Score)
	})

	t.Run("records without voters, change from the address of another vote", func(t *testing.T) {
		b := prep(t)
		_, err := vote(b, "user2", "456", true)
		require.NoError(t, err)
		_, err = vote(b, "user3", "123", false)
		require.NoError(t, err)
		stripVoters(t, b)

		c, err := vote(b, "user2", "123", false)
		require.NoError(t, err, "user2 takes the vote back from the address user3 voted down from")
		assert.Equal(t, -1, c.Score)
		_, err = vote(b, "user4", "123", false)
		assert.EqualError(t, err, sameIP, "the record there holds a vote the other way, it is not the one of user2")
	})

	t.Run("restriction off, the record names no voter", func(t *testing.T) {
		b := prep(t)
		b.RestrictSameIPVotes.Enabled = false
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		c, err := b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		require.Len(t, c.VotedIPs, 1, "the address is recorded as before")
		for _, rec := range c.VotedIPs {
			assert.Empty(t, rec.UserID, "no voter next to the address hash")
			assert.True(t, rec.Value)
			assert.False(t, rec.Timestamp.IsZero())
		}

		c, err = vote(b, "user2", "123", false)
		require.NoError(t, err, "the user takes the vote back")
		assert.Equal(t, 0, c.Score)
		c, err = b.Engine.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		assert.Empty(t, c.VotedIPs, "the record of the vote taken back is gone")
	})

	t.Run("vote cast with the restriction off, taken back from another address after it is on", func(t *testing.T) {
		b := prep(t)
		b.RestrictSameIPVotes.Enabled = false
		_, err := vote(b, "user2", "123", true)
		require.NoError(t, err)
		b.RestrictSameIPVotes.Enabled = true

		_, err = vote(b, "user3", "123", true)
		assert.EqualError(t, err, sameIP, "the earlier vote counts for its address")
		c, err := vote(b, "user2", "456", false)
		require.NoError(t, err, "user2 takes the vote back from another address")
		assert.Equal(t, 0, c.Score)
		_, err = vote(b, "user3", "123", true)
		assert.EqualError(t, err, sameIP, "a record naming no voter keeps its address until the window ends")
	})

	t.Run("window ended for the first vote", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := prep(t)
			b.RestrictSameIPVotes.Duration = 500 * time.Millisecond
			_, err := vote(b, "user2", "123", false)
			require.NoError(t, err)
			time.Sleep(501 * time.Millisecond)
			_, err = vote(b, "user3", "123", true)
			require.NoError(t, err, "a new window, the address may vote again")

			c, err := vote(b, "user2", "123", true)
			require.NoError(t, err, "user2 takes the old vote back")
			assert.Equal(t, 1, c.Score)
			_, err = vote(b, "user2", "123", true)
			assert.EqualError(t, err, sameIP, "the vote of user3 stands for the address in this window")
			_, err = vote(b, "user4", "123", true)
			assert.EqualError(t, err, sameIP)
		})
	})
}

func TestService_VoteSameIPWithDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eng := prepStoreEngine(t)
		b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"),
			MaxVotes: -1}
		b.RestrictSameIPVotes.Enabled = true
		b.RestrictSameIPVotes.Duration = 500 * time.Millisecond

		c, err := b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user2", UserIP: "123", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 1, c.Score, "should have 1 score")

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user3", UserIP: "123", Val: true})
		assert.EqualError(t, err, "the same ip already voted for id-2")
		assert.Equal(t, 1, c.Score, "still have 1 score")

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user4", UserIP: "12345", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 2, c.Score, "have 2 score")

		time.Sleep(501 * time.Millisecond)

		c, err = b.Vote(VoteReq{Locator: store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}, CommentID: "id-2",
			UserID: "user3", UserIP: "123", Val: true})
		assert.NoError(t, err)
		assert.Equal(t, 3, c.Score, "have 3 score")
	})
}

func TestService_VotePrunesExpiredIPs(t *testing.T) {
	const secret = "secret 123"
	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	vote := func(b *DataStore, userID, ip string) error {
		_, err := b.Vote(VoteReq{Locator: locator, CommentID: "id-2", UserID: userID, UserIP: ip, Val: true})
		return err
	}
	// the service hides VotedIPs from its callers, so the stored comment is read from the engine
	storedIPs := func(t *testing.T, eng engine.Interface) map[string]store.VotedIPInfo {
		c, err := eng.Get(getReq(locator, "id-2"))
		require.NoError(t, err)
		return c.VotedIPs
	}
	oldIP, freshIP, lastIP := store.HashValue("10.0.0.1", secret), store.HashValue("10.0.0.2", secret), store.HashValue("10.0.0.3", secret)

	tbl := []struct {
		name     string
		enabled  bool
		duration time.Duration
		pruned   bool
	}{
		{name: "restriction off", enabled: false, duration: 5 * time.Minute, pruned: true},
		{name: "restriction on", enabled: true, duration: 5 * time.Minute, pruned: true},
		{name: "restriction off, unlimited window", enabled: false, duration: 0, pruned: false},
		{name: "restriction on, unlimited window", enabled: true, duration: 0, pruned: false},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				eng := prepStoreEngine(t)
				b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore(secret), MaxVotes: -1}
				b.RestrictSameIPVotes.Enabled = tt.enabled
				b.RestrictSameIPVotes.Duration = tt.duration

				require.NoError(t, vote(&b, "user2", "10.0.0.1"))
				time.Sleep(3 * time.Minute)
				require.NoError(t, vote(&b, "user3", "10.0.0.2"))
				assert.Len(t, storedIPs(t, eng), 2, "both votes are inside the window, nothing to drop")

				time.Sleep(3 * time.Minute) // the first vote is 6 minutes old now, the second one 3 minutes
				require.NoError(t, vote(&b, "user4", "10.0.0.3"))

				ips := storedIPs(t, eng)
				assert.Contains(t, ips, freshIP, "ip of a vote inside the window stays")
				assert.Contains(t, ips, lastIP, "ip of the vote just made is recorded")
				if tt.pruned {
					assert.NotContains(t, ips, oldIP, "ip of a vote older than the window is dropped by the next vote")
				} else {
					assert.Contains(t, ips, oldIP, "zero duration never expires, so nothing is dropped")
				}

				// the same-ip limit keeps working on what is left
				err := vote(&b, "user5", "10.0.0.2")
				if tt.enabled {
					assert.EqualError(t, err, "the same ip already voted for id-2", "ip inside the window is still limited")
				} else {
					assert.NoError(t, err, "no limit with the restriction off")
				}
				err = vote(&b, "user6", "10.0.0.1")
				if tt.enabled && !tt.pruned {
					assert.EqualError(t, err, "the same ip already voted for id-2", "unlimited window still limits the old ip")
				} else {
					assert.NoError(t, err, "ip outside the window can vote again")
				}
			})
		})
	}
}

func TestService_Controversy(t *testing.T) {
	tbl := []struct {
		ups, downs int
		res        float64
	}{
		{0, 0, 0},
		{10, 5, 3.87},
		{20, 5, 2.24},
		{20, 50, 5.47},
		{20, 0, 0},
		{1100, 500, 28.60},
		{1100, 12100, 2.37},
		{100, 100, 200},
		{101, 101, 202},
	}

	b := DataStore{}
	for i, tt := range tbl {
		t.Run(fmt.Sprintf("check-%d-%d:%d", i, tt.ups, tt.downs), func(t *testing.T) {
			assert.InDelta(t, tt.res, b.controversy(tt.ups, tt.downs), 0.01)
		})
	}
}

func TestService_VoteHiddenComment(t *testing.T) {
	eng := prepStoreEngine(t)
	b := DataStore{Engine: eng, AdminStore: admin.NewStaticKeyStore("secret 123"), MaxVotes: -1}
	defer b.Close()

	locator := store.Locator{URL: "https://radio-t.com", SiteID: "radio-t"}
	id, err := b.Create(store.Comment{Text: "held", Locator: locator, PendingApproval: true,
		User: store.User{ID: "author", Name: "author"}})
	require.NoError(t, err)

	hidden := func(c store.Comment) bool { return !c.PendingApproval }
	_, err = b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", UserIP: "1", Val: true, Visible: hidden})
	require.ErrorIs(t, err, ErrCommentNotFound)
	c, err := b.Engine.Get(getReq(locator, id))
	require.NoError(t, err)
	assert.Equal(t, 0, c.Score, "the refused vote is not stored")

	visible := func(store.Comment) bool { return true }
	c, err = b.Vote(VoteReq{Locator: locator, CommentID: id, UserID: "voter", UserIP: "1", Val: true, Visible: visible})
	require.NoError(t, err)
	assert.Equal(t, 1, c.Score)
}
