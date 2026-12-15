package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-pkgz/lgr"
	ntf "github.com/go-pkgz/notify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
)

func TestService_NoDestinations(t *testing.T) {
	s := NewService(nil, 0)
	assert.Equal(t, defaultQueueSize, cap(s.queue))
	assert.NotNil(t, s)
	s.Submit(Request{Comment: store.Comment{ID: "123"}})
	s.Submit(Request{Comment: store.Comment{ID: "123"}})
	s.Submit(Request{Comment: store.Comment{ID: "123"}})
	s.Close()
	// second call should not result in panic
	s.Close()
}

func TestService_WithDestinations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d1, d2 := &MockDest{id: 1}, &MockDest{id: 2}
		s := NewService(nil, 1, d1, d2)
		assert.NotNil(t, s)

		s.Submit(Request{Comment: store.Comment{ID: "100"}})
		synctest.Wait()
		s.Submit(Request{Comment: store.Comment{ID: "101"}})
		synctest.Wait()
		s.Submit(Request{Comment: store.Comment{ID: "102"}})
		synctest.Wait()
		s.Close()

		require.Equal(t, 3, len(d1.Get()), "got all comments to d1")
		require.Equal(t, 3, len(d2.Get()), "got all comments to d2")

		assert.Equal(t, "100", d1.Get()[0].Comment.ID)
		assert.Equal(t, "101", d1.Get()[1].Comment.ID)
		assert.Equal(t, "102", d1.Get()[2].Comment.ID)
	})
}

func TestService_WithDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// gated destinations pin the consumer on the first item so the size-1 queue
		// fills deterministically and the overflow is dropped regardless of scheduling
		gate := make(chan struct{})
		d1, d2 := &MockDest{id: 1, block: gate}, &MockDest{id: 2, block: gate}
		s := NewService(nil, 1, d1, d2)
		assert.NotNil(t, s)

		s.Submit(Request{Comment: store.Comment{ID: "100"}}) // consumed, consumer blocks in Send on the gate
		synctest.Wait()
		s.Submit(Request{Comment: store.Comment{ID: "101"}}) // fills the size-1 queue
		s.Submit(Request{Comment: store.Comment{ID: "102"}}) // queue full, dropped
		synctest.Wait()

		close(gate) // release the consumer: it finishes 100 then processes 101
		synctest.Wait()
		s.Close()

		s.Submit(Request{Comment: store.Comment{ID: "111"}}) // safe to send after close

		require.Len(t, d1.Get(), 2, "one comment of three dropped from d1, got: %v", d1.Get())
		require.Len(t, d2.Get(), 2, "one comment of three dropped from d2, got: %v", d2.Get())
		assert.Equal(t, "100", d1.Get()[0].Comment.ID)
		assert.Equal(t, "101", d1.Get()[1].Comment.ID)
	})
}

func TestService_SubmitVerificationWithDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// gated destinations pin the consumer on the first item so the size-1 queue
		// fills deterministically and the overflow is dropped regardless of scheduling
		gate := make(chan struct{})
		d1, d2 := &MockDest{id: 1, block: gate}, &MockDest{id: 2, block: gate}
		s := NewService(nil, 1, d1, d2)
		assert.NotNil(t, s)

		s.SubmitVerification(VerificationRequest{
			SiteID: "remark",
			User:   "testUser",
			Email:  "test@example.org",
			Token:  "testToken",
		}) // consumed, consumer blocks in SendVerification on the gate
		synctest.Wait()
		s.SubmitVerification(VerificationRequest{User: "second"})  // fills the size-1 queue
		s.SubmitVerification(VerificationRequest{User: "dropped"}) // queue full, dropped
		synctest.Wait()

		close(gate) // release the consumer: it finishes testUser then processes second
		synctest.Wait()
		s.Close()

		s.SubmitVerification(VerificationRequest{}) // safe to send after close

		require.Len(t, d2.GetVerify(), 2, "one request of three dropped from d2, got: %v", d2.GetVerify())

		verifyDest := d1.GetVerify()
		require.Len(t, verifyDest, 2, "one request of three dropped from d1, got: %v", verifyDest)
		assert.Equal(t, "remark", verifyDest[0].SiteID)
		assert.Equal(t, "testUser", verifyDest[0].User)
		assert.Equal(t, "test@example.org", verifyDest[0].Email)
		assert.Equal(t, "testToken", verifyDest[0].Token)
		assert.Equal(t, "second", verifyDest[1].User)
	})
}

func TestService_WithParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dest := &MockDest{id: 1}
		dataStore := &mockStore{data: map[string]store.Comment{}}

		dataStore.data["p1"] = store.Comment{ID: "p1"}
		dataStore.data["p2"] = store.Comment{ID: "p2"}

		s := NewService(dataStore, 1, dest)
		assert.NotNil(t, s)

		s.Submit(Request{Comment: store.Comment{ID: "c1", ParentID: "p1"}})
		synctest.Wait()
		s.Submit(Request{Comment: store.Comment{ID: "c11", ParentID: "p11"}})
		synctest.Wait()
		s.Close()

		destRes := dest.Get()
		require.Equal(t, 2, len(destRes), "two comment notified")
		assert.Equal(t, "p1", destRes[0].Comment.ParentID)
		assert.Equal(t, "p1", destRes[0].parent.ID)
		assert.Equal(t, "p11", destRes[1].Comment.ParentID)
		assert.Equal(t, "", destRes[1].parent.ID)
	})
}

func TestService_EmailRetrieval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dest := &MockDest{id: 1}
		dataStore := &mockStore{data: map[string]store.Comment{}, userDetails: map[string]string{}}

		dataStore.data["p1"] = store.Comment{ID: "p1", User: store.User{ID: "u1"}}
		dataStore.data["p2"] = store.Comment{ID: "p2", ParentID: "p1", User: store.User{ID: "u1"}}
		dataStore.data["p3"] = store.Comment{ID: "p3", ParentID: "p1", User: store.User{ID: "u2"}}
		dataStore.data["p4"] = store.Comment{ID: "p4", ParentID: "p3", User: store.User{ID: "u1"}}
		dataStore.userDetails["u1"] = "u1@example.com"

		s := NewService(dataStore, 1, dest)
		assert.NotNil(t, s)

		// one comment, one notification
		s.Submit(Request{Comment: dataStore.data["p1"]})
		synctest.Wait()

		destRes := dest.Get()
		require.Equal(t, 1, len(destRes), "one comment notified")
		assert.Equal(t, "p1", destRes[0].Comment.ID)
		assert.Empty(t, destRes[0].parent)
		assert.Empty(t, destRes[0].Emails)

		// reply to the first comment, same comment as one in original comment
		s.Submit(Request{Comment: dataStore.data["p2"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 2, len(destRes), "two comment notified")
		assert.Equal(t, "p2", destRes[1].Comment.ID)
		assert.Equal(t, "p1", destRes[1].parent.ID)
		assert.Equal(t, "u1", destRes[1].parent.User.ID)
		assert.Empty(t, destRes[1].Emails, "u1 is not notified they are the one who left the comment")

		// another reply to the first comment, another user
		s.Submit(Request{Comment: dataStore.data["p3"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 3, len(destRes), "three comment notified")
		assert.Equal(t, "p3", destRes[2].Comment.ID)
		assert.Equal(t, "p1", destRes[2].parent.ID)
		assert.Equal(t, "u1", destRes[2].parent.User.ID)
		assert.ElementsMatch(t, []string{"u1@example.com"}, destRes[2].Emails)

		// reply to the last comment by another user, should trigger email retrieval error
		s.Submit(Request{Comment: dataStore.data["p4"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 4, len(destRes), "four comment notified")
		assert.Equal(t, "p4", destRes[3].Comment.ID)
		assert.Equal(t, "p3", destRes[3].parent.ID)
		assert.Equal(t, "u2", destRes[3].parent.User.ID)
		assert.Empty(t, destRes[3].Emails, "no email can be retrieved for u2")

		s.Close()
	})
}

func TestService_Recursive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dest := &MockDest{id: 1}
		dataStore := &mockStore{data: map[string]store.Comment{}, userDetails: map[string]string{}}

		dataStore.data["p1"] = store.Comment{ID: "p1", User: store.User{ID: "u1"}}
		dataStore.data["p2"] = store.Comment{ID: "p2", ParentID: "p1", User: store.User{ID: "u2"}}
		dataStore.data["p3"] = store.Comment{ID: "p3", ParentID: "p2", User: store.User{ID: "u3"}}
		dataStore.data["p4"] = store.Comment{ID: "p4", ParentID: "p3", User: store.User{ID: "u1"}}
		dataStore.data["p5"] = store.Comment{ID: "p5", ParentID: "p4", User: store.User{ID: "u4"}}
		dataStore.userDetails["u1"] = "u1@example.com"
		// second comment goes without email address for notification
		dataStore.userDetails["u3"] = "u3@example.com"

		s := NewService(dataStore, 1, dest)
		assert.NotNil(t, s)

		// one comment from u1 with email set
		s.Submit(Request{Comment: dataStore.data["p1"]})
		synctest.Wait()

		destRes := dest.Get()
		require.Equal(t, 1, len(destRes), "one comment notified")
		assert.Equal(t, "p1", destRes[0].Comment.ID)
		assert.Empty(t, destRes[0].parent)
		assert.Empty(t, destRes[0].Emails)

		// reply to the first comment from u2 without email set
		s.Submit(Request{Comment: dataStore.data["p2"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 2, len(destRes), "two comment notified")
		assert.Equal(t, "p2", destRes[1].Comment.ID)
		assert.Equal(t, "p1", destRes[1].parent.ID)
		assert.Equal(t, "u1", destRes[1].parent.User.ID)
		assert.ElementsMatch(t, []string{"u1@example.com"}, destRes[1].Emails)

		// reply to the second comment from u3 with email set
		s.Submit(Request{Comment: dataStore.data["p3"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 3, len(destRes), "three comment notified")
		assert.Equal(t, "p3", destRes[2].Comment.ID)
		assert.Equal(t, "p2", destRes[2].parent.ID)
		assert.Equal(t, "u2", destRes[2].parent.User.ID)
		assert.ElementsMatch(t, []string{"u1@example.com"}, destRes[2].Emails)

		// reply to the third comment from u1 (author of the first comment), only u3 should be notified
		s.Submit(Request{Comment: dataStore.data["p4"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 4, len(destRes), "four comment notified once each")
		assert.Equal(t, "p4", destRes[3].Comment.ID)
		assert.Equal(t, "p3", destRes[3].parent.ID)
		assert.Equal(t, "u3", destRes[3].parent.User.ID)
		assert.ElementsMatch(t, []string{"u3@example.com"}, destRes[3].Emails, "u1 is not notified they are the one who left the comment")

		// reply to the fourth comment from u4, u1 and u3 should be notified once as a result
		s.Submit(Request{Comment: dataStore.data["p5"]})
		synctest.Wait()

		destRes = dest.Get()
		require.Equal(t, 5, len(destRes), "four comment notified once each")
		assert.Equal(t, "p5", destRes[4].Comment.ID)
		assert.Equal(t, "p4", destRes[4].parent.ID)
		assert.Equal(t, "u1", destRes[4].parent.User.ID)
		assert.ElementsMatch(t, []string{"u1@example.com", "u3@example.com"}, destRes[4].Emails, "u3 and u1 notified once")

		s.Close()
	})
}

func TestService_Nop(t *testing.T) {
	s := NopService
	s.Submit(Request{Comment: store.Comment{}})
	s.Close()
	assert.Equal(t, uint32(1), s.closed.Load())
}

func TestService_ReplyToDeletedParent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		locator := store.Locator{SiteID: "site", URL: "https://example.org/"}
		parent := store.Comment{ID: "p1", Text: "<p>the parent text</p>", Locator: locator, User: store.User{ID: "u1", Name: "to"},
			PendingApproval: true}
		parent.SetDeleted(store.SoftDelete)
		reply := store.Comment{ID: "r1", ParentID: "p1", Text: "<p>the reply text</p>", Locator: locator,
			User: store.User{ID: "u2", Name: "from"}}
		d := &MockDest{}
		s := NewService(&mockStore{data: map[string]store.Comment{"p1": parent}, userDetails: map[string]string{}}, 1, d)

		s.Submit(Request{Comment: reply})
		synctest.Wait()
		s.Close()

		require.Len(t, d.Get(), 1)
		r := d.Get()[0]
		require.Equal(t, "p1", r.parent.ID, "the request carries the parent")
		assert.True(t, r.parent.PendingApproval, "the deleted parent keeps its hold")
		assert.NotContains(t, (&Telegram{}).buildMessage(r), pendingApprovalText, "the parent is not quoted as held")
		email, err := NewEmail(EmailParams{From: "from@example.org"}, ntf.SMTPParams{})
		require.NoError(t, err)
		email.TokenGenFn = TokenGenFn
		r.Emails = []string{"to@example.org"}
		msg, err := email.buildMessageFromRequest(r, r.Emails[0], false)
		require.NoError(t, err)
		assert.NotContains(t, msg.body, pendingApprovalText, "the email does not quote the parent as held")
	})
}

type mockStore struct {
	data        map[string]store.Comment
	userDetails map[string]string
}

func (m mockStore) getUserDetail(userID string) (string, error) {
	detail, ok := m.userDetails[userID]
	if !ok {
		return "", fmt.Errorf("no such user")
	}
	return detail, nil
}

func (m mockStore) Get(_ store.Locator, id string, _ store.User) (store.Comment, error) {
	res, ok := m.data[id]
	if !ok {
		return store.Comment{}, fmt.Errorf("no such id")
	}
	return res, nil
}

func (m mockStore) GetUserEmail(_, userID string) (string, error) {
	return m.getUserDetail(userID)
}

func (m mockStore) GetUserTelegram(_, userID string) (string, error) {
	return m.getUserDetail(userID)
}

// regression: the notifier logged the commenter's email address when a verification was dropped or a send failed
func TestService_LogHidesAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		lgr.Setup(lgr.Out(logs), lgr.Err(io.Discard))
		t.Cleanup(func() { lgr.Setup() })

		s := NewService(nil, 1, failingDest{})
		s.SubmitVerification(VerificationRequest{User: "reader", Email: "reader@example.org"})
		synctest.Wait()
		s.Close()
		assert.Contains(t, logs.String(), "failed to send to failing, 550 <********>: recipient rejected")

		gate := make(chan struct{})
		s = NewService(nil, 1, &MockDest{id: 1, block: gate})
		s.SubmitVerification(VerificationRequest{User: "first", Email: "first@example.org"}) // consumed, blocks on the gate
		synctest.Wait()
		s.SubmitVerification(VerificationRequest{User: "second", Email: "second@example.org"})   // fills the size-1 queue
		s.SubmitVerification(VerificationRequest{User: "dropped", Email: "dropped@example.org"}) // queue full, dropped
		close(gate)
		synctest.Wait()
		s.Close()
		assert.Contains(t, logs.String(), "can't send verification to queue for dropped")

		assert.NotContains(t, logs.String(), "@example.org")
	})
}

// failingDest fails every send with an error naming the recipient, as an smtp server's reply often does
type failingDest struct{}

func (failingDest) Send(context.Context, Request) error {
	return errors.New("550 <reader@example.org>: recipient rejected")
}

func (failingDest) SendVerification(context.Context, VerificationRequest) error {
	return errors.New("550 <reader@example.org>: recipient rejected")
}

func (failingDest) String() string { return "failing" }

// lockedBuffer is a log destination safe for the destinations writing to it concurrently
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// a comment held for premoderation is announced to admins only: the targets of the users are not even read
func TestService_AudienceAdminsSkipsUserTargets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dest := &MockDest{id: 1}
		dataStore := &mockStore{data: map[string]store.Comment{}, userDetails: map[string]string{}}
		dataStore.data["p1"] = store.Comment{ID: "p1", User: store.User{ID: "u1"}}
		dataStore.userDetails["u1"] = "u1@example.com"

		s := NewService(dataStore, 1, dest)
		s.Submit(Request{Comment: store.Comment{ID: "c1", ParentID: "p1", User: store.User{ID: "u2"}},
			Audience: AudienceAdmins})
		synctest.Wait()
		s.Close()

		require.Len(t, dest.Get(), 1)
		assert.Equal(t, "p1", dest.Get()[0].parent.ID, "the parent is read for the message")
		assert.Empty(t, dest.Get()[0].Emails, "no user target is collected for an admin-only request")
		assert.Empty(t, dest.Get()[0].Telegrams)
	})
}

func TestService_SubmitAllSkipsHeldSince(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		locator := store.Locator{SiteID: "site", URL: "https://example.org/"}
		released := store.Comment{ID: "c1", Text: "released", Locator: locator, User: store.User{ID: "u1"}}
		heldAgain := store.Comment{ID: "c2", Text: "held again", Locator: locator, User: store.User{ID: "u1"}}
		deleted := store.Comment{ID: "c3", Text: "deleted", Locator: locator, User: store.User{ID: "u1"}}
		gone := store.Comment{ID: "c4", Text: "gone", Locator: locator, User: store.User{ID: "u1"}}
		stored := map[string]store.Comment{"c1": released, "c2": heldAgain, "c3": deleted}
		h := stored["c2"]
		h.PendingApproval = true
		stored["c2"] = h
		dl := stored["c3"]
		dl.Deleted = true
		stored["c3"] = dl
		d := &MockDest{}
		s := NewService(&mockStore{data: stored, userDetails: map[string]string{}}, 1, d)

		s.SubmitAll([]Request{{Comment: released, Audience: AudienceUsers}, {Comment: heldAgain, Audience: AudienceUsers},
			{Comment: deleted, Audience: AudienceUsers}, {Comment: gone, Audience: AudienceUsers},
			{Comment: heldAgain, Audience: AudienceAdmins}})
		synctest.Wait()
		s.Close()

		got := d.Get()
		require.Len(t, got, 2)
		assert.Equal(t, "c1", got[0].Comment.ID)
		assert.Equal(t, AudienceAdmins, got[1].Audience, "only the release announcements are checked again")
	})
}

// countingStore is a mockStore that counts the reads of user details
type countingStore struct {
	mockStore
	emails, telegrams atomic.Int32
}

func (m *countingStore) GetUserEmail(siteID, userID string) (string, error) {
	m.emails.Add(1)
	return m.mockStore.GetUserEmail(siteID, userID)
}

func (m *countingStore) GetUserTelegram(siteID, userID string) (string, error) {
	m.telegrams.Add(1)
	return m.mockStore.GetUserTelegram(siteID, userID)
}

// TestService_ReadsEachAuthorOnce replies under a thread where one author wrote two of the comments above: each
// author's email and Telegram are read once, and both lists still name every author above but the replier
func TestService_ReadsEachAuthorOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dest := &MockDest{id: 1}
		ds := &countingStore{mockStore: mockStore{data: map[string]store.Comment{}, userDetails: map[string]string{}}}
		ds.data["p1"] = store.Comment{ID: "p1", User: store.User{ID: "u1"}}
		ds.data["p2"] = store.Comment{ID: "p2", ParentID: "p1", User: store.User{ID: "u2"}}
		ds.data["p3"] = store.Comment{ID: "p3", ParentID: "p2", User: store.User{ID: "u1"}}
		ds.userDetails["u1"], ds.userDetails["u2"] = "u1@example.com", "u2@example.com"

		s := NewService(ds, 1, dest)
		s.Submit(Request{Comment: store.Comment{ID: "r", ParentID: "p3", User: store.User{ID: "u3"}}})
		synctest.Wait()
		s.Close()

		require.Len(t, dest.Get(), 1)
		got := dest.Get()[0]
		assert.Equal(t, []string{"u1@example.com", "u2@example.com"}, got.Emails)
		assert.Equal(t, []string{"u1@example.com", "u2@example.com"}, got.Telegrams)
		assert.Equal(t, int32(2), ds.emails.Load(), "one email read per author")
		assert.Equal(t, int32(2), ds.telegrams.Load(), "one Telegram read per author")
	})
}

// stalledDest never finishes a delivery by itself, as an smtp server that accepted the connection and went quiet
type stalledDest struct{ noVerification }

func (stalledDest) Send(ctx context.Context, _ Request) error {
	<-ctx.Done()
	return ctx.Err()
}

func (stalledDest) String() string { return "stalled" }

// a destination that doesn't answer holds a delivery for deliveryTimeout only, so the notifications behind it
// still reach the destinations that work
func TestService_StalledDestinationReleasedByDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		healthy := &MockDest{id: 1}
		s := NewService(nil, 10, stalledDest{}, healthy)
		s.Submit(Request{Comment: store.Comment{ID: "1"}})
		s.Submit(Request{Comment: store.Comment{ID: "2"}})

		time.Sleep(deliveryTimeout - time.Second)
		synctest.Wait()
		assert.Len(t, healthy.Get(), 1, "the second waits for the stalled delivery of the first")

		time.Sleep(2 * time.Second)
		synctest.Wait()
		assert.Len(t, healthy.Get(), 2, "the deadline released the first delivery")
		s.Close()
	})
}
