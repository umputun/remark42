package api

import (
	"net/http"
	"sync"
	"time"
)

// stalledWriteLimit cuts a response the client stops reading. Every request holds a slot of R.Throttle until its
// response is written, and the server has no write timeout, as an export can take minutes, so clients that never
// read their responses could otherwise hold all the slots. Each chunk of a response has timeout to leave, streamTimeout
// on HTTP/2, and the clock is stopped between writes, so a handler may take as long as it needs between them. The rest
// of the response, buffered when the handler returns, gets the same time: over HTTP/1.1 under the connection's write
// deadline, over HTTP/2 flushed here
func stalledWriteLimit(timeout, streamTimeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			if r.ProtoMajor == 2 {
				sw := &stallWriter{ResponseWriter: w, d: &streamWatch{rc: rc, timeout: streamTimeout}}
				next.ServeHTTP(sw, r)
				if sw.err == nil {
					sw.Flush() // the stream must not be touched once the handler is done
				}
				return
			}
			d := &connDeadline{rc: rc, timeout: timeout, body: r.ContentLength != 0}
			d.disarm() // a deadline left by the previous request on this connection must not cut this one
			defer d.armWrite()
			next.ServeHTTP(&stallWriter{ResponseWriter: w, d: d}, r)
		})
	}
}

// writeStallTimeout is how long one chunk of a response may take to leave: a client that reads nothing for that
// long loses the connection, while a response the client keeps reading is written for as long as it takes, as an
// export is. On Linux, unsentLimit lets a blocked write return as the client reads: over loopback, at 8 KB a second,
// a write blocked for about 16 seconds, one per 128 KiB
const writeStallTimeout = 30 * time.Second

// writeStallChunk is the most a single write sends under one deadline, so a large write is timed by its progress
const writeStallChunk = 16 * 1024

// http2StreamWait is how many times writeStallTimeout a chunk of an HTTP/2 stream may take to leave. The streams of a
// connection share it, so a chunk of one waits behind those of the others: streams of equal urgency, which covers
// every client that sends no priority, take turns a frame at a time, and higher-urgency streams go first. Five minutes
// is about six times what 24 streams at 8 KiB a second need, while the connection itself must still make progress
// within writeStallTimeout; a client that withholds a stream's flow control credit holds its R.Throttle slot that long
const http2StreamWait = 10

// writeClock times a chunk of a response, from arm to disarm
type writeClock interface {
	arm()
	disarm()
}

// connDeadline times a chunk with the connection's write deadline, which over HTTP/1.1 also covers what the server
// writes after the handler returns.
//
// For a request that declares a body, each chunk also gets the same time to read. Before the first chunk leaves with
// the headers, the server reads what the handler left of the body, and a client that never sends it would block that
// write on a read with no deadline. Both deadlines are cleared together, so the handler's own reads of the body stay
// untimed. After the handler returns only the write deadline is set, as the request no longer holds an R.Throttle slot
type connDeadline struct {
	rc      *http.ResponseController
	timeout time.Duration
	body    bool // the request declares a body, of a length or chunked
}

func (c *connDeadline) arm() {
	deadline := time.Now().Add(c.timeout)
	if c.body {
		_ = c.rc.SetReadDeadline(deadline)
	}
	_ = c.rc.SetWriteDeadline(deadline)
}

// armWrite sets the write deadline alone, for what the server writes after the handler returns
func (c *connDeadline) armWrite() { _ = c.rc.SetWriteDeadline(time.Now().Add(c.timeout)) }

func (c *connDeadline) disarm() {
	if c.body {
		_ = c.rc.SetReadDeadline(time.Time{})
	}
	_ = c.rc.SetWriteDeadline(time.Time{})
}

// streamWatch times a chunk of an HTTP/2 stream on a clock of its own and, when it runs out, resets the stream with
// a deadline already passed, which resets it at once. A deadline set ahead would start a timer of Go's server, and one
// set on a stream that has just closed is never stopped and holds the connection until it fires
type streamWatch struct {
	rc      *http.ResponseController
	timeout time.Duration
	mu      sync.Mutex
	gen     int // moves on with every arm and disarm, so a timer that fires after its chunk does nothing
	timer   *time.Timer
}

func (s *streamWatch) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	gen := s.gen
	s.timer = time.AfterFunc(s.timeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.gen == gen {
			_ = s.rc.SetWriteDeadline(time.Now().Add(-time.Second))
		}
	})
}

func (s *streamWatch) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

// stallWriter times each chunk of a response
type stallWriter struct {
	http.ResponseWriter
	d   writeClock
	err error // the first failed write; the connection or the stream is gone after it
}

func (s *stallWriter) WriteHeader(code int) {
	s.d.arm()
	s.ResponseWriter.WriteHeader(code)
	s.d.disarm()
}

func (s *stallWriter) Write(b []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), writeStallChunk)]
		s.d.arm()
		n, err := s.ResponseWriter.Write(chunk)
		s.d.disarm()
		written += n
		if err != nil {
			s.err = err
			return written, err
		}
		b = b[len(chunk):]
	}
	return written, nil
}

// Flush sends what is buffered, timed as a chunk
func (s *stallWriter) Flush() {
	s.d.arm()
	_ = http.NewResponseController(s.ResponseWriter).Flush()
	s.d.disarm()
}

// Unwrap lets http.ResponseController reach the writer below
func (s *stallWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
