package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// the ids the GitHub provider makes: sha1 of the login, and of "gid:" and the numeric account id
const (
	octocatLoginID = "github_cfffe7aa92f4e3791c5c73c6dfc232a13ae38a6b" // login "octocat"
	octocatID      = "github_5a72980f7c56c75b96f744e228219172cd4d1c23" // account 583231
	otherAccountID = "github_8e7c4795e6e5ab66ee0aab2bd2aed7d447943d44" // account 1
)

// githubAccountsMock keeps the accounts, the comment counts and the blocks per site and user, and fails
// reads, writes or counts on request
type githubAccountsMock struct {
	accounts map[string]string
	comments map[string]int
	blocked  map[string]bool
	writes   int
	readErr  error
	writeErr error
	countErr error
}

func (m *githubAccountsMock) GetUserGithubAccount(siteID, userID string) (string, error) {
	if m.readErr != nil {
		return "", m.readErr
	}
	return m.accounts[siteID+"/"+userID], nil
}

func (m *githubAccountsMock) SetUserGithubAccount(siteID, userID, value string) (string, error) {
	m.writes++
	if m.writeErr != nil {
		return "", m.writeErr
	}
	m.accounts[siteID+"/"+userID] = value
	return value, nil
}

func (m *githubAccountsMock) IsBlocked(siteID, userID string) bool {
	return m.blocked[siteID+"/"+userID]
}

// UserCount answers as the engines do for a user without comments: with zero
func (m *githubAccountsMock) UserCount(siteID, userID string, _ store.User) (int, error) {
	if m.countErr != nil {
		return 0, m.countErr
	}
	return m.comments[siteID+"/"+userID], nil
}

func TestGithubLoginID(t *testing.T) {
	assert.Equal(t, octocatLoginID, githubLoginID("octocat"), "the id the GitHub provider has always made from the login")
}

func TestBindGithubAccount(t *testing.T) {
	// signIn returns the user as the GitHub provider makes it at a sign-in
	signIn := func(accountID, login string) *token.User {
		u := &token.User{ID: accountID, Name: login}
		u.SetStrAttr(githubLoginAttr, login)
		return u
	}
	posted := map[string]int{"site/" + octocatLoginID: 2} // the login-based id has comments on site

	t.Run("a login-based id with comments goes to the first account and stays with it", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{}, comments: posted}
		u := signIn(octocatID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID)
		assert.Equal(t, octocatID, st.accounts["site/"+octocatLoginID], "account recorded")
		assert.NotContains(t, u.Attributes, githubLoginAttr, "the login does not go into the token")

		u = signIn(octocatID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID, "the same account again")
		assert.Equal(t, 1, st.writes, "recorded once")
	})

	t.Run("without comments the account-based id, and nothing recorded", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{}, comments: posted}
		u := signIn(octocatID, "octocat")
		bindGithubAccount(u, "other-site", st)
		assert.Equal(t, octocatID, u.ID)
		assert.NotContains(t, u.Attributes, githubLoginAttr, "the login does not go into the token")
		assert.Zero(t, st.writes)
	})

	// a permanent block deletes the comments of the id, the block has to keep it from the next sign-in
	t.Run("a blocked login-based id without comments goes to the first account, with the block", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{}, comments: map[string]int{},
			blocked: map[string]bool{"site/" + octocatLoginID: true}}
		u := signIn(octocatID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID)
		assert.Equal(t, octocatID, st.accounts["site/"+octocatLoginID])
	})

	t.Run("another account under the same login keeps its own id", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{"site/" + octocatLoginID: octocatID}, comments: posted}
		u := signIn(otherAccountID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, otherAccountID, u.ID)
		assert.Equal(t, octocatID, st.accounts["site/"+octocatLoginID], "the record stays with the first account")
		assert.Zero(t, st.writes)
	})

	t.Run("an account recorded before keeps the login-based id without comments", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{"site/" + octocatLoginID: octocatID}, comments: map[string]int{}}
		u := signIn(octocatID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID)
	})

	t.Run("a refresh is left alone", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{"site/" + octocatLoginID: octocatID}, comments: posted}
		u := &token.User{ID: otherAccountID, Name: "octocat"}
		u.SetBoolAttr("blocked", false)
		bindGithubAccount(u, "site", st)
		assert.Equal(t, otherAccountID, u.ID)
		u = &token.User{ID: octocatLoginID, Name: "octocat"}
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID)
		assert.Zero(t, st.writes)
	})

	t.Run("another provider is left alone", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{}, comments: posted}
		u := &token.User{ID: "google_1234"}
		u.SetStrAttr(githubLoginAttr, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, "google_1234", u.ID)
		assert.Zero(t, st.writes)
	})

	t.Run("no numeric account id, the provider's login-based id", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{"site/" + octocatLoginID: octocatID}, comments: posted}
		u := signIn(octocatLoginID, "octocat")
		bindGithubAccount(u, "site", st)
		assert.Equal(t, octocatLoginID, u.ID)
		assert.Zero(t, st.writes, "nothing recorded without an account")
	})

	// when the store can't tell whose the login-based id is, nobody gets it
	for name, st := range map[string]*githubAccountsMock{
		"store read fails":  {accounts: map[string]string{}, comments: posted, readErr: errors.New("read failed")},
		"store count fails": {accounts: map[string]string{}, comments: posted, countErr: errors.New("count failed")},
		"store write fails": {accounts: map[string]string{}, comments: posted, writeErr: errors.New("unsupported detail")},
	} {
		t.Run(name, func(t *testing.T) {
			u := signIn(octocatID, "octocat")
			bindGithubAccount(u, "site", st)
			assert.Equal(t, octocatID, u.ID)
		})
	}

	t.Run("two accounts at once under one login, one gets the login-based id", func(t *testing.T) {
		st := &githubAccountsMock{accounts: map[string]string{}, comments: posted}
		ids := make([]string, 2)
		var wg sync.WaitGroup
		for i, account := range []string{octocatID, otherAccountID} {
			wg.Go(func() {
				u := signIn(account, "octocat")
				bindGithubAccount(u, "site", st)
				ids[i] = u.ID
			})
		}
		wg.Wait()
		assert.Equal(t, 1, st.writes, "one record")
		winner := slices.Index(ids, octocatLoginID)
		require.NotEqual(t, -1, winner, "one account has the login-based id, %v", ids)
		accounts := []string{octocatID, otherAccountID}
		assert.Equal(t, accounts[winner], st.accounts["site/"+octocatLoginID], "recorded for it")
		assert.Equal(t, accounts[1-winner], ids[1-winner], "the other keeps its own id")
	})
}

// TestServerApp_GithubAccount covers the GitHub provider as the server registers it and the account check
// in the claims updater, through the token service and the store of a running server
func TestServerApp_GithubAccount(t *testing.T) {
	app := startServerApp(t, func(o ServerCommand) ServerCommand {
		o.Admin.Shared.Admins = []string{octocatLoginID}
		return o
	})

	p, err := app.restSrv.Authenticator.Provider("github")
	require.NoError(t, err)
	gh, ok := p.Provider.(provider.Oauth2Handler)
	require.True(t, ok, "github is an oauth2 provider")
	assert.True(t, gh.GithubNumericID, "the user id is made from the numeric account id")
	assert.Equal(t, provider.UserAttributes{"login": githubLoginAttr}, gh.UserAttributes, "the login goes into an attribute")
	assert.Same(t, app.restSrv.Authenticator.AvatarProxy(), gh.AvatarSaver, "the picture is stored as for other providers")
	// the rest as the authenticator gives its own providers
	assert.Equal(t, strings.TrimSuffix(app.RemarkURL, "/"), gh.URL)
	assert.Same(t, app.restSrv.Authenticator.TokenService(), gh.JwtService)
	assert.Equal(t, authIssuer, gh.Issuer)
	require.NotNil(t, gh.AllowedRedirectHosts, "a provider without allowed hosts redirects anywhere")
	hosts, err := gh.AllowedRedirectHosts.Get()
	require.NoError(t, err)
	wantHosts, err := app.allowedRedirectHosts().Get()
	require.NoError(t, err)
	assert.Equal(t, wantHosts, hosts)

	// signIn makes the token of a sign-in as the GitHub provider asks the token service for it, and
	// returns the user of the token
	signIn := func(accountID string) token.User {
		t.Helper()
		u := token.User{ID: accountID, Name: "octocat"}
		u.SetStrAttr(githubLoginAttr, "octocat")
		tkn, tknErr := app.restSrv.Authenticator.TokenService().Token(token.Claims{
			RegisteredClaims: jwt.RegisteredClaims{Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))},
			User:             &u,
		})
		require.NoError(t, tknErr)
		claims, parseErr := app.restSrv.Authenticator.TokenService().Parse(tkn)
		require.NoError(t, parseErr)
		return *claims.User
	}

	recorded := func() string {
		t.Helper()
		account, getErr := app.dataService.GetUserGithubAccount("remark", octocatLoginID)
		require.NoError(t, getErr)
		return account
	}

	u := signIn(octocatID)
	assert.Equal(t, octocatID, u.ID, "a login-based id without comments is not given out")
	assert.NotContains(t, u.Attributes, githubLoginAttr, "and the login stays out of the token")
	assert.False(t, u.IsAdmin(), "nor its admin right")
	assert.Empty(t, recorded(), "and nothing is recorded")

	// a comment from before the ids were made from the account
	_, err = app.dataService.Create(store.Comment{Text: "earlier", User: store.User{ID: octocatLoginID, Name: "octocat"},
		Locator: store.Locator{SiteID: "remark", URL: "https://radio-t.com/blah"}})
	require.NoError(t, err)
	u = signIn(octocatID)
	assert.Equal(t, octocatLoginID, u.ID, "the login-based id with comments")
	assert.True(t, u.IsAdmin(), "with its admin right")
	assert.Equal(t, octocatID, recorded(), "goes to the account that signed in first")
	assert.Equal(t, octocatLoginID, signIn(octocatID).ID, "and stays with it")

	require.NoError(t, app.dataService.SetBlock("remark", octocatLoginID, true, time.Hour))
	other := signIn(otherAccountID)
	assert.Equal(t, otherAccountID, other.ID, "another account under the login keeps its own id")
	assert.False(t, other.IsAdmin(), "without the admin right of the earlier holder")
	assert.False(t, other.BoolAttr("blocked"), "and without the block")
	owner := signIn(octocatID)
	assert.True(t, owner.BoolAttr("blocked"), "the block stays with the earlier holder")

	// a deletion of the user's data keeps the record, as it keeps the block and the admin right of the id
	require.NoError(t, app.dataService.DeleteUser("remark", octocatLoginID, store.HardDelete))
	require.NoError(t, app.dataService.DeleteUserDetail("remark", octocatLoginID, engine.AllUserDetails))
	assert.Equal(t, octocatID, recorded())
	assert.Equal(t, otherAccountID, signIn(otherAccountID).ID, "another account still keeps its own id")
	assert.Equal(t, octocatLoginID, signIn(octocatID).ID, "and the earlier holder its login-based one")

	// a permanent block from before the ids were made from the account: the comments are deleted and
	// no account is recorded, and the block still holds whoever signs in first under the login
	blockedLoginID := githubLoginID("blocked")
	_, err = app.dataService.Create(store.Comment{Text: "spam", User: store.User{ID: blockedLoginID, Name: "blocked"},
		Locator: store.Locator{SiteID: "remark", URL: "https://radio-t.com/blah"}})
	require.NoError(t, err)
	require.NoError(t, app.dataService.SetBlock("remark", blockedLoginID, true, 0))
	require.NoError(t, app.dataService.DeleteUser("remark", blockedLoginID, store.SoftDelete))
	blocked := token.User{ID: otherAccountID, Name: "blocked"}
	blocked.SetStrAttr(githubLoginAttr, "blocked")
	tkn, err := app.restSrv.Authenticator.TokenService().Token(token.Claims{
		RegisteredClaims: jwt.RegisteredClaims{Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))},
		User:             &blocked,
	})
	require.NoError(t, err)
	claims, err := app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.Equal(t, blockedLoginID, claims.User.ID, "the blocked login-based id")
	assert.True(t, claims.User.BoolAttr("blocked"), "with its block")

	// a login whose only comment is held for premoderation: the comment is the owner's, held or not
	heldLoginID := githubLoginID("heldonly")
	_, err = app.dataService.Create(store.Comment{Text: "held", User: store.User{ID: heldLoginID, Name: "heldonly"},
		Locator: store.Locator{SiteID: "remark", URL: "https://radio-t.com/blah"}, PendingApproval: true})
	require.NoError(t, err)
	held := token.User{ID: otherAccountID, Name: "heldonly"}
	held.SetStrAttr(githubLoginAttr, "heldonly")
	tkn, err = app.restSrv.Authenticator.TokenService().Token(token.Claims{
		RegisteredClaims: jwt.RegisteredClaims{Audience: jwt.ClaimStrings{"remark"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))},
		User:             &held,
	})
	require.NoError(t, err)
	claims, err = app.restSrv.Authenticator.TokenService().Parse(tkn)
	require.NoError(t, err)
	assert.Equal(t, heldLoginID, claims.User.ID, "the login-based id whose only comment is held")
}

func TestServerCommand_checkGithubAccountSupport(t *testing.T) {
	unsupported := errors.New(`unsupported detail "github_account"`)
	tbl := []struct {
		name      string
		github    bool
		readErr   error
		wantErr   bool
		wantReads bool
	}{
		{name: "remote store without the detail", github: true, readErr: unsupported, wantErr: true, wantReads: true},
		{name: "remote store with the detail", github: true, wantReads: true},
		{name: "remote store out of reach", github: true, readErr: errors.New("remote call failed"), wantReads: true},
		{name: "github sign-in off", readErr: unsupported},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			cmd := ServerCommand{}
			cmd.Sites = []string{"remark"}
			if tt.github {
				cmd.Auth.Github.CID, cmd.Auth.Github.CSEC = "cid", "csec"
			}
			remote := &engine.InterfaceMock{UserDetailFunc: func(req engine.UserDetailRequest) ([]engine.UserDetailEntry, error) {
				assert.Equal(t, engine.UserGithubAccount, req.Detail)
				assert.Equal(t, "remark", req.Locator.SiteID)
				return nil, tt.readErr
			}}
			err := cmd.checkGithubAccountSupport(remote)
			if tt.wantErr {
				require.ErrorContains(t, err, "update the remote store before Remark42")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantReads, len(remote.UserDetailCalls()) > 0, "the store is read only for github sign-in")
		})
	}
}

// TestServerApp_RefusesRemoteStoreWithoutGithubAccount starts the server against a remote store that answers
// as one written before the github_account detail does
func TestServerApp_RefusesRemoteStoreWithoutGithubAccount(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := struct {
			Method string `json:"method"`
		}{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "store.user_detail" {
			_, _ = w.Write([]byte(`{"error":"unsupported detail \"github_account\""}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":null}`))
	}))
	defer ts.Close()
	defer http.DefaultClient.CloseIdleConnections()

	tmp := t.TempDir()
	opts := ServerCommand{}
	parseCmd(t, &opts, "https://demo.remark42.com", "--admin-passwd=password", "--cache.type=none",
		"--store.type=rpc", "--store.rpc.api="+ts.URL, "--port="+strconv.Itoa(chooseUnusedPort(t)), "--avatar.fs.path="+tmp)
	opts.BackupLocation, opts.Image.FS.Path = tmp, tmp

	opts.Auth.Github.CSEC, opts.Auth.Github.CID = "csec", "cid"
	_, err := opts.newServerApp(context.Background())
	require.ErrorContains(t, err, `does not support the "github_account" user detail`)
}
