package cmd

import (
	"cmp"
	"crypto/md5"  //nolint:gosec // the hash gravatar looks pictures up by, not for security
	"crypto/sha1" //nolint:gosec // used only for stable ID hashing, not for security
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/provider"
	"github.com/go-pkgz/auth/v2/token"
	log "github.com/go-pkgz/lgr"
	"golang.org/x/oauth2"
)

var reservedCustomProviderNames = []string{
	"email", "anonymous", "google", "github", "facebook", "yandex", "twitter",
	"microsoft", "patreon", "discord", "telegram", "dev", "apple",
}

var validCustomProviderName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// customProviderSourceID returns the value identifying a user at the custom OAuth2 provider: what
// the user info holds in the configured id field, or the email when it holds nothing there, which
// keeps the ids of users of a provider set up without an id field. With neither it returns an empty
// string. A name or a picture never stands in: its owner can change it and two users can have the
// same one, so a user identified by it is whoever claims that value. An email identifies a user
// only as well as the provider checks it, so its use is logged. Only a string with something in it
// is an email: false, 0 or [] sent for a missing one would be the id of every account without one.
// raw is the user info as the provider sent it and data the same decoded. An id sent as a whole
// number too large for a float64 to hold exactly is taken from raw, with all its digits.
func customProviderSourceID(data provider.UserData, raw []byte, cfg CustomAuthGroup) string {
	if id := cmp.Or(customProviderLargeInt(raw, cfg.IDField), data.Value(cfg.IDField)); id != "" {
		return id
	}
	email, _ := data[cfg.EmailField].(string)
	if strings.TrimSpace(email) == "" {
		return ""
	}
	// no advice to set the id field here: a user identified by the email gets a new id when it is set
	log.Printf("[WARN] custom oauth provider returned no value in the id field %q, user identified by the email field %q",
		cfg.IDField, cfg.EmailField)
	return email
}

// maxExactFloatInt is 2^53: every whole number up to it, of either sign, is a float64 of its own,
// and above it several share one
var maxExactFloatInt = new(big.Int).Lsh(big.NewInt(1), 53)

// customProviderLargeInt returns the digits of a top-level field of the user info when the provider
// sent it as a whole number beyond 2^53, and an empty string for anything else. The user info is
// decoded with numbers as float64, where such numbers lose their last digits, so that adjacent
// ids of different users read as one. A number within the exact range is left to the decoded value,
// formatted as it always was, 1345027 as "1.345027e+06": users keep the id that format gave them.
func customProviderLargeInt(raw []byte, field string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ""
	}
	// only a plain integer literal parses here, a string comes with its quotes
	n, ok := new(big.Int).SetString(string(fields[field]), 10)
	if !ok || n.CmpAbs(maxExactFloatInt) <= 0 {
		return ""
	}
	return n.String()
}

// customProviderUser maps the user info of the custom OAuth2 provider to a user: raw is what the
// provider sent and data the same decoded. The id is the provider name and the sha1 of the value
// identifying the user at the provider. That value is always hashed, also when it looks like a sha1
// digest already: token.HashID returns such a value as it is, and a user whose identifier at the
// provider spells the hash of another user's would get that user's id.
//
// User info with neither a value in the id field nor an email gives a user without an id, whom
// customAvatarSaver refuses to sign in.
//
// With cfg.Gravatar set, a user without a picture gets the address of the Gravatar one for their
// email. Nothing is requested here: customAvatarSaver fetches it with the sign-in, and a user whose
// email has no Gravatar picture gets an identicon from there.
func customProviderUser(name string, data provider.UserData, raw []byte, cfg CustomAuthGroup) token.User {
	sourceID := customProviderSourceID(data, raw, cfg)
	if sourceID == "" {
		log.Printf("[WARN] custom oauth provider returned no value in the id field %q and no email in %q, sign-in refused: "+
			"set AUTH_CUSTOM_ID_FIELD to the user info field that identifies a user", cfg.IDField, cfg.EmailField)
		return token.User{}
	}
	hashID := fmt.Sprintf("%x", sha1.Sum([]byte(sourceID))) //nolint:gosec // stable id, not a secret
	user := token.User{
		ID:      name + "_" + hashID,
		Name:    data.Value(cfg.NameField),
		Picture: data.Value(cfg.PictureField),
		Email:   data.Value(cfg.EmailField),
	}
	if user.Name == "" {
		user.Name = "noname_" + hashID[:4]
	}
	if cfg.Gravatar && user.Picture == "" && strings.Contains(user.Email, "@") {
		user.Picture = gravatarURL(user.Email)
	}
	return user
}

// gravatarAvatarURL is where Gravatar serves the picture of an email, under the hash of the email
const gravatarAvatarURL = "https://www.gravatar.com/avatar/"

// gravatarURL returns the address of the Gravatar picture of email, found by the md5 of the trimmed,
// lower-cased address. d=404 makes Gravatar answer 404 for an address without a picture instead of
// sending its default image
func gravatarURL(email string) string {
	hash := md5.Sum([]byte(strings.ToLower(strings.TrimSpace(email)))) //nolint:gosec // the hash Gravatar looks pictures up by
	return fmt.Sprintf("%s%x?d=404&s=80", gravatarAvatarURL, hash)
}

func (c CustomAuthGroup) isConfigured() bool {
	return c.Name != "" || c.CID != "" || c.CSEC != "" || c.AuthURL != "" || c.TokenURL != "" || c.InfoURL != "" ||
		len(c.Scopes) > 0 || c.IDField != "sub" || c.NameField != "name" || c.PictureField != "picture" || c.EmailField != "email" ||
		c.Gravatar
}

func (c CustomAuthGroup) missingRequired() []string {
	missing := []string{}
	for _, f := range []struct{ value, env string }{
		{c.Name, "AUTH_CUSTOM_NAME"}, {c.CID, "AUTH_CUSTOM_CID"}, {c.CSEC, "AUTH_CUSTOM_CSEC"},
		{c.AuthURL, "AUTH_CUSTOM_AUTH_URL"}, {c.TokenURL, "AUTH_CUSTOM_TOKEN_URL"}, {c.InfoURL, "AUTH_CUSTOM_INFO_URL"},
	} {
		if f.value == "" {
			missing = append(missing, f.env)
		}
	}
	return missing
}

// addCustomProvider registers the OAuth2 provider an operator describes with AUTH_CUSTOM_*
func (s *ServerCommand) addCustomProvider(authenticator *auth.Service) error {
	missing := s.Auth.Custom.missingRequired()
	if len(missing) > 0 {
		return fmt.Errorf("custom oauth provider configuration is incomplete, missing: %s", strings.Join(missing, ", "))
	}

	customName := strings.ToLower(strings.TrimSpace(s.Auth.Custom.Name))
	if !validCustomProviderName.MatchString(customName) {
		return fmt.Errorf("custom oauth provider name %q is invalid, expected pattern %q", customName, validCustomProviderName.String())
	}
	if slices.Contains(reservedCustomProviderNames, customName) {
		return fmt.Errorf("custom oauth provider name %q is reserved", customName)
	}

	// registered as a handler of our own making and not with AddCustomProvider, which gives the provider the
	// avatar proxy as it is: the proxy requests any address the user info names as the picture
	params := s.providerParams(authenticator, s.Auth.Custom.CID, s.Auth.Custom.CSEC)
	params.AvatarSaver = customAvatarSaver{proxy: authenticator.AvatarProxy()}
	authenticator.AddCustomHandler(provider.NewCustom(customName, params, provider.CustomHandlerOpt{
		Endpoint: oauth2.Endpoint{
			AuthURL:  s.Auth.Custom.AuthURL,
			TokenURL: s.Auth.Custom.TokenURL,
		},
		InfoURL: s.Auth.Custom.InfoURL,
		Scopes:  s.Auth.Custom.Scopes,
		MapUserFn: func(data provider.UserData, raw []byte) token.User {
			return customProviderUser(customName, data, raw, s.Auth.Custom)
		},
	}))
	return nil
}
