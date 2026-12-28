package provider

import (
	"crypto/sha1" //nolint
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/go-pkgz/rest"

	"github.com/go-pkgz/auth/v2/logger"
	"github.com/go-pkgz/auth/v2/token"
)

const (
	// MaxHTTPBodySize defines max http body size
	MaxHTTPBodySize = 1024 * 1024
)

// DirectHandler implements non-oauth2 provider authorizing user in traditional way with storage
// with users and hashes
type DirectHandler struct {
	logger.L
	CredChecker  CredChecker
	ProviderName string
	TokenService TokenService
	Issuer       string
	AvatarSaver  AvatarSaver
	UserIDFunc   UserIDFunc
}

// CredChecker defines interface to check credentials
type CredChecker interface {
	Check(user, password string) (ok bool, err error)
}

// UserIDFunc allows to provide custom func making userID instead of the default based on user's name hash.
// The result goes through token.HashID, so a 40-char hex value is used as-is; return an app-controlled
// canonical id in that form, never the raw username.
type UserIDFunc func(user string, r *http.Request) string

// CredCheckerFunc type is an adapter to allow the use of ordinary functions as CredsChecker.
type CredCheckerFunc func(user, password string) (ok bool, err error)

// Check calls f(user,passwd)
func (f CredCheckerFunc) Check(user, password string) (ok bool, err error) {
	return f(user, password)
}

// credentials holds user credentials
type credentials struct {
	User     string `json:"user"`
	Password string `json:"passwd"`
	Audience string `json:"aud"`
}

// Name of the handler
func (p DirectHandler) Name() string { return p.ProviderName }

// LoginHandler checks "user" and "passwd" against data store and makes jwt if all passed.
//
// GET /something?user=name&passwd=xyz&aud=bar&session=[0|1]
//
// POST /something?session=[0|1]
// Accepts application/x-www-form-urlencoded or application/json encoded requests.
//
// application/x-www-form-urlencoded body example:
// user=name&passwd=xyz&aud=bar
//
// application/json body example:
//
//	{
//	  "user": "name",
//	  "passwd": "xyz",
//	  "aud": "bar"
//	}
func (p DirectHandler) LoginHandler(w http.ResponseWriter, r *http.Request) {
	logReq := withoutQuery(r)
	query := r.URL.Query()
	creds, err := p.getCredentials(w, r, query)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusBadRequest, err, "failed to parse credentials")
		return
	}
	sessOnly := sessionOnlyFromQuery(query)
	if p.CredChecker == nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError,
			fmt.Errorf("no credential checker"), "no credential checker")
		return
	}
	ok, err := p.CredChecker.Check(creds.User, creds.Password)
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to check user credentials")
		return
	}
	if !ok {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusForbidden, nil, "incorrect user or password")
		return
	}

	// plain sha1, not token.HashID: HashID passes 40-hex input through, so a username spelling
	// another user's hash would take that user's id
	userID := p.ProviderName + "_" + fmt.Sprintf("%x", sha1.Sum([]byte(creds.User)))
	if p.UserIDFunc != nil {
		userID = p.ProviderName + "_" + token.HashID(sha1.New(), p.UserIDFunc(creds.User, r))
	}

	u := token.User{
		Name: creds.User,
		ID:   userID,
	}
	u, err = setAvatar(r.Context(), p.AvatarSaver, u, &http.Client{Timeout: 5 * time.Second})
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to save avatar to proxy")
		return
	}

	claims, err := sessionClaims(&u, p.ProviderName, p.Issuer, []string{creds.Audience})
	if err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "can't make token id")
		return
	}
	claims.SessionOnly = sessOnly

	if _, err = p.TokenService.Set(w, claims); err != nil {
		rest.SendErrorJSON(w, logReq, p.L, http.StatusInternalServerError, err, "failed to set token")
		return
	}
	rest.RenderJSON(w, claims.User)
}

// getCredentials extracts user and password from request
func (p DirectHandler) getCredentials(w http.ResponseWriter, r *http.Request, query url.Values) (credentials, error) {
	if r.Method == "GET" {
		return credentialsFromValues(query), nil
	}

	if r.Method != "POST" {
		return credentials{}, fmt.Errorf("method %s not supported", r.Method)
	}

	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, MaxHTTPBodySize)
	}
	contentType := r.Header.Get("Content-Type")
	if contentType != "" {
		mt, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return credentials{}, err
		}
		contentType = mt
	}

	// POST with json body
	if contentType == "application/json" {
		var creds credentials
		if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
			return credentials{}, fmt.Errorf("failed to parse request body: %w", hideValue(err))
		}
		return creds, nil
	}

	// POST with form
	if err := r.ParseForm(); err != nil {
		return credentials{}, fmt.Errorf("failed to parse request: %w", hideValue(err))
	}
	return credentialsFromValues(r.Form), nil
}

func credentialsFromValues(values url.Values) credentials {
	return credentials{
		User:     values.Get("user"),
		Password: values.Get("passwd"),
		Audience: values.Get("aud"),
	}
}

// hideValue replaces the errors that can quote a part of the parsed value, as it may be the password
func hideValue(err error) error {
	var escapeErr url.EscapeError
	var syntaxErr *json.SyntaxError
	switch {
	case errors.As(err, &escapeErr):
		return errors.New("invalid URL escape")
	case errors.As(err, &syntaxErr):
		return fmt.Errorf("invalid JSON at offset %d", syntaxErr.Offset)
	default:
		return err
	}
}

// AuthHandler doesn't do anything for direct login as it has no callbacks
func (p DirectHandler) AuthHandler(http.ResponseWriter, *http.Request) {}

// LogoutHandler - GET /logout
func (p DirectHandler) LogoutHandler(w http.ResponseWriter, _ *http.Request) {
	p.TokenService.Reset(w)
}
