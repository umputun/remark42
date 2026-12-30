package rest

import (
	"bytes"
	"io"
	"math"
	"net/http"
)

// SizeLimit middleware checks if body size is above the limit and returns StatusRequestEntityTooLarge (413)
func SizeLimit(size int64) func(http.Handler) http.Handler {

	return func(h http.Handler) http.Handler {

		fn := func(w http.ResponseWriter, r *http.Request) {

			// check ContentLength
			if r.ContentLength > size {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}

			// check size of the actual body
			readLimit := size
			if readLimit < math.MaxInt64 {
				readLimit++ // one byte more shows that the body is above the limit
			}
			content, err := io.ReadAll(io.LimitReader(r.Body, readLimit))
			if err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = r.Body.Close() // the original body already consumed

			if int64(len(content)) > size {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(content))
			h.ServeHTTP(w, r)
		}

		return http.HandlerFunc(fn)
	}
}
