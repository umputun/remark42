// Package notify provides notification functionality.
package notify

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
)

// Service delivers notifications to multiple destinations
type Service struct {
	dataService       Store
	destinations      []Destination
	queue             chan Request
	verificationQueue chan VerificationRequest

	closed       atomic.Uint32 // non-zero means closed. uses uint instead of bool for atomic
	queueMu      sync.RWMutex  // held for reading while sending to the queues, for writing while closing them
	backlogMu    sync.Mutex
	backlog      []Request     // requests of SubmitAll, delivered in turn with the queue and never dropped for a full one
	backlogReady chan struct{} // holds a signal while the backlog has requests
	done         chan struct{} // closed when the delivery goroutine exits
	closeTimeout time.Duration // how long Close waits for queued notifications before aborting them
	ctx          context.Context
	cancel       context.CancelFunc
}

// Destination defines interface for a given destination service, like telegram, email and so on
type Destination interface {
	fmt.Stringer
	Send(context.Context, Request) error
	SendVerification(context.Context, VerificationRequest) error
}

// noVerification is embedded by destinations which send no verification messages
type noVerification struct{}

// SendVerification does nothing
func (noVerification) SendVerification(context.Context, VerificationRequest) error { return nil }

// Store defines the minimal interface accessing stored comments used by notifier
type Store interface {
	Get(locator store.Locator, id string, user store.User) (store.Comment, error)
	GetUserEmail(siteID, userID string) (string, error)
	GetUserTelegram(siteID, userID string) (string, error)
}

// used for email and telegram retrieval from user details
type getUserDetail func(string, string) (string, error)

// Audience selects who a Request is delivered to. Its zero value is AudienceAll.
type Audience int

const (
	// AudienceAll delivers to admins and users, the default
	AudienceAll Audience = iota
	// AudienceAdmins delivers to admins only, as for a comment held for premoderation
	AudienceAdmins
	// AudienceUsers delivers to users only, as for a comment released from premoderation
	AudienceUsers
)

// includesAdmins reports whether the audience takes admin destinations
func (a Audience) includesAdmins() bool { return a == AudienceAll || a == AudienceAdmins }

// includesUsers reports whether the audience takes user destinations
func (a Audience) includesUsers() bool { return a == AudienceAll || a == AudienceUsers }

// Request notification for a Comment
type Request struct {
	Comment   store.Comment
	Audience  Audience // who receives it, AudienceAll unless set
	parent    store.Comment
	Emails    []string
	Telegrams []string

	emailUsers map[string]string // ID of the user each of Emails belongs to, set by Service.Submit
}

// isEdit reports whether the request announces an edit of a comment to the admins: a comment is announced with an
// edit mark only when an edit of it is announced, as a new comment carries none
func (r Request) isEdit() bool { return r.Comment.Edit != nil && r.Audience.includesAdmins() }

// VerificationRequest notification for user
type VerificationRequest struct {
	SiteID string
	User   string
	Email  string // if set, send email only
	Token  string
}

const defaultQueueSize = 100

// defaultCloseTimeout bounds how long Close waits for queued notifications to be delivered
const defaultCloseTimeout = 10 * time.Second

// closeGrace bounds how long Close waits for destinations to stop after aborting them
const closeGrace = time.Second
const uiNav = "#remark42__comment-"

// pendingApprovalText stands in for the text of a comment held for premoderation. A notification about such
// a comment announces it without showing it, as the text is not visible on the site yet.
const pendingApprovalText = "comment is pending approval"

// withoutHeldText returns the request with pendingApprovalText in place of what the author of a comment held for
// premoderation wrote, for the comment and for its parent. Everything but the mail to admins is made from it.
// A deleted parent stays held and has no text left to hide
func (r Request) withoutHeldText() Request {
	for _, c := range []*store.Comment{&r.Comment, &r.parent} {
		if c.PendingApproval && !c.Deleted {
			c.HideText()
			c.Text, c.Orig = pendingApprovalText, pendingApprovalText
		}
	}
	return r
}

// NewService makes notification service routing comments to all destinations.
func NewService(dataService Store, size int, destinations ...Destination) *Service {
	if size <= 0 {
		size = defaultQueueSize
	}
	ctx, cancel := context.WithCancel(context.Background())
	res := Service{
		dataService:       dataService,
		queue:             make(chan Request, size),
		verificationQueue: make(chan VerificationRequest, size),
		destinations:      destinations,
		done:              make(chan struct{}),
		backlogReady:      make(chan struct{}, 1),
		closeTimeout:      defaultCloseTimeout,
		ctx:               ctx,
		cancel:            cancel,
	}
	if len(destinations) > 0 {
		go res.do()
	} else {
		close(res.done)
	}
	log.Printf("[INFO] create notifier service, queue size=%d, destinations=%d", size, len(destinations))
	return &res
}

// Submit Request to internal channel if not busy, drop if can't send
func (s *Service) Submit(req Request) {
	s.submit(req)
}

// SubmitAll submits the requests in order without dropping any for a full queue, as for the comments one approval
// releases, which can be more than the queue holds. It returns at once: the requests are prepared in a goroutine of
// their own and kept in a backlog, which is delivered in turn with the queue, so the backlog takes no room of the
// queue from the other notifications. The requests not delivered yet when the service closes are dropped
func (s *Service) SubmitAll(reqs []Request) {
	if len(s.destinations) == 0 || s.closed.Load() != 0 || len(reqs) == 0 {
		return
	}
	go func() {
		for i, req := range reqs {
			req = s.prepare(req)
			s.backlogMu.Lock()
			if s.closed.Load() != 0 {
				s.backlogMu.Unlock()
				log.Printf("[WARN] notifier closed, %d notifications not sent", len(reqs)-i)
				return
			}
			s.backlog = append(s.backlog, req)
			s.backlogMu.Unlock()
			s.signalBacklog()
		}
	}()
}

// signalBacklog tells the delivery goroutine that the backlog has requests, unless it was told already
func (s *Service) signalBacklog() {
	select {
	case s.backlogReady <- struct{}{}:
	default:
	}
}

// nextFromBacklog takes the oldest request of the backlog, and signals again while more are left
func (s *Service) nextFromBacklog() (Request, bool) {
	s.backlogMu.Lock()
	defer s.backlogMu.Unlock()
	if len(s.backlog) == 0 {
		return Request{}, false
	}
	req := s.backlog[0]
	s.backlog[0] = Request{}
	s.backlog = s.backlog[1:]
	if len(s.backlog) > 0 {
		s.signalBacklog()
	}
	return req, true
}

// heldSince reports whether a release announcement waiting in the backlog is for a comment held again,
// deleted or gone since it was queued; it carries the comment as approved, and would send its text to readers.
// A comment that can't be read is taken as gone
func (s *Service) heldSince(req Request) bool {
	if req.Audience != AudienceUsers || s.dataService == nil {
		return false
	}
	c, err := s.dataService.Get(req.Comment.Locator, req.Comment.ID, store.User{})
	if err != nil {
		log.Printf("[WARN] can't read comment %s before announcing its release, not announced, %v", req.Comment.ID, err)
		return true
	}
	return c.PendingApproval || c.Deleted
}

// submit prepares the request and puts it into the queue, or drops it when the queue is full
func (s *Service) submit(req Request) {
	if len(s.destinations) == 0 || s.closed.Load() != 0 {
		return
	}
	req = s.prepare(req)
	s.queueMu.RLock()
	defer s.queueMu.RUnlock()
	if s.closed.Load() != 0 {
		return
	}
	select {
	case s.queue <- req:
	default:
		log.Printf("[WARN] can't send notification to queue, comment %s on %s", req.Comment.ID, req.Comment.Locator.URL)
	}
}

// prepare looks up the parent of the comment and, for a request users receive, the targets of the notification
func (s *Service) prepare(req Request) Request {
	if s.dataService != nil && req.Comment.ParentID != "" {
		if p, err := s.dataService.Get(req.Comment.Locator, req.Comment.ParentID, store.User{}); err == nil {
			req.parent = p
			// an admin-only request, such as a comment held for premoderation, reaches no user
			if req.Audience.includesUsers() {
				req.Emails, req.emailUsers, req.Telegrams = s.getNotificationTargets(req, p)
			}
		}
	}
	return req
}

// getNotificationTargets returns the email addresses and Telegram usernames of the users interested in
// notifications for provided comment, the authors of notifyComment and of the comments above it, and the ID of the
// user each address belongs to. It walks the comments up once, and reads the details of each author once.
// Targets are not added to the returned lists in case the original message
// is from the same user as the notification receiver.
// Results are deduplicated and go up the thread from notifyComment; a target shared by several users belongs to the
// one nearest to it.
func (s *Service) getNotificationTargets(req Request, notifyComment store.Comment) (emails []string,
	emailUsers map[string]string, telegrams []string) {
	emailUsers = map[string]string{}
	read, telegramUsers := map[string]bool{}, map[string]string{}
	add := func(targets map[string]string, list *[]string, userID string, get getUserDetail) {
		detail, err := get(req.Comment.Locator.SiteID, userID)
		if err != nil {
			log.Printf("[WARN] can't read notification detail for %s, %v", userID, err)
		}
		if _, seen := targets[detail]; detail != "" && !seen {
			targets[detail] = userID
			*list = append(*list, detail)
		}
	}
	for c := notifyComment; ; {
		// add the user's target only if the user is not the one who wrote the original comment
		if c.User.ID != req.Comment.User.ID && !read[c.User.ID] {
			read[c.User.ID] = true
			add(emailUsers, &emails, c.User.ID, s.dataService.GetUserEmail)
			add(telegramUsers, &telegrams, c.User.ID, s.dataService.GetUserTelegram)
		}
		if c.ParentID == "" {
			break
		}
		p, err := s.dataService.Get(req.Comment.Locator, c.ParentID, store.User{})
		if err != nil {
			break
		}
		c = p
	}
	return emails, emailUsers, telegrams
}

// SubmitVerification to internal channel if not busy, drop if can't send
func (s *Service) SubmitVerification(req VerificationRequest) {
	if len(s.destinations) == 0 || s.closed.Load() != 0 {
		return
	}
	s.queueMu.RLock()
	defer s.queueMu.RUnlock()
	if s.closed.Load() != 0 {
		return
	}
	select {
	case s.verificationQueue <- req:
	default:
		log.Printf("[WARN] can't send verification to queue for %s", req.User)
	}
}

// Close stops accepting notifications and waits for the queued ones to be delivered, up to closeTimeout.
// Notifications still undelivered after that are aborted, and Close waits at most closeGrace more for the
// destinations to stop, since some of them may ignore the context. Repeated calls do nothing.
func (s *Service) Close() {
	s.queueMu.Lock()
	if s.closed.Load() != 0 {
		s.queueMu.Unlock()
		return
	}
	s.closed.Store(1)
	if s.queue == nil { // zero-value service, such as NopService
		s.queueMu.Unlock()
		return
	}
	log.Print("[DEBUG] close notifier")
	close(s.queue)
	close(s.verificationQueue)
	s.queueMu.Unlock()

	select {
	case <-s.done:
	case <-time.After(s.closeTimeout):
		log.Printf("[WARN] notifications not delivered in %v, aborting the rest", s.closeTimeout)
	}
	s.cancel()
	select {
	case <-s.done:
	case <-time.After(closeGrace):
		log.Printf("[WARN] notification destinations did not stop in %v after abort, not waiting for them", closeGrace)
	}
}

// do delivers queued notifications until both queues are closed and drained, or the context is canceled
func (s *Service) do() {
	defer close(s.done)
	defer log.Print("[DEBUG] terminated notifier")
	defer func() {
		s.backlogMu.Lock()
		defer s.backlogMu.Unlock()
		if len(s.backlog) > 0 {
			log.Printf("[WARN] notifier closed, %d notifications not sent", len(s.backlog))
		}
	}()
	queue, verificationQueue := s.queue, s.verificationQueue
	for queue != nil || verificationQueue != nil {
		select {
		case c, ok := <-queue:
			if !ok {
				queue = nil
				continue
			}
			s.deliver(func(ctx context.Context, d Destination) error { return d.Send(ctx, c) })
		case v, ok := <-verificationQueue:
			if !ok {
				verificationQueue = nil
				continue
			}
			s.deliver(func(ctx context.Context, d Destination) error { return d.SendVerification(ctx, v) })
		case <-s.backlogReady:
			if s.closed.Load() != 0 {
				continue // the backlog is dropped once the service closes, the queues are still drained
			}
			if req, ok := s.nextFromBacklog(); ok && !s.heldSince(req) {
				s.deliver(func(ctx context.Context, d Destination) error { return d.Send(ctx, req) })
			}
		case <-s.ctx.Done():
			return
		}
	}
}

// deliveryTimeout is how long one destination has for one notification, its retries included. Deliveries run one
// after another, so a destination that accepted the connection and went quiet would otherwise hold every later
// notification and verification until the service closes
const deliveryTimeout = time.Minute

// deliver calls send for every destination in parallel and waits for all of them, each for deliveryTimeout at most
func (s *Service) deliver(send func(context.Context, Destination) error) {
	var wg sync.WaitGroup
	for _, dest := range s.destinations {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(s.ctx, deliveryTimeout)
			defer cancel()
			if err := send(ctx, dest); err != nil {
				// the error can name the recipient, an smtp server's reply often does
				log.Printf("[WARN] failed to send to %s, %s", dest, store.MaskForLog(err.Error()))
			}
		})
	}
	wg.Wait()
}

// NopService is do-nothing notifier, without destinations
var NopService = &Service{}
