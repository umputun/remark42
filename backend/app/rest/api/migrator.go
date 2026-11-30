package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	cache "github.com/go-pkgz/lcw/v2"
	log "github.com/go-pkgz/lgr"
	R "github.com/go-pkgz/rest"

	"github.com/umputun/remark42/backend/app/migrator"
	"github.com/umputun/remark42/backend/app/rest"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// Migrator rest with import and export controllers
type Migrator struct {
	Cache             LoadingCache
	NativeImporter    migrator.Importer
	DisqusImporter    migrator.Importer
	WordPressImporter migrator.Importer
	CommentoImporter  migrator.Importer
	NativeExporter    migrator.Exporter
	URLMapperMaker    migrator.MapperMaker

	busy map[string]bool
	lock sync.Mutex
}

// POST /import?site=siteID&provider=native|disqus|wordpress|commento - saves the request body, starts the
// import in the background and answers 202; GET /wait reports when it is done. No provider means native
func (m *Migrator) importCtrl(w http.ResponseWriter, r *http.Request) {
	m.startImport(w, r, func() string {
		tmpfile, err := m.saveTemp(r.Body)
		if err != nil {
			rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, withoutPath(err, fmt.Errorf("temp file error")),
				"can't save request to temp file", rest.ErrInternal)
			return ""
		}
		return tmpfile
	})
}

// POST /import/form?site=siteID&provider=native|disqus|wordpress|commento - the same as POST /import, with the
// file in the "file" field of a multipart form
func (m *Migrator) importFormCtrl(w http.ResponseWriter, r *http.Request) {
	m.startImport(w, r, func() string {
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024*1024) // hard cap on upload to prevent memory exhaustion
		reader, err := r.MultipartReader()
		if err != nil {
			rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't parse multipart form", rest.ErrDecode)
			return ""
		}
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "can't parse multipart form", rest.ErrDecode)
				return ""
			}
			if part.FormName() != "file" {
				_ = part.Close()
				continue
			}

			tmpfile, err := m.saveTemp(part)
			if closeErr := part.Close(); err == nil && closeErr != nil {
				err = closeErr
			}
			if err != nil {
				rest.SendErrorJSONAs(w, r, http.StatusInternalServerError, err, withoutPath(err, fmt.Errorf("temp file error")),
					"can't save request to temp file", rest.ErrInternal)
				return ""
			}
			return tmpfile
		}
		rest.SendErrorJSON(w, r, http.StatusInternalServerError, fmt.Errorf("file field missing"),
			"can't get import file from the request", rest.ErrInternal)
		return ""
	})
}

// startImport claims the site before the upload is read, so a competing request is refused at once,
// then runs the import in the background. save stores the upload in a temp file and returns its name,
// or answers the request with an error and returns "".
func (m *Migrator) startImport(w http.ResponseWriter, r *http.Request, save func() string) {
	siteID := r.URL.Query().Get("site")
	if !m.knownProvider(w, r) || !m.claim(w, r, siteID, "import rejected") {
		return
	}
	tmpfile := ""
	defer func() {
		if tmpfile == "" { // not handed off to runImport, which frees the site when done
			m.clearBusy(siteID)
		}
	}()
	if tmpfile = save(); tmpfile == "" {
		return
	}
	provider := r.URL.Query().Get("provider")
	if err := checkBackupSite(provider, siteID, tmpfile); err != nil {
		if e := os.Remove(tmpfile); e != nil {
			log.Printf("[WARN] failed to remove tmp file %s, %v", tmpfile, e)
		}
		tmpfile = ""
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "import rejected", rest.ErrActionRejected)
		return
	}
	go m.runImport(siteID, provider, tmpfile)

	_ = R.EncodeJSON(w, http.StatusAccepted, R.JSON{"status": "import request accepted"})
}

// GET /wait?site=site-id
// waits for migration operation (import or remap)
func (m *Migrator) waitCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")
	timeOut := time.Minute * 15
	if v := r.URL.Query().Get("timeout"); v != "" {
		if vv, e := time.ParseDuration(v); e == nil {
			timeOut = vv
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeOut)
	defer cancel()
	for m.isBusy(siteID) {
		select {
		case <-ctx.Done():
			if r.Context().Err() != nil {
				return // the client has gone, nobody to answer
			}
			_ = R.EncodeJSON(w, http.StatusGatewayTimeout, R.JSON{"status": "timeout expired", "site_id": siteID})
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	R.RenderJSON(w, R.JSON{"status": "completed", "site_id": siteID})
}

// GET /export?site=siteID&mode=file|stream - exports all comments of the site; mode=file sends them as a gzipped
// attachment, any other mode streams them uncompressed
func (m *Migrator) exportCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")

	if r.URL.Query().Get("mode") == "file" {
		// buffer to memory to handle errors before committing to response
		var buf bytes.Buffer
		gzWriter := gzip.NewWriter(&buf)
		if _, err := m.NativeExporter.Export(gzWriter, siteID); err != nil {
			code, errCode := exportErrStatus(err)
			rest.SendErrorJSON(w, r, code, err, "export failed", errCode)
			return
		}
		if err := gzWriter.Close(); err != nil {
			rest.SendErrorJSON(w, r, http.StatusInternalServerError, err, "export failed", rest.ErrInternal)
			return
		}

		exportFile := fmt.Sprintf("%s-%s.json.gz", siteID, time.Now().Format("20060102"))
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", "attachment;filename="+exportFile)
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		if _, err := io.Copy(w, &buf); err != nil {
			log.Printf("[WARN] failed to write export response: %v", err)
		}
		return
	}

	// stream mode - write directly to response
	if _, err := m.NativeExporter.Export(w, siteID); err != nil {
		code, errCode := exportErrStatus(err)
		rest.SendErrorJSON(w, r, code, err, "export failed", errCode)
	}
}

// exportErrStatus maps an export failure to an HTTP status and error code: an unknown
// site is a client error (400), anything else is treated as internal (500).
// The bolt store returns the engine.ErrSiteNotFound sentinel; the rpc store loses typed
// errors over jrpc, so the "not found" message is matched as a fallback (export only ever
// hits a site-level lookup, so a "not found" here can only mean the site).
func exportErrStatus(err error) (status, errCode int) {
	if errors.Is(err, engine.ErrSiteNotFound) || strings.Contains(err.Error(), "not found") {
		return http.StatusBadRequest, rest.ErrSiteNotFound
	}
	return http.StatusInternalServerError, rest.ErrInternal
}

// POST /remap?site=site-id
// remap urls in comments based on given rules (oldUrl newUrl)
func (m *Migrator) remapCtrl(w http.ResponseWriter, r *http.Request) {
	siteID := r.URL.Query().Get("site")

	// create new url-mapper from given rules in body
	mapper, err := m.URLMapperMaker(r.Body)
	if err != nil {
		rest.SendErrorJSON(w, r, http.StatusBadRequest, err, "remap failed, bad given rules", rest.ErrDecode)
		return
	}
	defer r.Body.Close() //nolint gosec // we don't care about response body
	if !m.claim(w, r, siteID, "remap rejected") {
		return
	}

	// start remap procedure with mapper
	go func() {
		defer m.clearBusy(siteID)
		defer func() {
			if rec := recover(); rec != nil { // an importer bug must not stop the server
				log.Printf("[ERROR] remap for site=%s panicked, %v\n%s", siteID, rec, debug.Stack())
				m.Cache.Flush(cache.Flusher(siteID).Scopes(siteID))
			}
		}()

		// do export
		fh, e := os.CreateTemp("", "remark42_convert")
		if e != nil {
			log.Printf("[WARN] failed to make temp file %+v", e)
			return
		}
		defer func() {
			_ = fh.Close()
			if e = os.Remove(fh.Name()); e != nil { //nolint:gosec // fh.Name() is from os.CreateTemp, server-controlled
				log.Printf("[WARN] failed to remove temp file %+v", e)
			}
		}()
		log.Printf("[DEBUG] start export for site=%s", siteID)
		if _, e = m.NativeExporter.Export(fh, siteID); e != nil {
			log.Printf("[WARN] export failed with %+v", e)
			return
		}

		if _, e = fh.Seek(0, 0); e != nil {
			log.Printf("[WARN] failed to seek file %+v", e)
			return
		}

		log.Printf("[DEBUG] start import for site=%s", siteID)
		mappedReader := migrator.WithMapper(fh, mapper)
		size, e := m.NativeImporter.Import(mappedReader, siteID)
		m.Cache.Flush(cache.Flusher(siteID).Scopes(siteID)) // a failed import may have changed the site's comments too
		if e != nil {
			log.Printf("[WARN] import failed with %+v", e)
			return
		}

		log.Printf("[DEBUG] convert request completed. site=%s, comments=%d", siteID, size)
	}()

	_ = R.EncodeJSON(w, http.StatusAccepted, R.JSON{"status": "convert request accepted"})
}

// checkBackupSite refuses a native backup made from a site other than siteID, or one whose header names no site
// and whose first comment can't be read for one, so the request gets the answer the background import would
// only log. Anything else about the file is left for the import to report.
func checkBackupSite(provider, siteID, tmpfile string) error {
	if !nativeProvider(provider) {
		return nil
	}
	fh, err := os.Open(tmpfile) //nolint:gosec // the name comes from os.CreateTemp
	if err != nil {
		return nil // the import reports it
	}
	defer fh.Close()
	err = migrator.CheckNativeSite(fh, siteID)
	if errors.Is(err, migrator.ErrSiteMismatch) || errors.Is(err, migrator.ErrSiteUnknown) {
		return err
	}
	return nil
}

// nativeProvider reports whether the provider query parameter names the native backup format
func nativeProvider(provider string) bool {
	switch provider {
	case "", "native", "remark":
		return true
	}
	return false
}

// importer returns the importer for the provider query parameter. The native backup format is the default,
// and "native" and "remark" name it explicitly.
func (m *Migrator) importer(provider string) (migrator.Importer, bool) {
	switch provider {
	case "disqus":
		return m.DisqusImporter, true
	case "wordpress":
		return m.WordPressImporter, true
	case "commento":
		return m.CommentoImporter, true
	}
	if nativeProvider(provider) {
		return m.NativeImporter, true
	}
	return nil, false
}

// knownProvider rejects a request for an import provider the server does not have
func (m *Migrator) knownProvider(w http.ResponseWriter, r *http.Request) bool {
	provider := r.URL.Query().Get("provider")
	if _, ok := m.importer(provider); ok {
		return true
	}
	rest.SendErrorJSONFromHelper(w, r, http.StatusBadRequest, fmt.Errorf("unknown import provider %q", provider),
		"import rejected", rest.ErrActionRejected)
	return false
}

// runImport reads from tmpfile and import for given siteID and provider
func (m *Migrator) runImport(siteID, provider, tmpfile string) {
	defer func() {
		if rec := recover(); rec != nil { // an importer bug must not stop the server
			log.Printf("[ERROR] import for site=%s, provider=%s panicked, %v\n%s", siteID, provider, rec, debug.Stack())
			m.Cache.Flush(cache.Flusher(siteID).Scopes(siteID))
		}
		m.clearBusy(siteID)
		if err := os.Remove(tmpfile); err != nil {
			log.Printf("[WARN] failed to remove tmp file %s, %v", tmpfile, err)
		}
	}()

	importer, _ := m.importer(provider) // the handlers accept known providers only
	log.Printf("[DEBUG] import request for site=%s, provider=%s", siteID, provider)

	fh, err := os.Open(tmpfile) // nolint
	if err != nil {
		log.Printf("[WARN] import failed, %v", err)
		return
	}
	defer fh.Close()

	size, err := importer.Import(fh, siteID)
	m.Cache.Flush(cache.Flusher(siteID).Scopes(siteID)) // a failed import may have changed the site's comments too
	if err != nil {
		log.Printf("[WARN] import failed, %v", err)
		return
	}
	log.Printf("[INFO] import request completed. site=%s, provider=%s, comments=%d", siteID, provider, size)
}

// saveTemp reads from reader and saves to temp file
func (m *Migrator) saveTemp(r io.Reader) (string, error) {
	tmpfile, err := os.CreateTemp("", "remark42_import")
	if err != nil {
		return "", fmt.Errorf("can't make temp file: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = tmpfile.Close()
			_ = os.Remove(tmpfile.Name())
		}
	}()

	if _, err = io.Copy(tmpfile, r); err != nil {
		return "", fmt.Errorf("can't copy to temp file: %w", err)
	}

	if err = tmpfile.Close(); err != nil {
		return "", fmt.Errorf("can't close temp file: %w", err)
	}

	keep = true
	return tmpfile.Name(), nil
}

// claim takes a site's migration slot for a handler, answering 409 with details when another
// operation holds it
func (m *Migrator) claim(w http.ResponseWriter, r *http.Request, siteID, details string) bool {
	if m.setBusyIfFree(siteID) {
		return true
	}
	rest.SendErrorJSONFromHelper(w, r, http.StatusConflict, fmt.Errorf("already running"), details, rest.ErrActionRejected)
	return false
}

// setBusyIfFree claims a site's migration slot. The handler calls it before starting background
// work, so wait and competing requests see the operation as soon as its acceptance is returned.
func (m *Migrator) setBusyIfFree(siteID string) bool {
	m.lock.Lock()
	defer m.lock.Unlock()
	if m.busy == nil {
		m.busy = map[string]bool{}
	}
	if m.busy[siteID] {
		return false
	}
	m.busy[siteID] = true
	return true
}

// isBusy checks busy flag from the map by siteID as key
func (m *Migrator) isBusy(siteID string) bool {
	m.lock.Lock()
	defer m.lock.Unlock()
	return m.busy[siteID] // reading a nil map, before the first claim, gives false
}

// clearBusy releases a site's migration slot
func (m *Migrator) clearBusy(siteID string) {
	m.lock.Lock()
	defer m.lock.Unlock()
	delete(m.busy, siteID)
}
