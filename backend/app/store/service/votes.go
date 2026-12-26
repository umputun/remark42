package service

import (
	"fmt"
	"math"
	"net/netip"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// UnlimitedVotes doesn't restrict MaxVotes
const UnlimitedVotes = -1

// VoteReq is the request to make a vote
type VoteReq struct {
	Locator   store.Locator
	CommentID string
	UserID    string
	UserIP    string
	Val       bool
	// Visible, when set, decides whether the voter can see the comment; one it rejects, such as a comment
	// held for premoderation, is answered as a missing one, ErrCommentNotFound. It runs on the comment read
	// under the post's lock
	Visible func(store.Comment) bool
}

// Vote for comment by id and locator
func (s *DataStore) Vote(req VoteReq) (comment store.Comment, err error) {
	unlock := s.lockScope(req.Locator.URL) // lock URL scope, prevents race on voting
	defer unlock()

	comment, err = s.Engine.Get(engine.GetRequest{Locator: req.Locator, CommentID: req.CommentID})
	if err != nil {
		return store.Comment{}, fmt.Errorf("%w: %w", ErrCommentNotFound, err)
	}
	if req.Visible != nil && !req.Visible(comment) {
		return store.Comment{}, fmt.Errorf("%w: %s is hidden from the voter", ErrCommentNotFound, req.CommentID)
	}

	if comment.User.ID == req.UserID && req.UserID != "dev" {
		return comment, fmt.Errorf("user %s can not vote for his own comment %s", req.UserID, req.CommentID)
	}

	if comment.Votes == nil {
		comment.Votes = make(map[string]bool)
	}

	v, voted := comment.Votes[req.UserID]
	if voted && v == req.Val { // voted before and same vote (+/-) again. Change allowed, i.e. +, - or -, + is fine
		return comment, fmt.Errorf("user %s already voted for %s", req.UserID, req.CommentID)
	}

	secret, err := s.getSecret(comment.Locator.SiteID)
	if err != nil {
		return store.Comment{}, fmt.Errorf("can't get secret for site %s: %w", comment.Locator.SiteID, err)
	}
	userIPHash := store.HashValue(voterNetwork(req.UserIP), secret)
	// a user taking their own vote back adds no vote from the address
	if !voted && s.isSameIPVote(req, userIPHash, comment) {
		return comment, fmt.Errorf("the same ip already voted for %s", req.CommentID)
	}

	maxVotes := s.MaxVotes // 0 value allowed and treated as "no votes allowed"
	if s.MaxVotes < 0 {    // any negative value reset max votes to unlimited
		maxVotes = UnlimitedVotes
	}

	// the cap is on voters, so it stops a new one only: a voter who already voted can take the vote back, unless
	// voting is off
	if maxVotes >= 0 && (maxVotes == 0 || !voted) && len(comment.Votes) >= maxVotes {
		return comment, fmt.Errorf("maximum number of votes exceeded for comment %s", req.CommentID)
	}

	if s.PositiveScore && comment.Score <= 0 && !req.Val {
		return comment, fmt.Errorf("minimal score reached for comment %s", req.CommentID)
	}

	// drop ip hashes outside the same-ip window, they can't restrict a vote anymore; done with the
	// restriction off as well, so the hashes are not kept forever and turning it on later still works
	now := time.Now()
	for ipHash, ipVote := range comment.VotedIPs {
		if s.sameIPVoteExpired(ipVote, now) {
			delete(comment.VotedIPs, ipHash)
		}
	}

	if comment.VotedIPs == nil {
		comment.VotedIPs = map[string]store.VotedIPInfo{}
	}
	if voted {
		// reset vote if user changed to opposite. Effectively it is "forget about prev votes" to allow "+ - -" or "- + +" corrections
		delete(comment.Votes, req.UserID)
		forgetVoteAddress(comment.VotedIPs, req.UserID, userIPHash, v)
	} else {
		// add ip hash to voted ip map; the voter is named only where the same-ip check needs it, to free
		// the address of a vote its user takes back from another one
		rec := store.VotedIPInfo{Timestamp: now, Value: req.Val}
		if s.RestrictSameIPVotes.Enabled {
			rec.UserID = req.UserID
		}
		comment.VotedIPs[userIPHash] = rec
		comment.Votes[req.UserID] = req.Val
	}

	// update score
	if req.Val {
		comment.Score++
	} else {
		comment.Score--
	}

	comment.Vote = voteFor(comment.Votes, req.UserID)

	if e := s.AdminStore.OnEvent(comment.Locator.SiteID, admin.EvVote); e != nil {
		log.Printf("[WARN] failed to send vote event, %s", e)
	}

	comment.Controversy = s.controversy(s.upsAndDowns(comment))
	comment.Locator = req.Locator
	return comment, s.Engine.Update(comment)
}

// voteFor returns the user's vote, or zero if they have not voted
func voteFor(votes map[string]bool, userID string) int {
	up, voted := votes[userID]
	if !voted {
		return 0
	}
	if up {
		return 1
	}
	return -1
}

// voterNetwork is what a vote's address counts as for the same-ip check: an IPv4 address as it is, an IPv6 address
// as its /64 network. A /64 is the smallest network an IPv6 subscriber gets: every interface of it picks its own
// addresses, and temporary addresses change by themselves, so one visitor holds many addresses of it, and the rate
// limits count a /64 as one client too. A wider prefix would join subscribers: mobile networks give each device its
// own /64, and neighboring /64s can belong to different customers of one provider. A subscriber holding a /56 or a
// /48 can still vote once per /64 of it. An IPv4 address mapped into IPv6 counts as that IPv4 address, and a value
// that is not an IP address is used as it is
func voterNetwork(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// forgetVoteAddress drops the address record of the vote userID takes back, a vote of direction val. The address
// that vote came from is free again, and only that one: the record of another user's vote stays, whatever address
// the change comes from. A record that names no voter, stored with the same-ip restriction off or before records
// named their voter, is taken for the user's own when no record names the user, it is the one of the request's
// address ipHash and it holds a vote of that direction
func forgetVoteAddress(votedIPs map[string]store.VotedIPInfo, userID, ipHash string, val bool) {
	named := false
	for hash, rec := range votedIPs {
		if rec.UserID == userID {
			delete(votedIPs, hash)
			named = true
		}
	}
	if rec, ok := votedIPs[ipHash]; ok && !named && rec.UserID == "" && rec.Value == val {
		delete(votedIPs, ipHash)
	}
}

func (s *DataStore) isSameIPVote(req VoteReq, userIPHash string, comment store.Comment) bool {
	if req.UserIP == "" || !s.RestrictSameIPVotes.Enabled {
		return false
	}

	// a vote recorded for the address counts whatever its direction: an opposite vote of another user could be
	// changed afterwards, and the address would then stand behind two votes in the same direction
	if v, ipFound := comment.VotedIPs[userIPHash]; ipFound {
		return !s.sameIPVoteExpired(v, time.Now())
	}
	return false
}

// sameIPVoteExpired reports whether the vote recorded for an ip is outside the same-ip window at the given time.
// Zero duration means the window never ends.
func (s *DataStore) sameIPVoteExpired(v store.VotedIPInfo, now time.Time) bool {
	d := s.RestrictSameIPVotes.Duration
	return d != 0 && !v.Timestamp.Add(d).After(now)
}

// controversy calculates controversial index of votes
// source - https://github.com/reddit-archive/reddit/blob/master/r2/r2/lib/db/_sorts.pyx#L60
func (s *DataStore) controversy(ups, downs int) float64 {
	if downs <= 0 || ups <= 0 {
		return 0
	}

	magnitude := ups + downs
	balance := float64(downs) / float64(ups)
	if ups <= downs {
		balance = float64(ups) / float64(downs)
	}
	return math.Pow(float64(magnitude), balance)
}

func (s *DataStore) upsAndDowns(c store.Comment) (ups, downs int) {
	for _, v := range c.Votes {
		if v {
			ups++
			continue
		}
		downs++
	}
	return ups, downs
}
