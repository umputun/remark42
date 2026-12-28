package rest

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
)

// startedWriter records that the response has started and its status can't be replaced, which net/http
// has no way to ask.
type startedWriter struct {
	http.ResponseWriter
	started bool
}

// WriteHeader sends the status. It counts as a start only after the call, as net/http panics on an invalid status
// before anything is sent, and only for a final status: other 1xx are interim responses.
func (w *startedWriter) WriteHeader(status int) {
	w.ResponseWriter.WriteHeader(status)
	if status >= http.StatusOK || status == http.StatusSwitchingProtocols {
		w.started = true
	}
}

func (w *startedWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

// ReadFrom keeps the sendfile path of the server's writer, which io.Copy would not find behind the wrapper.
// The first bytes go through Write: a reader that is empty or panics at once has not started the response.
func (w *startedWriter) ReadFrom(r io.Reader) (int64, error) {
	const headSize = 512 // what net/http needs to detect the content type
	var head int64
	if !w.started {
		var err error
		head, err = io.Copy(struct{ io.Writer }{w}, io.LimitReader(r, headSize))
		if err != nil || head < headSize {
			return head, err
		}
	}
	n, err := io.Copy(w.ResponseWriter, r)
	return head + n, err
}

// FlushError is what http.ResponseController calls. Without it the controller would flush the writer beneath
// through Unwrap, and the start would go unnoticed.
func (w *startedWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) {
		w.started = true
	}
	return err
}

// Unwrap exposes the underlying writer to http.ResponseController
func (w *startedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// a handler must find Flush and Hijack only when the writer beneath has them
type startedFlusher struct{ *startedWriter }

func (w startedFlusher) Flush() { _ = w.FlushError() }

type startedHijacker struct{ *startedWriter }

func (w startedHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

type startedFlushHijacker struct{ *startedWriter }

func (w startedFlushHijacker) Flush() { _ = w.FlushError() }

func (w startedFlushHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

func wrapStartedWriter(sw *startedWriter) http.ResponseWriter {
	_, isFlusher := sw.ResponseWriter.(http.Flusher)
	_, isHijacker := sw.ResponseWriter.(http.Hijacker)

	switch {
	case isFlusher && isHijacker:
		return startedFlushHijacker{sw}
	case isFlusher:
		return startedFlusher{sw}
	case isHijacker:
		return startedHijacker{sw}
	}
	return sw
}
