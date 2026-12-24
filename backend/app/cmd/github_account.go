package cmd

import (
	"crypto/sha1" //nolint:gosec // the login-based id is the provider's own sha1 hash, kept as it is
	"fmt"
	"hash/fnv"
	"strings"
	"sync"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"

	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/engine"
)

// githubLoginAttr is the user attribute the GitHub provider puts the login into at a sign-in. It is
// removed from the user before the token is made
const githubLoginAttr = "github_login"

// githubLoginID returns the user ID the GitHub provider makes from a login, the ID GitHub users had
// before it was made from the account. GitHub gives a login free to anyone once its holder renames or
// deletes the account, so such an ID alone would pass to the next holder of the name
func githubLoginID(login string) string {
	return "github_" + token.HashID(sha1.New(), login) //nolint:gosec // see the import
}

// githubAccountStore keeps, per site, which GitHub account a login-based user ID belongs to, and tells
// whether a user has comments or is blocked
type githubAccountStore interface {
	GetUserGithubAccount(siteID, userID string) (string, error)
	SetUserGithubAccount(siteID, userID, value string) (string, error)
	UserCount(siteID, userID string, user store.User) (int, error)
	IsBlocked(siteID, userID string) bool
}

// githubClaims keeps two sign-ins from recording different accounts for one login-based ID. A login takes
// one of the locks by its hash, so a slow store holds up only the sign-ins that share that lock
var githubClaims [64]sync.Mutex

// githubClaim returns the lock of a login-based ID on a site
func githubClaim(siteID, loginID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(siteID + "/" + loginID))
	return &githubClaims[h.Sum32()%uint32(len(githubClaims))]
}

// bindGithubAccount gives a GitHub user at a sign-in the login-based ID that has comments on the site, or a
// block, from before the ID was made from the account. The provider makes the user ID from the numeric
// account ID, which GitHub never gives to another account, and puts the login into an attribute. The first
// sign-in of such a login-based ID records the account it belongs to and keeps that ID, so the user keeps
// their comments, rights and block; another account signing in later under the same login keeps the ID made
// from its own account. A permanent block deletes the comments, so the block alone has to count. A
// login-based ID without comments, block or record is left alone, and so is everyone when the store fails:
// they sign in under the account-based ID, and the log says why
func bindGithubAccount(u *token.User, siteID string, st githubAccountStore) {
	login := u.StrAttr(githubLoginAttr)
	if login == "" || !strings.HasPrefix(u.ID, "github_") {
		return // not a GitHub sign-in: a refreshed token has no login attribute
	}
	delete(u.Attributes, githubLoginAttr)

	accountID, loginID := u.ID, githubLoginID(login)
	if accountID == loginID {
		return // GitHub sent no account number, and the provider made the ID from the login
	}
	claim := githubClaim(siteID, loginID)
	claim.Lock()
	defer claim.Unlock()
	bound, err := st.GetUserGithubAccount(siteID, loginID)
	if err != nil {
		log.Printf("[WARN] can't read the github account of %s on %s, signed in as %s: %v", loginID, siteID, accountID, err)
		return
	}
	switch bound {
	case accountID:
		u.ID = loginID
		return
	case "":
	default:
		return // the login belongs to another account now
	}
	// counted as the owner of the login-based ID counts them, so a comment held for premoderation counts as well
	count, err := st.UserCount(siteID, loginID, store.User{ID: loginID})
	if err != nil {
		log.Printf("[WARN] can't count the comments of %s on %s, signed in as %s: %v", loginID, siteID, accountID, err)
		return
	}
	if count == 0 && !st.IsBlocked(siteID, loginID) {
		return
	}
	if _, err = st.SetUserGithubAccount(siteID, loginID, accountID); err != nil {
		log.Printf("[WARN] can't record the github account of %s on %s, signed in as %s: %v", loginID, siteID, accountID, err)
		return
	}
	u.ID = loginID
}

// checkGithubAccountSupport refuses to start when GitHub sign-in is on and the remote store reports the
// github_account user detail unsupported, as remote stores written before the detail do. Such a store would
// fail the account check at every sign-in, so every GitHub user would lose their login-based ID. A store that
// can't be reached now is left to the requests that need it, as for every other remote call
func (s *ServerCommand) checkGithubAccountSupport(remote engine.Interface) error {
	if s.Auth.Github.CID == "" || s.Auth.Github.CSEC == "" || len(s.Sites) == 0 {
		return nil
	}
	_, err := remote.UserDetail(engine.UserDetailRequest{Locator: store.Locator{SiteID: s.Sites[0]},
		UserID: "github_account_check", Detail: engine.UserGithubAccount})
	switch {
	case err == nil:
		return nil
	case strings.Contains(err.Error(), "unsupported detail"): // both the go and other remote stores word it so
		return fmt.Errorf("the remote store does not support the %q user detail, which GitHub sign-in needs; "+
			"update the remote store before Remark42: %w", engine.UserGithubAccount, err)
	default:
		log.Printf("[WARN] can't check the remote store for the %q user detail: %v", engine.UserGithubAccount, err)
		return nil
	}
}

// addGithubProvider registers sign-in with GitHub. The user ID is made from the numeric account ID and the login goes
// into an attribute, for bindGithubAccount
func (s *ServerCommand) addGithubProvider(authenticator *auth.Service) {
	params := s.providerParams(authenticator, s.Auth.Github.CID, s.Auth.Github.CSEC)
	params.UserAttributes = provider.UserAttributes{"login": githubLoginAttr}
	params.GithubNumericID = true
	authenticator.AddCustomHandler(provider.NewGithub(params))
}
