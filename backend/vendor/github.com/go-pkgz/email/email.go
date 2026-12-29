// Package email provides email sender
package email

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:generate moq -out mocks/smpt_client.go -pkg mocks -skip-ensure -fmt goimports . SMTPClient
//go:generate moq -out mocks/logger.go -pkg mocks -skip-ensure -fmt goimports . Logger
//go:generate moq -out mocks/resetter.go -pkg mocks -skip-ensure -fmt goimports . resetter:ResetterMock

// Sender implements email sender
type Sender struct {
	smtpClient         SMTPClient
	logger             Logger
	host               string     // SMTP host
	heloHost           string     // SMTP HELO/EHLO host
	port               int        // SMTP port
	contentType        string     // content type of the text body, the ContentType option stores text/plain for an empty value
	tls                bool       // TLS auth
	starttls           bool       // startTLS
	insecureSkipVerify bool       // insecure Skip Verify
	smtpUserName       string     // username
	smtpPassword       string     // password
	authMethod         authMethod // auth method
	timeOut            time.Duration
	contentCharset     string
	timeNow            func() time.Time
}

// Params contains all user-defined parameters to send emails
type Params struct {
	From            string   // from email field
	To              []string // recipients, each "addr" or "Name <addr>"
	Subject         string   // email subject
	UnsubscribeLink string   // POST, https://support.google.com/mail/answer/81126 -> "Use one-click unsubscribe"
	InReplyTo       string   // Message-ID of the message this one replies to, without angle brackets; written as In-Reply-To
	Attachments     []string // attachments path
	InlineImages    []string // inline images path, the HTML refers to each by its Content-ID, the file name or N.name, see the README
}

// Logger is used to log errors and debug messages
type Logger interface {
	Logf(format string, args ...any)
}

// SMTPClient interface defines subset of net/smtp used by email client
type SMTPClient interface {
	Mail(from string) error
	Auth(auth smtp.Auth) error
	Rcpt(to string) error
	Data() (io.WriteCloser, error)
	Quit() error
	Close() error
}

// resetter is implemented by SMTP clients able to abort a failed transaction with RSET, as smtp.Client does
type resetter interface {
	Reset() error
}

// Message is a single email for SendBatch, with the same text and params Send takes
type Message struct {
	Text   string
	Params Params
}

// BatchError is returned by SendBatch when some of the messages failed.
// Errs has an entry for every message, in the order they were passed, nil for the sent ones.
type BatchError struct {
	Errs []error
}

// Error lists the failed messages by their index in the batch
func (e *BatchError) Error() string {
	var failed []string
	for i, err := range e.Errs {
		if err != nil {
			failed = append(failed, fmt.Sprintf("message %d: %v", i, err))
		}
	}
	return fmt.Sprintf("failed to send %d of %d messages: %s", len(failed), len(e.Errs), strings.Join(failed, "; "))
}

// Is reports whether the error of any failed message matches target, it makes errors.Is look into the batch.
// Is and As are used in place of a multi-error Unwrap, which errors.Is and errors.As don't follow before Go 1.20.
func (e *BatchError) Is(target error) bool {
	for _, err := range e.Errs {
		if err != nil && errors.Is(err, target) {
			return true
		}
	}
	return false
}

// As finds the first failed message error that matches target and sets target to it, for errors.As
func (e *BatchError) As(target any) bool {
	for _, err := range e.Errs {
		if err != nil && errors.As(err, target) {
			return true
		}
	}
	return false
}

// NewSender creates email client with prepared smtp
func NewSender(smtpHost string, options ...Option) *Sender {
	res := Sender{
		smtpClient:         nil,
		logger:             nopLogger{},
		host:               smtpHost,
		port:               25,
		contentType:        `text/plain`,
		tls:                false,
		insecureSkipVerify: false,
		smtpUserName:       "",
		smtpPassword:       "",
		authMethod:         authMethodPlain,
		contentCharset:     "UTF-8",
		timeOut:            time.Second * 30,
		timeNow:            time.Now,
	}
	for _, opt := range options {
		opt(&res)
	}

	res.logger.Logf("[INFO] new email sender created with host: %s:%d, helo: %q, tls: %v, insecureSkipVerify: %v, username: %q, timeout: %v, "+
		"content type: %q, charset: %q", smtpHost, res.port, res.effectiveHELOHost(),
		res.tls, res.insecureSkipVerify, res.smtpUserName, res.timeOut, res.contentType, res.contentCharset)
	return &res
}

// Send email with given text, with no cancellation and with TimeOut applied to the connection setup only.
// See SendContext for the details.
func (em *Sender) Send(text string, params Params) error {
	return em.SendContext(context.Background(), text, params)
}

// SendContext sends email with given text and terminates the whole SMTP transaction as soon as ctx is done,
// including the greeting, the authentication and the message body transfer.
// If SMTPClient set with the SMTP option it will be used, if not - new smtp.Client on each send.
// Note that a client set that way owns its connection, so such a transaction can't be terminated in the middle.
// Always closes client on completion or failure.
func (em *Sender) SendContext(ctx context.Context, text string, params Params) error {
	em.logger.Logf("[DEBUG] send %d bytes to %v", len(text), params.To) // the text can hold a secret, i.e. a reset code

	sess := em.newSession()
	defer sess.close()

	if err := ctx.Err(); err != nil { // nothing started yet
		return err
	}

	// prepare before connecting so a bad message never reaches the server
	msg, err := em.prepareMessage(text, params)
	if err != nil {
		return err
	}
	if err := sess.open(ctx); err != nil {
		return err
	}
	if err := sess.transaction(msg, params); err != nil {
		return err
	}
	sess.quit()
	return nil
}

func (em *Sender) prepareMessage(text string, params Params) (*bytes.Buffer, error) {
	if err := params.checkEnvelope(); err != nil {
		return nil, err
	}
	msg, err := em.buildMessage(text, params)
	if err != nil {
		return nil, fmt.Errorf("can't make email message: %w", err)
	}
	return msg, nil
}

// SendBatch sends messages one after another over a single SMTP connection, authenticating once,
// and ends the session with QUIT after the last one. The connection and the context are the same as for SendContext:
// the whole batch is terminated as soon as ctx is done.
//
// A message the server rejects doesn't stop the batch when the client aborts the failed transaction with
// a Reset() error method, as smtp.Client does; a custom client set with the SMTP option without that method
// stops the batch at the first message the server rejects. A broken connection or a done ctx stop the batch:
// the message in flight fails, though it may have been delivered already, and the rest are not sent.
// It returns nil when every message is sent and *BatchError, telling which ones failed, when any failed
// after the session was set up. Any other error means the session couldn't be set up and nothing was sent.
func (em *Sender) SendBatch(ctx context.Context, msgs []Message) error {
	em.logger.Logf("[DEBUG] send batch of %d messages", len(msgs))

	sess := em.newSession()
	defer sess.close()

	if err := ctx.Err(); err != nil {
		return err
	}
	if len(msgs) == 0 {
		return nil
	}
	if err := sess.open(ctx); err != nil {
		return err
	}

	errs := make([]error, len(msgs))
	failed := false
	for i, m := range msgs {
		if err := ctx.Err(); err != nil {
			em.fillUnsent(errs[i:], err)
			failed = true
			break
		}

		em.logger.Logf("[DEBUG] send batch message %d, %d bytes to %v", i, len(m.Text), m.Params.To)
		err := sess.sendBatchMessage(m)
		if err == nil {
			continue
		}
		errs[i], failed = err, true

		var msgErr *messageError
		if errors.As(err, &msgErr) {
			continue // the message was rejected before any SMTP command, the session is untouched
		}
		if cerr := ctxDone(ctx); cerr != nil {
			var reply *textproto.Error
			if !errors.As(err, &reply) { // a done ctx closes a connection made here under the message in flight
				errs[i] = fmt.Errorf("%w: %v", cerr, err)
			}
			em.fillUnsent(errs[i+1:], cerr)
			break
		}
		if rerr := sess.reset(err); rerr != nil {
			if cerr := ctxDone(ctx); cerr != nil {
				rerr = fmt.Errorf("%w: %v", cerr, rerr)
			}
			em.fillUnsent(errs[i+1:], fmt.Errorf("not sent, the session ended after message %d failed: %w", i, rerr))
			break
		}
	}

	sess.quit()
	if failed {
		return &BatchError{Errs: errs}
	}
	return nil
}

// session is the SMTP connection of one SendContext or SendBatch call
type session struct {
	em     *Sender
	client SMTPClient // set with the SMTP option, or made by open
	stop   func()     // releases the ctx watcher of a client made by open
	ended  bool       // QUIT passed, which closes the connection as well
}

func (em *Sender) newSession() *session {
	return &session{em: em, client: em.smtpClient, stop: func() {}}
}

// open makes the client, unless one was set with the SMTP option, and authenticates
func (s *session) open(ctx context.Context) error {
	if s.client == nil {
		client, stop, err := s.em.client(ctx)
		if err != nil {
			return fmt.Errorf("failed to make smtp client: %w", err)
		}
		s.client, s.stop = client, stop
	}

	auth := s.em.auth()
	if auth == nil {
		return nil
	}
	if err := s.client.Auth(auth); err != nil {
		return fmt.Errorf("failed to auth to smtp %s:%d, %w", s.em.host, s.em.port, err)
	}
	return nil
}

func (s *session) quit() {
	if err := s.client.Quit(); err != nil {
		s.em.logger.Logf("[WARN] failed to send quit command to %s:%d, %v", s.em.host, s.em.port, err)
		return
	}
	s.ended = true
}

// close closes the client when quit didn't, one set with the SMTP option even if the session was never opened
func (s *session) close() {
	s.stop()
	if s.ended || s.client == nil {
		return
	}
	if err := s.client.Close(); err != nil {
		s.em.logger.Logf("[WARN] can't close smtp connection, %v", err)
	}
}

// ctxDone returns the ctx error, also when the deadline has passed and ctx.Err isn't set yet:
// the connection made by client has the same deadline, which can fire before the one of ctx
func ctxDone(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// messageError is a message rejected before it reached the server, recipients or content
type messageError struct{ err error }

func (e *messageError) Error() string { return e.err.Error() }
func (e *messageError) Unwrap() error { return e.err }

func (s *session) sendBatchMessage(m Message) error {
	msg, err := s.em.prepareMessage(m.Text, m.Params)
	if err != nil {
		return &messageError{err: err}
	}
	return s.transaction(msg, m.Params)
}

// reset aborts the failed transaction so the next message can start a new one.
// It returns an error when the session can't go on: the connection broke, or the client has no RSET.
func (s *session) reset(failure error) error {
	var reply *textproto.Error
	if !errors.As(failure, &reply) { // no reply from the server, i.e. the connection broke mid-transaction
		return failure
	}
	r, ok := s.client.(resetter)
	if !ok {
		return errors.New("smtp client can't reset the transaction")
	}
	if err := r.Reset(); err != nil {
		return fmt.Errorf("failed to reset smtp transaction: %w", err)
	}
	return nil
}

func (em *Sender) fillUnsent(errs []error, err error) {
	for i := range errs {
		errs[i] = err
	}
}

func (s *session) transaction(msg *bytes.Buffer, params Params) error {
	if err := s.client.Mail(extractEmailAddress(params.From)); err != nil {
		return fmt.Errorf("bad from address %q: %w", params.From, err)
	}

	for _, rcpt := range params.To {
		if err := s.client.Rcpt(extractEmailAddress(rcpt)); err != nil {
			return fmt.Errorf("bad to address %q: %w", rcpt, err)
		}
	}

	writer, err := s.client.Data()
	if err != nil {
		return fmt.Errorf("can't make email writer: %w", err)
	}

	if _, err = msg.WriteTo(writer); err != nil {
		return fmt.Errorf("failed to send email body to %q: %w", params.To, err)
	}
	// closing the writer reports the final response to the DATA command, i.e. the actual delivery result
	if err = writer.Close(); err != nil {
		return fmt.Errorf("failed to send email to %q: %w", params.To, err)
	}
	return nil
}

// extractEmailAddress extracts the email address from a string that may contain a display name.
// For example, it converts `"John Doe" <john@example.com>` to `john@example.com`.
// A local part that needs quotes keeps them, i.e. `"john doe"@example.com`.
// If parsing fails, it returns the original string unchanged.
func extractEmailAddress(from string) string {
	addr, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil {
		return from
	}
	// the parsed Address has no quotes around the local part, String adds them where they are needed
	bare := (&mail.Address{Address: addr.Address}).String()
	return strings.TrimSuffix(strings.TrimPrefix(bare, "<"), ">")
}

// formatAddress makes the header value of an address with a display name, encoding a non-ASCII name as RFC 2047 says,
// so it reaches the recipient intact instead of as raw 8-bit header text.
// An address without a display name, or one that doesn't parse, is used as given.
func formatAddress(addr string) string {
	a, err := mail.ParseAddress(strings.TrimSpace(addr))
	if err != nil || a.Name == "" {
		return addr
	}
	return a.String()
}

// maxLineLen is the longest header line RFC 5322 allows, in octets without the line break
const maxLineLen = 998

// foldWords folds s at its spaces where the next word would take the line, already lineLen octets long, past
// maxLineLen, keeping reserve octets free after the last word. It returns s folded and the length of its last line.
// A word longer than a line stays whole, there is no place to fold it.
func foldWords(s string, lineLen, reserve int) (folded string, lastLen int) {
	words := strings.Split(s, " ")
	var b strings.Builder
	for i, w := range words {
		if i > 0 {
			need := len(" ") + len(w)
			if i == len(words)-1 {
				need += reserve
			}
			if lineLen+need > maxLineLen {
				b.WriteString("\n ")
				lineLen = len(" ")
			} else {
				b.WriteString(" ")
				lineLen += len(" ")
			}
		}
		b.WriteString(w)
		lineLen += len(w)
	}
	return b.String(), lineLen
}

// joinAddresses joins the trimmed addresses of a header with ", " for a line that already holds start octets,
// the header name and colon. The space after a comma is where the header folds, when the next address would take
// the line past maxLineLen, so a short list stays on one line. An address too long for a line of its own folds
// between its words, i.e. the encoded words of its display name.
func joinAddresses(addrs []string, start int) string {
	var b strings.Builder
	lineLen := start
	for i, addr := range addrs {
		addr = strings.TrimSpace(addr)
		comma := 0
		if i < len(addrs)-1 {
			comma = len(",") // the comma that follows the address on the same line
		}
		if i > 0 {
			if lineLen+len(", ")+len(addr)+comma > maxLineLen {
				b.WriteString(",\n ")
				lineLen = len(" ")
			} else {
				b.WriteString(", ")
				lineLen += len(", ")
			}
		}
		var folded string
		folded, lineLen = foldWords(addr, lineLen, comma)
		b.WriteString(folded)
	}
	return b.String()
}

func (em *Sender) String() string {
	return fmt.Sprintf("smtp://%s:%d, helo:%q, auth:%v, tls:%v, starttls:%v, insecureSkipVerify:%v, timeout:%v, content-type:%q, charset:%q",
		em.host, em.port, em.effectiveHELOHost(), em.smtpUserName != "", em.tls, em.starttls, em.insecureSkipVerify,
		em.timeOut, em.contentType, em.contentCharset)
}

func (em *Sender) effectiveHELOHost() string {
	if em.smtpClient != nil {
		return "client-managed"
	}
	if em.heloHost == "" {
		return "localhost"
	}
	return em.heloHost
}

// client makes smtp client with the connection bound to ctx: it is closed as soon as ctx is done,
// which is the only way to interrupt net/smtp calls as they take no context.
// Returned stop function releases that binding and has to be called when the client is not needed anymore.
func (em *Sender) client(ctx context.Context) (c *smtp.Client, stop func(), err error) {
	srvAddress := net.JoinHostPort(em.host, strconv.Itoa(em.port))
	// #nosec G402
	tlsConf := &tls.Config{
		InsecureSkipVerify: em.insecureSkipVerify, // #nosec G402
		ServerName:         em.host,
		MinVersion:         tls.VersionTLS12,
	}

	dialer := &net.Dialer{Timeout: em.timeOut}

	var conn net.Conn
	if em.tls {
		if conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsConf}).DialContext(ctx, "tcp", srvAddress); err != nil {
			return nil, nil, fmt.Errorf("failed to dial smtp tls to %s: %w", srvAddress, err)
		}
	} else {
		if conn, err = dialer.DialContext(ctx, "tcp", srvAddress); err != nil {
			return nil, nil, fmt.Errorf("failed to connect to %s: %w", srvAddress, err)
		}
	}

	// closing the connection is the only way to interrupt net/smtp calls, as they take no context
	watchDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-watchDone:
		}
	}()
	var stopOnce sync.Once
	stop = func() { stopOnce.Do(func() { close(watchDone) }) }

	if deadline, ok := ctx.Deadline(); ok {
		if e := conn.SetDeadline(deadline); e != nil {
			em.logger.Logf("[WARN] can't set deadline on smtp connection to %s, %v", srvAddress, e)
		}
	}

	if c, err = smtp.NewClient(conn, em.host); err != nil {
		stop()
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, fmt.Errorf("failed to make smtp client for %s: %w", srvAddress, ctxErr)
		}
		if em.tls {
			return nil, nil, fmt.Errorf("failed to make smtp client for %s: %w", srvAddress, err)
		}
		return nil, nil, fmt.Errorf("failed to dial: %w", err)
	}

	if err = em.hello(c); err != nil {
		stop()
		_ = c.Close()
		return nil, nil, err
	}

	if !em.tls && em.starttls {
		if err = c.StartTLS(tlsConf); err != nil {
			stop()
			_ = c.Close()
			return nil, nil, fmt.Errorf("failed to start tls: %w", err)
		}
	}

	return c, stop, nil
}

func (em *Sender) hello(client *smtp.Client) error {
	if em.heloHost == "" {
		return nil
	}
	if err := client.Hello(em.heloHost); err != nil {
		return fmt.Errorf("failed to send SMTP greeting: %w", err)
	}
	return nil
}

// auth returns an smtp.Auth that implements SMTP authentication mechanism
// depends on Sender settings.
func (em *Sender) auth() smtp.Auth {
	if em.smtpUserName == "" || em.smtpPassword == "" {
		return nil // no auth
	}

	if em.authMethod == authMethodLogin {
		return newLoginAuth(em.smtpUserName, em.smtpPassword, em.host)
	}
	return smtp.PlainAuth("", em.smtpUserName, em.smtpPassword, em.host)
}

// checkEnvelope rejects params without the sender or the recipients the SMTP transaction needs
func (params Params) checkEnvelope() error {
	if len(params.To) == 0 {
		return errors.New("no recipients")
	}
	for _, to := range params.To {
		if strings.TrimSpace(to) == "" { // would go out as RCPT TO:<> while the To header has no such address
			return errors.New("empty recipient")
		}
	}
	if strings.TrimSpace(params.From) == "" {
		return errors.New("no sender")
	}
	return nil
}

// validateHeaders rejects user-provided values which would break out of the header they are put into.
// CR and LF allow injecting arbitrary headers and message body, i.e. sending a different email than the caller intended.
// It also rejects From and To addresses which can't be put into MAIL FROM and RCPT TO.
func (params Params) validateHeaders() error {
	check := func(name, value string) error {
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("invalid %s header value %q: contains CR or LF", name, value)
		}
		return nil
	}

	// an address that doesn't parse goes between the "<" and ">" of the SMTP command as given,
	// so it can't have a ">" before its end. Separators left after the ">" don't count,
	// servers accept "John <john@example.org>,"
	checkAddress := func(name, addr string) error {
		trimmed := strings.TrimSpace(addr)
		if _, err := mail.ParseAddress(trimmed); err == nil {
			return nil
		}
		trimmed = strings.TrimRight(trimmed, ",; ")
		if i := strings.Index(trimmed, ">"); i >= 0 && i < len(trimmed)-1 {
			return fmt.Errorf(`invalid %s address %q: has ">" before its end`, name, addr)
		}
		return nil
	}

	for _, h := range [][2]string{
		{"From", params.From},
		{"Subject", params.Subject},
		{"List-Unsubscribe", params.UnsubscribeLink},
		{"In-reply-to", params.InReplyTo},
	} {
		if err := check(h[0], h[1]); err != nil {
			return err
		}
	}

	for _, to := range params.To {
		if err := check("To", to); err != nil {
			return err
		}
		if err := checkAddress("To", to); err != nil {
			return err
		}
	}
	return checkAddress("From", params.From)
}

// buildMessage makes the complete message, headers and body, in a single buffer the caller sends as is
func (em *Sender) buildMessage(text string, params Params) (*bytes.Buffer, error) {
	if err := params.validateHeaders(); err != nil {
		return nil, err
	}

	buff := &bytes.Buffer{}
	addHeader := func(h, v string) {
		fmt.Fprintf(buff, "%s: %s\n", h, v)
	}

	from, _ := foldWords(formatAddress(params.From), len("From: "), 0)
	addHeader("From", from)
	to := make([]string, 0, len(params.To))
	for _, rcpt := range params.To {
		to = append(to, formatAddress(rcpt))
	}
	addHeader("To", joinAddresses(to, len("To: ")))
	subject, _ := foldWords(mime.BEncoding.Encode("utf-8", params.Subject), len("Subject: "), 0)
	addHeader("Subject", subject)

	if params.UnsubscribeLink != "" {
		addHeader("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
		addHeader("List-Unsubscribe", "<"+params.UnsubscribeLink+">")
	}

	if params.InReplyTo != "" {
		addHeader("In-reply-to", "<"+params.InReplyTo+">")
	}

	addHeader("MIME-version", "1.0")
	addHeader("Date", em.timeNow().Format(time.RFC1123Z))

	var mixed, related *multipart.Writer
	if len(params.Attachments) > 0 {
		mixed = startMultipart(buff, "mixed")
	}
	if len(params.InlineImages) > 0 {
		related = startMultipart(buff, "related")
	}

	addHeader("Content-Transfer-Encoding", "quoted-printable")
	addHeader("Content-Type", fmt.Sprintf("%s; charset=%q", em.contentType, em.contentCharset))

	buff.WriteString("\n") // empty line between the headers and the body

	if err := em.writeBody(quotedprintable.NewWriter(buff), text); err != nil {
		return nil, fmt.Errorf("failed to write body: %w", err)
	}

	if related != nil {
		buff.WriteString("\r\n\r\n")
		if err := em.writeFiles(related, params.InlineImages, "inline"); err != nil {
			return nil, fmt.Errorf("failed to write inline images: %w", err)
		}
	}

	if mixed != nil {
		buff.WriteString("\r\n\r\n")
		if err := em.writeFiles(mixed, params.Attachments, "attachment"); err != nil {
			return nil, fmt.Errorf("failed to write attachments: %w", err)
		}
	}

	return buff, nil
}

// startMultipart opens the first part, which is written directly to buff before writeFiles adds the rest.
func startMultipart(buff *bytes.Buffer, subtype string) *multipart.Writer {
	mp := multipart.NewWriter(buff)
	boundary := mp.Boundary()
	fmt.Fprintf(buff, "Content-Type: multipart/%s; boundary=%q\r\n\r\n--%s\r\n", subtype, boundary, boundary)
	return mp
}

func (em *Sender) writeBody(wc io.WriteCloser, text string) error {
	if _, err := wc.Write([]byte(text)); err != nil {
		return err
	}
	return wc.Close()
}

func (em *Sender) writeFiles(mp *multipart.Writer, files []string, disposition string) error {
	var ids []string
	if disposition == "inline" {
		names := make([]string, len(files))
		for i, f := range files {
			names[i] = filepath.Base(f)
		}
		ids = contentIDs(names)
	}
	for i, attachment := range files {
		id := ""
		if ids != nil {
			id = ids[i]
		}
		if err := em.writeFile(mp, attachment, disposition, id); err != nil {
			return err
		}
	}
	return mp.Close()
}

// writeFile adds a single file as a mime part, the file is closed on every return path.
// The contentID, without angle brackets, is written as the Content-ID of an inline image.
func (em *Sender) writeFile(mp *multipart.Writer, attachment, disposition, contentID string) (err error) {
	file, err := os.Open(filepath.Clean(attachment))
	if err != nil {
		return err
	}
	defer func() {
		if e := file.Close(); e != nil && err == nil {
			err = e
		}
	}()

	// we need first 512 bytes to detect file type, an empty file is fine and detected as plain text
	fTypeBuff := make([]byte, 512)
	n, err := file.Read(fTypeBuff)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("failed to read file type %q: %w", attachment, err)
	}
	fTypeBuff = fTypeBuff[:n] // file can be shorter than the buffer

	fName := filepath.Base(attachment)
	// CR and LF are legal in file names but would terminate the header the name goes into
	if strings.ContainsAny(fName, "\r\n") {
		return fmt.Errorf("invalid file name %q: contains CR or LF", attachment)
	}

	// the detected type is always parseable, it comes from a fixed set of sniffed types
	contentType, ctParams, _ := mime.ParseMediaType(http.DetectContentType(fTypeBuff))
	params := map[string]string{"name": fName}
	for k, v := range ctParams { // carries the charset of the text types over
		params[k] = v
	}

	// mime formatting quotes and encodes the file name, plain interpolation would let it break out of the header
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", mime.FormatMediaType(contentType, params))
	header.Set("Content-Transfer-Encoding", "base64")

	switch disposition {
	case "attachment", "inline":
		header.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": fName}))
	}
	if disposition == "inline" {
		header.Set("Content-ID", "<"+contentID+">")
	}

	writer, err := mp.CreatePart(header)
	if err != nil {
		return err
	}

	// set reader offset at the beginning of the file because we read first 512 bytes
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}

	encoder := base64.NewEncoder(base64.StdEncoding, &lineWrapper{w: writer, limit: base64LineLimit})
	if _, err = io.Copy(encoder, file); err != nil {
		return err
	}
	return encoder.Close()
}

// contentIDs returns the Content-ID of each inline image, without angle brackets. A valid file name used by one image
// only is kept, so HTML written as cid:logo.png keeps working; kept names are reserved first so no generated ID equals one.
func contentIDs(names []string) []string {
	count := make(map[string]int, len(names))
	for _, name := range names {
		count[name]++
	}
	ids := make([]string, len(names))
	used := make(map[string]bool, len(names))
	for i, name := range names {
		if count[name] == 1 && validContentID(name) {
			ids[i] = name
			used[name] = true
		}
	}
	for i, name := range names {
		if ids[i] != "" {
			continue
		}
		base := generatedContentID(name)
		id := strconv.Itoa(i) + "." + base
		for k := 1; used[id]; k++ {
			id = strconv.Itoa(i) + "-" + strconv.Itoa(k) + "." + base
		}
		ids[i] = id
		used[id] = true
	}
	return ids
}

// validContentID reports whether a file name is a valid Content-ID as is: an RFC 5322 msg-id without the brackets,
// with the right side after "@" optional, so a name such as logo.png or logo@2x.png can be kept. A cid: URL
// percent-encodes the # % / ? ^ ` { | } characters of a kept name, so <50%.png> is referred to as cid:50%25.png.
func validContentID(name string) bool {
	left, right, hasRight := strings.Cut(name, "@")
	if !validDotAtom(left) {
		return false
	}
	return !hasRight || validDotAtom(right)
}

// validDotAtom reports whether s is RFC 5322 dot-atom-text
func validDotAtom(s string) bool {
	for _, atom := range strings.Split(s, ".") {
		if atom == "" {
			return false
		}
		for _, r := range atom {
			if !isAtext(r) {
				return false
			}
		}
	}
	return true
}

// isAtext reports whether r is RFC 5322 atext
func isAtext(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r)
}

// generatedContentID makes the name part of a generated Content-ID, a dot-atom-text that a cid: URL carries unescaped
func generatedContentID(fName string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, fName)
	atoms := strings.Split(name, ".")
	for i, atom := range atoms {
		if atom == "" {
			atoms[i] = "_"
		}
	}
	return strings.Join(atoms, ".")
}

// base64LineLimit is the maximum line length for base64 encoded mime parts, set by RFC 2045
const base64LineLimit = 76

// crlf is shared by the line wrapper to keep it from allocating a separator for every line
var crlf = []byte("\r\n")

// lineWrapper breaks the stream written to it into lines of limit characters, separated by CRLF.
// Base64 encoders produce a single unbroken line, which mime doesn't allow and strict relays reject.
type lineWrapper struct {
	w     io.Writer
	limit int
	n     int // characters already written to the current line
}

func (lw *lineWrapper) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if lw.n == lw.limit {
			if _, err := lw.w.Write(crlf); err != nil {
				return written, err
			}
			lw.n = 0
		}

		size := lw.limit - lw.n
		if size > len(p) {
			size = len(p)
		}
		n, err := lw.w.Write(p[:size])
		written += n
		lw.n += n
		if err != nil {
			return written, err
		}
		p = p[size:]
	}
	return written, nil
}

type nopLogger struct{}

func (nopLogger) Logf(_ string, _ ...any) {}
