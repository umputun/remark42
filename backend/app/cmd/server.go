package cmd

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-pkgz/jrpc"
	"github.com/go-pkgz/lcw/v2/eventbus"
	log "github.com/go-pkgz/lgr"
	bolt "go.etcd.io/bbolt"

	"github.com/go-pkgz/auth/v2"
	"github.com/go-pkgz/auth/v2/avatar"
	"github.com/go-pkgz/auth/v2/provider"
	cache "github.com/go-pkgz/lcw/v2"

	"github.com/umputun/remark42/backend/app/migrator"
	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/rest/api"
	"github.com/umputun/remark42/backend/app/rest/proxy"
	"github.com/umputun/remark42/backend/app/safehttp"
	"github.com/umputun/remark42/backend/app/store"
	"github.com/umputun/remark42/backend/app/store/admin"
	"github.com/umputun/remark42/backend/app/store/engine"
	"github.com/umputun/remark42/backend/app/store/image"
	"github.com/umputun/remark42/backend/app/store/service"
)

//go:embed web
var webFS embed.FS

// ServerCommand with command line flags and env
type ServerCommand struct {
	Store      StoreGroup      `group:"store" namespace:"store" env-namespace:"STORE"`
	Avatar     AvatarGroup     `group:"avatar" namespace:"avatar" env-namespace:"AVATAR"`
	Cache      CacheGroup      `group:"cache" namespace:"cache" env-namespace:"CACHE"`
	Admin      AdminGroup      `group:"admin" namespace:"admin" env-namespace:"ADMIN"`
	Notify     NotifyGroup     `group:"notify" namespace:"notify" env-namespace:"NOTIFY"`
	SMTP       SMTPGroup       `group:"smtp" namespace:"smtp" env-namespace:"SMTP"`
	Telegram   TelegramGroup   `group:"telegram" namespace:"telegram" env-namespace:"TELEGRAM"`
	Image      ImageGroup      `group:"image" namespace:"image" env-namespace:"IMAGE"`
	SSL        SSLGroup        `group:"ssl" namespace:"ssl" env-namespace:"SSL"`
	ImageProxy ImageProxyGroup `group:"image-proxy" namespace:"image-proxy" env-namespace:"IMAGE_PROXY"`

	Sites                      []string      `long:"site" env:"SITE" default:"remark" description:"site names" env-delim:","`
	AnonymousVote              bool          `long:"anon-vote" env:"ANON_VOTE" description:"enable anonymous votes (works only with VOTES_IP enabled)"`
	AdminPasswd                string        `long:"admin-passwd" env:"ADMIN_PASSWD" default:"" description:"admin basic auth password"`
	BackupLocation             string        `long:"backup" env:"BACKUP_PATH" default:"./var/backup" description:"backups location"`
	MaxBackupFiles             int           `long:"max-back" env:"MAX_BACKUP_FILES" default:"10" description:"max backups to keep"`
	LegacyImageProxy           bool          `long:"img-proxy" env:"IMG_PROXY" description:"[deprecated, use image-proxy.http2https] enable image proxy"`
	MinCommentSize             int           `long:"min-comment" env:"MIN_COMMENT_SIZE" default:"0" description:"min comment size"`
	MaxCommentSize             int           `long:"max-comment" env:"MAX_COMMENT_SIZE" default:"2048" description:"max comment size"`
	MaxVotes                   int           `long:"max-votes" env:"MAX_VOTES" default:"-1" description:"maximum number of votes per comment"`
	RestrictVoteIP             bool          `long:"votes-ip" env:"VOTES_IP" description:"restrict votes from the same ip"`
	DurationVoteIP             time.Duration `long:"votes-ip-time" env:"VOTES_IP_TIME" default:"5m" description:"same ip vote duration"`
	LowScore                   int           `long:"low-score" env:"LOW_SCORE" default:"-5" description:"low score threshold"`
	CriticalScore              int           `long:"critical-score" env:"CRITICAL_SCORE" default:"-10" description:"critical score threshold"`
	PositiveScore              bool          `long:"positive-score" env:"POSITIVE_SCORE" description:"enable positive score only"`
	ReadOnlyAge                int           `long:"read-age" env:"READONLY_AGE" default:"0" description:"read-only age of comments, days"`
	EditDuration               time.Duration `long:"edit-time" env:"EDIT_TIME" default:"5m" description:"how long the author can edit or delete a comment; 0 disables both and staged image cleanup"`
	AdminEdit                  bool          `long:"admin-edit" env:"ADMIN_EDIT" description:"let admins edit and delete their own comments at any time, with edit-time 0 too"`
	Port                       int           `long:"port" env:"REMARK_PORT" default:"8080" description:"port"`
	Address                    string        `long:"address" env:"REMARK_ADDRESS" default:"" description:"listening address"`
	WebRoot                    string        `long:"web-root" env:"REMARK_WEB_ROOT" default:"./web" description:"web root directory"`
	UpdateLimit                float64       `long:"update-limit" env:"UPDATE_LIMIT" default:"0.5" description:"updates/sec limit"`
	TrustedProxies             []string      `long:"trusted-proxy" env:"TRUSTED_PROXY" description:"reverse-proxy networks (CIDR or IP) trusted to set the client IP; if unset, trusted from any client (see docs)" env-delim:","`
	RestrictedWords            []string      `long:"restricted-words" env:"RESTRICTED_WORDS" description:"words prohibited to use in comments" env-delim:","`
	RestrictedWordsFile        string        `long:"restricted-words-file" env:"RESTRICTED_WORDS_FILE" description:"file with words prohibited to use in comments, one per line, re-read on change"`
	RestrictedNames            []string      `long:"restricted-names" env:"RESTRICTED_NAMES" description:"names prohibited to use by user" env-delim:","`
	EnableEmoji                bool          `long:"emoji" env:"EMOJI" description:"enable emoji"`
	SimpleView                 bool          `long:"simple-view" env:"SIMPLE_VIEW" description:"minimal comment editor mode"`
	ProxyCORS                  bool          `long:"proxy-cors" env:"PROXY_CORS" description:"disable internal CORS and delegate it to proxy"`
	AllowedHosts               []string      `long:"allowed-hosts" env:"ALLOWED_HOSTS" description:"limit hosts/sources allowed to embed comments via CSP 'frame-ancestors'" env-delim:","`
	SubscribersOnly            bool          `long:"subscribers-only" env:"SUBSCRIBERS_ONLY" description:"enable commenting only for Patreon subscribers"`
	DisableSignature           bool          `long:"disable-signature" env:"DISABLE_SIGNATURE" description:"disable server signature in headers"`
	DisableFancyTextFormatting bool          `long:"disable-fancy-text-formatting" env:"DISABLE_FANCY_TEXT_FORMATTING" description:"disable fancy comments text formatting (replacement of quotes, dashes, fractions, etc)"`

	Auth struct {
		TTL struct {
			JWT    time.Duration `long:"jwt" env:"JWT" default:"5m" description:"JWT TTL"`
			Cookie time.Duration `long:"cookie" env:"COOKIE" default:"200h" description:"auth cookie TTL"`
		} `group:"ttl" namespace:"ttl" env-namespace:"TTL"`

		SendJWTHeader bool   `long:"send-jwt-header" env:"SEND_JWT_HEADER" description:"also send JWT in a response header script can read; server-set cookies are still sent, and a widget embedded on another host keeps its session without it (note: increases vulnerability to XSS attacks)"`
		SameSite      string `long:"same-site" env:"SAME_SITE" description:"set same site policy for cookies" choice:"default" choice:"none" choice:"lax" choice:"strict" default:"default"` // nolint

		Apple     AppleGroup         `group:"apple" namespace:"apple" env-namespace:"APPLE" description:"Apple OAuth"`
		Google    AuthGroup          `group:"google" namespace:"google" env-namespace:"GOOGLE" description:"Google OAuth"`
		Github    AuthGroup          `group:"github" namespace:"github" env-namespace:"GITHUB" description:"Github OAuth"`
		Facebook  AuthGroup          `group:"facebook" namespace:"facebook" env-namespace:"FACEBOOK" description:"Facebook OAuth"`
		Microsoft MicrosoftAuthGroup `group:"microsoft" namespace:"microsoft" env-namespace:"MICROSOFT" description:"Microsoft OAuth"`
		Yandex    AuthGroup          `group:"yandex" namespace:"yandex" env-namespace:"YANDEX" description:"Yandex OAuth"`
		Twitter   AuthGroup          `group:"twitter" namespace:"twitter" env-namespace:"TWITTER" description:"X (Twitter) OAuth"`
		Patreon   AuthGroup          `group:"patreon" namespace:"patreon" env-namespace:"PATREON" description:"Patreon OAuth"`
		Discord   AuthGroup          `group:"discord" namespace:"discord" env-namespace:"DISCORD" description:"Discord OAuth"`
		Custom    CustomAuthGroup    `group:"custom" namespace:"custom" env-namespace:"CUSTOM" description:"Custom OAuth2 provider"`
		Telegram  bool               `long:"telegram" env:"TELEGRAM" description:"Enable Telegram auth (using token from telegram.token)"`
		Dev       bool               `long:"dev" env:"DEV" description:"enable dev (local) oauth2"`
		Anonymous bool               `long:"anon" env:"ANON" description:"enable anonymous login"`
		Email     struct {
			Enable       bool          `long:"enable" env:"ENABLE" description:"enable auth via email"`
			From         string        `long:"from" env:"FROM" description:"from email address, required for email login"`
			Subject      string        `long:"subj" env:"SUBJ" default:"remark42 confirmation" description:"email's subject"`
			ContentType  string        `long:"content-type" env:"CONTENT_TYPE" default:"text/html" description:"content type"`
			Host         string        `long:"host" env:"HOST" description:"[deprecated, use --smtp.host] SMTP host"`
			Port         int           `long:"port" env:"PORT" description:"[deprecated, use --smtp.port] SMTP port"`
			SMTPPassword string        `long:"passwd" env:"PASSWD" description:"[deprecated, use --smtp.password] SMTP password"`
			SMTPUserName string        `long:"user" env:"USER" description:"[deprecated, use --smtp.username] SMTP user name"`
			TLS          bool          `long:"tls" env:"TLS" description:"[deprecated, use --smtp.tls] enable TLS"`
			TimeOut      time.Duration `long:"timeout" env:"TIMEOUT" default:"10s" description:"[deprecated, use --smtp.timeout] SMTP TCP connection timeout"`
			MsgTemplate  string        `long:"template" env:"TEMPLATE" description:"[deprecated] message template file" default:"email_confirmation_login.html.tmpl"`
		} `group:"email" namespace:"email" env-namespace:"EMAIL"`
	} `group:"auth" namespace:"auth" env-namespace:"AUTH"`

	Premoderation string `long:"premoderation" env:"PREMODERATION" default:"links" description:"use comments premoderation. Possible values: 'none', 'first', 'all', 'links'"`

	CommonOpts
}

// ImageProxyGroup defines options group for image proxy
type ImageProxyGroup struct {
	HTTP2HTTPS    bool `long:"http2https" env:"HTTP2HTTPS" description:"enable HTTP->HTTPS proxy, no effect when remark url is http"`
	CacheExternal bool `long:"cache-external" env:"CACHE_EXTERNAL" description:"proxy external images, store the ones posted comments show"`
}

// AppleGroup defines options for Apple auth params
type AppleGroup struct {
	CID                string `long:"cid" env:"CID" description:"Apple client ID (App ID or Services ID)"`
	TID                string `long:"tid" env:"TID" description:"Apple Team ID"`
	KID                string `long:"kid" env:"KID" description:"Private key ID"`
	PrivateKeyFilePath string `long:"private-key-filepath" env:"PRIVATE_KEY_FILEPATH" description:"Private key file location" default:"/srv/var/apple.p8"`
}

// AuthGroup defines options group for auth params
type AuthGroup struct {
	CID  string `long:"cid" env:"CID" description:"OAuth client ID"`
	CSEC string `long:"csec" env:"CSEC" description:"OAuth client secret"`
}

// MicrosoftAuthGroup defines options group for Microsoft auth params
type MicrosoftAuthGroup struct {
	CID    string `long:"cid" env:"CID" description:"OAuth client ID"`
	CSEC   string `long:"csec" env:"CSEC" description:"OAuth client secret"`
	Tenant string `long:"tenant" env:"TENANT" description:"Azure AD tenant ID, domain, or 'common' (default)" default:"common"`
}

// CustomAuthGroup defines options group for custom OAuth2 provider params
type CustomAuthGroup struct {
	Name         string   `long:"name" env:"NAME" description:"custom provider name used in auth route"`
	CID          string   `long:"cid" env:"CID" description:"OAuth client ID"`
	CSEC         string   `long:"csec" env:"CSEC" description:"OAuth client secret"`
	AuthURL      string   `long:"auth-url" env:"AUTH_URL" description:"OAuth authorization endpoint"`
	TokenURL     string   `long:"token-url" env:"TOKEN_URL" description:"OAuth token endpoint"`
	InfoURL      string   `long:"info-url" env:"INFO_URL" description:"OAuth user info endpoint"`
	Scopes       []string `long:"scopes" env:"SCOPES" env-delim:"," description:"OAuth scopes"`
	IDField      string   `long:"id-field" env:"ID_FIELD" default:"sub" description:"user info field used as unique id"`
	NameField    string   `long:"name-field" env:"NAME_FIELD" default:"name" description:"user info field used as display name"`
	PictureField string   `long:"picture-field" env:"PICTURE_FIELD" default:"picture" description:"user info field used as avatar url"`
	EmailField   string   `long:"email-field" env:"EMAIL_FIELD" default:"email" description:"user info field used as email"`
	Gravatar     bool     `long:"gravatar" env:"GRAVATAR" description:"use the email's Gravatar picture when the provider returns no picture"`
}

// StoreGroup defines options group for store params
type StoreGroup struct {
	Type string `long:"type" env:"TYPE" description:"type of storage" choice:"bolt" choice:"rpc" default:"bolt"` // nolint
	Bolt struct {
		Path    string        `long:"path" env:"PATH" default:"./var" description:"parent directory for the bolt files"`
		Timeout time.Duration `long:"timeout" env:"TIMEOUT" default:"30s" description:"bolt timeout"`
	} `group:"bolt" namespace:"bolt" env-namespace:"BOLT"`
	RPC RPCGroup `group:"rpc" namespace:"rpc" env-namespace:"RPC"`
}

// ImageGroup defines options group for store pictures
type ImageGroup struct {
	Type string `long:"type" env:"TYPE" description:"type of storage" choice:"fs" choice:"bolt" choice:"rpc" default:"fs"` // nolint
	FS   struct {
		Path       string `long:"path" env:"PATH" default:"./var/pictures" description:"images location"`
		Staging    string `long:"staging" env:"STAGING" default:"./var/pictures.staging" description:"staging location"`
		Partitions int    `long:"partitions" env:"PARTITIONS" default:"100" description:"partitions (subdirs)"`
	} `group:"fs" namespace:"fs" env-namespace:"FS"`
	Bolt struct {
		File string `long:"file" env:"FILE" default:"./var/pictures.db" description:"images bolt file location"`
	} `group:"bolt" namespace:"bolt" env-namespace:"BOLT"`
	Disable           bool     `long:"disable" env:"DISABLE" description:"disable image uploads and strip images from new and edited comments"`
	HotlinkProtection bool     `long:"hotlink-protection" env:"HOTLINK_PROTECTION" description:"refuse uploaded images to web pages on hosts other than the REMARK_URL host and ALLOWED_HOSTS"`
	MaxSize           int      `long:"max-size" env:"MAX_SIZE" default:"5000000" description:"max size of image file"`
	ResizeWidth       int      `long:"resize-width" env:"RESIZE_WIDTH" default:"2400" description:"width of a resized image"`
	ResizeHeight      int      `long:"resize-height" env:"RESIZE_HEIGHT" default:"900" description:"height of a resized image"`
	RPC               RPCGroup `group:"rpc" namespace:"rpc" env-namespace:"RPC"`
}

// AvatarGroup defines options group for avatar params
type AvatarGroup struct {
	Type string `long:"type" env:"TYPE" description:"type of avatar storage" choice:"fs" choice:"bolt" choice:"uri" default:"fs"` //nolint
	FS   struct {
		Path string `long:"path" env:"PATH" default:"./var/avatars" description:"avatars location"`
	} `group:"fs" namespace:"fs" env-namespace:"FS"`
	Bolt struct {
		File string `long:"file" env:"FILE" default:"./var/avatars.db" description:"avatars bolt file location"`
	} `group:"bolt" namespace:"bolt" env-namespace:"BOLT"`
	URI    string `long:"uri" env:"URI" default:"./var/avatars" description:"avatars store URI"`
	RszLmt int    `long:"rsz-lmt" env:"RESIZE" default:"0" description:"max avatar width and height in pixels; larger avatars are scaled down on save, keeping the aspect ratio"`
}

// identiconSize is the width and height in pixels of the avatar generated for a user without a picture,
// twice the 24px comment avatar, which keeps its blocks sharp at device pixel ratios 1 and 2
const identiconSize = 48

// CacheGroup defines options group for cache params
type CacheGroup struct {
	Type      string `long:"type" env:"TYPE" description:"type of cache" choice:"redis_pub_sub" choice:"mem" choice:"none" default:"mem"` // nolint
	RedisAddr string `long:"redis_addr" env:"REDIS_ADDR" default:"127.0.0.1:6379" description:"address of Redis PubSub instance, turn redis_pub_sub cache on for distributed cache"`
	Max       struct {
		Items int   `long:"items" env:"ITEMS" default:"1000" description:"max cached items"`
		Value int   `long:"value" env:"VALUE" default:"0" description:"max size of the cached value, 0 - unlimited"`
		Size  int64 `long:"size" env:"SIZE" default:"50000000" description:"max size of total cache"`
	} `group:"max" namespace:"max" env-namespace:"MAX"`
}

// AdminGroup defines options group for admin params
type AdminGroup struct {
	Type   string `long:"type" env:"TYPE" description:"type of admin store" choice:"shared" choice:"rpc" default:"shared"` //nolint
	Shared struct {
		Admins []string `long:"id" env:"ID" description:"admin(s) ids" env-delim:","`
		Email  []string `long:"email" env:"EMAIL" description:"admin emails" env-delim:","`
	} `group:"shared" namespace:"shared" env-namespace:"SHARED"`
	RPC AdminRPCGroup `group:"rpc" namespace:"rpc" env-namespace:"RPC"`
}

// TelegramGroup defines token for Telegram used in notify and auth modules
type TelegramGroup struct {
	Token   string        `long:"token" env:"TOKEN" description:"telegram token (used for auth and telegram notifications)"`
	Timeout time.Duration `long:"timeout" env:"TIMEOUT" default:"5s" description:"telegram timeout"`
	APIURL  string        `long:"api-url" env:"API_URL" description:"telegram bot api base url, for a proxy or a test double; the public api when unset"`
}

// SMTPGroup defines options for SMTP server connection, used in auth and notify modules
type SMTPGroup struct {
	Host               string        `long:"host" env:"HOST" description:"SMTP host"`
	Port               int           `long:"port" env:"PORT" description:"SMTP port"`
	HELOHost           string        `long:"helo_host" env:"HELO_HOST" description:"SMTP HELO/EHLO hostname"`
	Username           string        `long:"username" env:"USERNAME" description:"SMTP user name"`
	Password           string        `long:"password" env:"PASSWORD" description:"SMTP password"`
	TLS                bool          `long:"tls" env:"TLS" description:"enable TLS"`
	InsecureSkipVerify bool          `long:"insecure_skip_verify" env:"INSECURE_SKIP_VERIFY" description:"skip certificate verification"`
	LoginAuth          bool          `long:"login_auth" env:"LOGIN_AUTH" description:"enable LOGIN auth instead of PLAIN"`
	StartTLS           bool          `long:"starttls" env:"STARTTLS" description:"enable StartTLS"`
	TimeOut            time.Duration `long:"timeout" env:"TIMEOUT" default:"10s" description:"SMTP TCP connection timeout"`
}

// NotifyGroup defines options for notification
type NotifyGroup struct {
	Type      []string `long:"type" env:"TYPE" description:"[deprecated, use user and admin types instead] types of notifications" choice:"none" choice:"telegram" choice:"email" choice:"slack" default:"none" env-delim:","` //nolint
	Users     []string `long:"users" env:"USERS" description:"types of user notifications" choice:"none" choice:"email" choice:"telegram" default:"none" env-delim:","`                                                        //nolint
	Admins    []string `long:"admins" env:"ADMINS" description:"types of admin notifications" choice:"none" choice:"telegram" choice:"email" choice:"slack" choice:"webhook" default:"none" env-delim:","`                     //nolint
	QueueSize int      `long:"queue" env:"QUEUE" description:"size of notification queue" default:"100"`
	Telegram  struct {
		Channel string        `long:"chan" env:"CHAN" description:"the ID of telegram channel for admin notifications"`
		API     string        `long:"api" env:"API" default:"https://api.telegram.org/bot" description:"[deprecated, use --telegram.api-url] telegram api prefix"`
		Token   string        `long:"token" env:"TOKEN" description:"[deprecated, use --telegram.token] telegram token"`
		Timeout time.Duration `long:"timeout" env:"TIMEOUT" default:"5s" description:"[deprecated, use --telegram.timeout] telegram timeout"`
	} `group:"telegram" namespace:"telegram" env-namespace:"TELEGRAM"`
	Email struct {
		From                string `long:"from_address" env:"FROM" description:"from email address, required for email notifications"`
		VerificationSubject string `long:"verification_subj" env:"VERIFICATION_SUBJ" description:"verification message subject"`
		AdminNotifications  bool   `long:"notify_admin" env:"ADMIN" description:"[deprecated, use --notify.admins=email] notify admin on new comments via ADMIN_SHARED_EMAIL"`
	} `group:"email" namespace:"email" env-namespace:"EMAIL"`
	Slack struct {
		Token   string `long:"token" env:"TOKEN" description:"slack token"`
		Channel string `long:"chan" env:"CHAN" description:"slack channel for admin notifications"`
	} `group:"slack" namespace:"slack" env-namespace:"SLACK"`
	Webhook struct {
		URL      string        `long:"url" env:"URL" description:"webhook URL for admin notifications"`
		Template string        `long:"template" env:"TEMPLATE" description:"webhook payload template (Go text/template); when empty, the comment text as {\"text\": ...}, marked \"edited: \" for an edit"`
		Headers  []string      `long:"headers" description:"webhook header in format Header:Value, repeat the flag for each header; the env var takes Header1:Value1,Header2:Value2 [$NOTIFY_WEBHOOK_HEADERS]"` // env NOTIFY_WEBHOOK_HEADERS split in code below to allow , inside ""
		Timeout  time.Duration `long:"timeout" env:"TIMEOUT" description:"webhook timeout" default:"5s"`
	} `group:"webhook" namespace:"webhook" env-namespace:"WEBHOOK"`
}

// SSLGroup defines options group for server ssl params
type SSLGroup struct {
	Type         string `long:"type" env:"TYPE" description:"ssl (auto) support" choice:"none" choice:"static" choice:"auto" default:"none"` //nolint
	Port         int    `long:"port" env:"PORT" description:"port number for https server" default:"8443"`
	Cert         string `long:"cert" env:"CERT" description:"path to the cert.pem file"`
	Key          string `long:"key" env:"KEY" description:"path to the key.pem file"`
	ACMELocation string `long:"acme-location" env:"ACME_LOCATION" description:"dir where certificates will be stored by autocert manager" default:"./var/acme"`
	ACMEEmail    string `long:"acme-email" env:"ACME_EMAIL" description:"admin email for certificate notifications"`
}

// RPCGroup defines options for remote modules (plugins)
type RPCGroup struct {
	API          string        `long:"api" env:"API" description:"rpc extension api url"`
	TimeOut      time.Duration `long:"timeout" env:"TIMEOUT" default:"5s" description:"http timeout"`
	AuthUser     string        `long:"auth_user" env:"AUTH_USER" description:"basic auth user name"`
	AuthPassword string        `long:"auth_passwd" env:"AUTH_PASSWD" description:"basic auth user password"`
}

// client makes the json-rpc client of a remote store
func (g RPCGroup) client() jrpc.Client {
	return jrpc.Client{API: g.API, Client: http.Client{Timeout: g.TimeOut}, AuthUser: g.AuthUser, AuthPasswd: g.AuthPassword}
}

// AdminRPCGroup defines options for remote admin store
type AdminRPCGroup struct {
	RPCGroup
	SecretPerSite bool `long:"secret_per_site" env:"SECRET_PER_SITE" description:"enable JWT secret retrieval per aud, which is site_id in this case"`
}

// serverApp holds all active objects
type serverApp struct {
	*ServerCommand
	restSrv       *api.Rest
	exporter      migrator.Exporter
	backupGuard   migrator.SiteGuard // keeps automatic backups from running during an import or remap
	devAuth       *provider.DevAuthServer
	dataService   *service.DataStore
	notifyService *notify.Service
	imageService  *image.Service
	authenticator *auth.Service
	terminated    chan struct{}

	authRefreshCache *authRefreshCache // for the tests, the authenticator has its own reference
	opened           []openedResource  // closed by run on shutdown, in this order
}

// clearSecretEnv removes secrets from the environment once the flags are parsed. The webhook headers,
// which may carry an Authorization value, are read from the environment here, because the flag parser
// can't split them, and kept in the options
func (s *ServerCommand) clearSecretEnv() {
	if len(s.Notify.Webhook.Headers) == 0 {
		s.Notify.Webhook.Headers = splitAtCommas(os.Getenv("NOTIFY_WEBHOOK_HEADERS")) // env value may have comma inside ""
	}
	resetEnv(
		"SECRET",
		"AUTH_APPLE_KID",
		"AUTH_GOOGLE_CSEC",
		"AUTH_GITHUB_CSEC",
		"AUTH_FACEBOOK_CSEC",
		"AUTH_MICROSOFT_CSEC",
		"AUTH_TWITTER_CSEC",
		"AUTH_YANDEX_CSEC",
		"AUTH_PATREON_CSEC",
		"AUTH_DISCORD_CSEC",
		"AUTH_CUSTOM_CSEC",
		"AUTH_EMAIL_PASSWD",
		"TELEGRAM_TOKEN",
		"NOTIFY_TELEGRAM_TOKEN",
		"NOTIFY_SLACK_TOKEN",
		"NOTIFY_WEBHOOK_HEADERS",
		"SMTP_PASSWORD",
		"ADMIN_PASSWD",
		"STORE_RPC_AUTH_PASSWD",
		"IMAGE_RPC_AUTH_PASSWD",
		"ADMIN_RPC_AUTH_PASSWD",
	)
}

// Execute is the entry point for "server" command, called by flag parser
func (s *ServerCommand) Execute(_ []string) error {
	log.Printf("[INFO] start server on port %s:%d", s.Address, s.Port)
	s.clearSecretEnv()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // graceful termination
	defer cancel()

	app, err := s.newServerApp(ctx)
	if err != nil {
		// returned to main, which logs it; a PANIC level here would dump the stack and exit before the return
		return fmt.Errorf("failed to setup application: %w", err)
	}
	if err = app.run(ctx); err != nil {
		log.Printf("[ERROR] remark terminated with error %+v", err)
		return err
	}
	log.Printf("[INFO] remark terminated")
	return nil
}

// HandleDeprecatedFlags sets new flags from deprecated ones and returns their list.
// An entry has Old and Version set and New when there is a substitute. A flag set both the old and
// the new way to different values comes back with Collision set instead: the new one is used.
func (s *ServerCommand) HandleDeprecatedFlags() (result []DeprecatedFlag) {
	result = moveDeprecated(result, s.Auth.Email.Host, &s.SMTP.Host, "", "auth.email.host", "smtp.host", "1.5")
	result = moveDeprecated(result, s.Auth.Email.Port, &s.SMTP.Port, 0, "auth.email.port", "smtp.port", "1.5")
	result = moveDeprecated(result, s.Auth.Email.TLS, &s.SMTP.TLS, false, "auth.email.tls", "smtp.tls", "1.5")
	result = moveDeprecated(result, s.Auth.Email.SMTPUserName, &s.SMTP.Username, "", "auth.email.user", "smtp.username", "1.5")
	result = moveDeprecated(result, s.Auth.Email.SMTPPassword, &s.SMTP.Password, "", "auth.email.passwd", "smtp.password", "1.5")
	result = moveDeprecated(result, s.Auth.Email.TimeOut, &s.SMTP.TimeOut, 10*time.Second, "auth.email.timeout", "smtp.timeout", "1.5")
	if s.Auth.Email.MsgTemplate != "email_confirmation_login.html.tmpl" {
		result = append(result, DeprecatedFlag{Old: "auth.email.template", Version: "1.5"})
	}
	result = moveDeprecated(result, s.LegacyImageProxy, &s.ImageProxy.HTTP2HTTPS, false, "img-proxy", "image-proxy.http2https", "1.5")
	if !contains("none", s.Notify.Type) {
		// if new notify param(s) are used, safe to ignore the old one
		collision := !contains("none", s.Notify.Users) || !contains("none", s.Notify.Admins)
		if !collision {
			s.handleDeprecatedNotifications()
		}
		result = append(result, deprecated("notify.type", "notify.(users|admins)", "1.9", collision))
	}
	if s.Notify.Email.AdminNotifications && !contains("email", s.Notify.Admins) {
		s.Notify.Admins = append(s.Notify.Admins, "email")
		result = append(result, DeprecatedFlag{Old: "notify.email.notify_admin", New: "notify.admins=email", Version: "1.9"})
	}
	result = moveDeprecated(result, s.Notify.Telegram.Token, &s.Telegram.Token, "", "notify.telegram.token", "telegram.token", "1.9")
	result = moveDeprecated(result, s.Notify.Telegram.Timeout, &s.Telegram.Timeout, 5*time.Second, "notify.telegram.timeout", "telegram.timeout", "1.9")
	if s.Notify.Telegram.API != "https://api.telegram.org/bot" {
		base, ok := telegramAPIBaseFromDeprecated(s.Notify.Telegram.API)
		switch {
		case !ok && s.Telegram.APIURL == "":
			result = append(result, DeprecatedFlag{Old: "notify.telegram.api", Version: "1.9"})
		case ok && s.Telegram.APIURL == "":
			s.Telegram.APIURL = base
			result = append(result, DeprecatedFlag{Old: "notify.telegram.api", New: "telegram.api-url", Version: "1.9"})
		case ok && base != "" && base != s.Telegram.APIURL:
			result = append(result, deprecated("notify.telegram.api", "telegram.api-url", "1.9", true))
		}
	}
	return result
}

// moveDeprecated carries the value of a deprecated flag over to its replacement when only the old one
// is set, and reports a collision when both are set to different values. unset is the flags' default.
func moveDeprecated[T comparable](res []DeprecatedFlag, old T, cur *T, unset T, oldName, newName, version string) []DeprecatedFlag {
	switch {
	case old == unset:
		return res
	case *cur == unset:
		*cur = old
		return append(res, deprecated(oldName, newName, version, false))
	case *cur != old:
		return append(res, deprecated(oldName, newName, version, true))
	}
	return res
}

// deprecated makes the entry for a deprecated flag; a collision carries no version
func deprecated(oldName, newName, version string, collision bool) DeprecatedFlag {
	if collision {
		return DeprecatedFlag{Old: oldName, New: newName, Collision: true}
	}
	return DeprecatedFlag{Old: oldName, New: newName, Version: version}
}

func telegramAPIBaseFromDeprecated(prefix string) (string, bool) {
	trimmed := strings.TrimSuffix(prefix, "/")
	if !strings.HasSuffix(trimmed, "/bot") {
		return "", false
	}
	return strings.TrimSuffix(trimmed, "/bot"), true
}

func (s *ServerCommand) handleDeprecatedNotifications() {
	for _, t := range s.Notify.Type {
		if t == "email" && !contains(t, s.Notify.Users) {
			s.Notify.Users = append(s.Notify.Users, t)
		}
		if (t == "telegram" || t == "slack") && !contains(t, s.Notify.Admins) {
			s.Notify.Admins = append(s.Notify.Admins, t)
		}
	}
}

func contains(s string, a []string) bool {
	return slices.Contains(a, s)
}

// newServerApp prepares application and return it with all active parts
// doesn't start anything
func (s *ServerCommand) newServerApp(ctx context.Context) (_ *serverApp, err error) {
	if backupErr := s.prepareBackups(); backupErr != nil {
		return nil, backupErr
	}

	if !strings.HasPrefix(s.RemarkURL, "http://") && !strings.HasPrefix(s.RemarkURL, "https://") {
		return nil, fmt.Errorf("invalid remark42 url %s", s.RemarkURL)
	}
	log.Printf("[INFO] root url=%s", s.RemarkURL)

	if senderErr := s.checkEmailSenders(); senderErr != nil {
		log.Printf("[WARN] %s", strings.ReplaceAll(senderErr.Error(), "\n", "; "))
	}

	// parse trusted proxies up front so a bad CIDR fails before any resource is allocated
	trustedProxies, err := api.ParseTrustedProxies(s.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("invalid --trusted-proxy: %w", err)
	}
	switch {
	case len(trustedProxies) == 0:
		log.Printf("[WARN] --trusted-proxy not set: forwarding headers are trusted from any client and can be spoofed to bypass rate limiting / vote dedup; set it behind a reverse proxy (see docs)")
	case api.TrustsAnyPeer(trustedProxies):
		log.Printf("[WARN] --trusted-proxy has a catch-all (0.0.0.0/0 or ::/0): forwarding headers are trusted from any client, re-opening the spoofing bypass; scope it to your proxy network")
	}

	// read the restricted words file up front so a wrong path fails before any resource is allocated
	restrictedWords, err := s.makeRestrictedWordsLister()
	if err != nil {
		return nil, err
	}

	storeEngine, err := s.makeDataStore()
	if err != nil {
		return nil, fmt.Errorf("failed to make data store engine: %w", err)
	}

	// everything opened from here on goes into this list: run closes it on shutdown, a failed setup does so at once
	opened := []openedResource{{"data store", storeEngine}}
	defer func() {
		if err != nil {
			closeAll(opened)
		}
	}()

	adminStore, err := s.makeAdminStore()
	if err != nil {
		return nil, fmt.Errorf("failed to make admin store: %w", err)
	}

	imageService, picturesCloser, err := s.makePicturesStore()
	if err != nil {
		return nil, fmt.Errorf("failed to make pictures store: %w", err)
	}
	opened = append(opened, openedResource{"pictures store", picturesCloser})
	log.Printf("[DEBUG] image service for url=%s, EditDuration=%v", imageService.ImageAPI, imageService.EditDuration)

	imgProxy, commentFormatter := s.makeCommentFormatter(imageService)
	dataService := &service.DataStore{
		Engine:                 storeEngine,
		EditDuration:           s.EditDuration,
		AdminEdits:             s.AdminEdit,
		AdminStore:             adminStore,
		Sites:                  s.Sites,
		MinCommentSize:         s.MinCommentSize,
		MaxCommentSize:         s.MaxCommentSize,
		MaxVotes:               s.MaxVotes,
		PositiveScore:          s.PositiveScore,
		ImageService:           imageService,
		ImageURLSigner:         imgProxy, // the proxy serves the images of the comments read by their signed urls only
		TitleExtractor:         service.NewTitleExtractor(http.Client{Timeout: time.Second * 5, Transport: safehttp.Transport()}, s.getAllowedDomains()),
		RestrictedWordsMatcher: service.NewRestrictedWordsMatcher(restrictedWords),
	}
	dataService.RestrictSameIPVotes.Enabled = s.RestrictVoteIP
	dataService.RestrictSameIPVotes.Duration = s.DurationVoteIP

	opened[0].Closer = dataService // closes the engine and the title extractor

	avatarStore, err := s.makeAvatarStore()
	if err != nil {
		return nil, fmt.Errorf("failed to make avatar store: %w", err)
	}
	opened = append(opened, openedResource{"avatar store", avatarStore})

	loadingCache, err := s.makeCache()
	if err != nil {
		return nil, fmt.Errorf("failed to make cache: %w", err)
	}
	opened = append(opened, openedResource{"rest server cache", loadingCache}) // and the redis connection of redis_pub_sub

	refreshCache := newAuthRefreshCache()
	opened = append(opened, openedResource{"auth authRefreshCache", refreshCache})
	confirmations, confirmationsCloser := s.makeConfirmations()
	opened = append(opened, openedResource{"the email confirmations store", confirmationsCloser})
	authenticator := s.getAuthenticator(dataService, avatarStore, adminStore, refreshCache, confirmations)

	// telegram auth requires the TelegramAPI listener started below
	telegramAuth, err := s.makeTelegramAuth(authenticator)
	if err != nil {
		return nil, err
	}
	telegramService, err := s.startTelegramAuthAndNotify(ctx, telegramAuth)
	if err != nil {
		return nil, err
	}

	providersCount, err := s.addAuthProviders(authenticator)
	if err != nil {
		return nil, fmt.Errorf("failed to make authenticator: %w", err)
	}
	if providersCount == 0 {
		log.Printf("[WARN] no auth providers defined")
	}

	exporter := &migrator.Native{DataStore: dataService}
	disqusImporter := &migrator.Disqus{DataStore: dataService}
	commentoImporter := &migrator.Commento{DataStore: dataService, DisableFancyTextFormatting: s.DisableFancyTextFormatting}
	wordpressImporter := &migrator.WordPress{DataStore: dataService, DisableFancyTextFormatting: s.DisableFancyTextFormatting}
	if avatarProxy := authenticator.AvatarProxy(); avatarProxy != nil {
		// imported avatars are stored and served the same way as the ones from login
		disqusImporter.Avatars = avatarProxy
		commentoImporter.Avatars = avatarProxy
		wordpressImporter.Avatars = avatarProxy
	}

	migr := &api.Migrator{
		Cache:             loadingCache,
		NativeImporter:    &migrator.Native{DataStore: dataService},
		DisqusImporter:    disqusImporter,
		WordPressImporter: wordpressImporter,
		CommentoImporter:  commentoImporter,
		NativeExporter:    &migrator.Native{DataStore: dataService},
		URLMapperMaker:    migrator.NewURLMapper,
	}

	sslConfig, err := s.makeSSLConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to make config of ssl server params: %w", err)
	}

	premoderator, err := api.NewPremoderator(s.Premoderation, dataService)
	if err != nil {
		return nil, err
	}

	var devAuth *provider.DevAuthServer
	if s.Auth.Dev {
		if devAuth, err = authenticator.DevAuth(); err != nil {
			return nil, fmt.Errorf("can't make dev oauth2 server: %w", err)
		}
	}

	notifyDestinations, destinationsErr := s.makeNotifyDestinations(authenticator)
	if destinationsErr != nil {
		// each error leaves out one destination or the admin part of one; the rest are set up and work.
		// errors.Join puts each error on its own line, kept on this one so every part carries the level
		log.Printf("[ERROR] notifications are not fully set up, %s", strings.ReplaceAll(destinationsErr.Error(), "\n", "; "))
	}

	// it starts a goroutine that only run stops, so nothing after it may fail
	notifyService := s.makeNotifyService(dataService, notifyDestinations, telegramService)

	srv := &api.Rest{
		Version:                    s.Revision,
		DataService:                dataService,
		WebRoot:                    s.WebRoot,
		WebFS:                      webFS,
		RemarkURL:                  s.RemarkURL,
		DemoSiteID:                 s.demoSiteID(),
		ImageProxy:                 imgProxy,
		CommentFormatter:           commentFormatter,
		Migrator:                   migr,
		ReadOnlyAge:                s.ReadOnlyAge,
		SharedSecret:               s.SharedSecret,
		TrustedProxies:             trustedProxies,
		Authenticator:              authenticator,
		Cache:                      loadingCache,
		NotifyService:              notifyService,
		SSLConfig:                  sslConfig,
		UpdateLimiter:              s.UpdateLimit,
		ImageService:               imageService,
		EmailNotifications:         s.offerEmailSubscription(notifyDestinations),
		TelegramNotifications:      contains("telegram", s.Notify.Users) && telegramService != nil,
		EmojiEnabled:               s.EnableEmoji,
		AnonVote:                   s.AnonymousVote && s.RestrictVoteIP,
		SimpleView:                 s.SimpleView,
		ProxyCORS:                  s.ProxyCORS,
		AllowedAncestors:           s.AllowedHosts,
		HotlinkProtection:          s.Image.HotlinkProtection,
		SendJWTHeader:              s.Auth.SendJWTHeader,
		SubscribersOnly:            s.SubscribersOnly,
		DisableSignature:           s.DisableSignature,
		DisableFancyTextFormatting: s.DisableFancyTextFormatting,
		DisableImages:              s.Image.Disable,
		ExternalImageProxy:         s.ImageProxy.CacheExternal,
		Premoderator:               premoderator.WithPageHosts(s.RemarkURL, s.AllowedHosts),
	}

	// assigned only when there is one: telegramService is an interface field, so a nil
	// *notify.Telegram put in it is a non-nil interface, and the handler's own `== nil` guard then
	// lets a dereference through as a 500. Telegram auth without telegram notifications is an
	// ordinary reachable configuration
	if telegramService != nil && contains("telegram", s.Notify.Users) {
		srv.TelegramService = telegramService
	}

	srv.ScoreThresholds.Low, srv.ScoreThresholds.Critical = s.LowScore, s.CriticalScore

	return &serverApp{
		ServerCommand:    s,
		restSrv:          srv,
		exporter:         exporter,
		backupGuard:      migr,
		devAuth:          devAuth,
		dataService:      dataService,
		notifyService:    notifyService,
		imageService:     imageService,
		authenticator:    authenticator,
		terminated:       make(chan struct{}),
		authRefreshCache: refreshCache,
		opened:           opened,
	}, nil
}

// getAllowedDomains returns the domains page titles are fetched from, in the form service.NewTitleExtractor expects:
// those of ALLOWED_HOSTS and the last two labels of the RemarkURL host, as remark42 may be on a subdomain of the site
// it serves. Beware, for https://example.co.uk that is co.uk. An IP address counts as a whole. A name of one label,
// such as com, would allow too much and an empty one everything, so of those only localhost is taken
func (s *ServerCommand) getAllowedDomains() []string {
	hosts := api.ParseAllowedHosts(s.AllowedHosts)
	if u, err := url.Parse(s.RemarkURL); err != nil {
		log.Printf("[WARN] failed to parse URL %s for TitleExtract whitelist: %v", s.RemarkURL, err)
	} else {
		domain := u.Hostname()
		if labels := strings.Split(domain, "."); len(labels) > 2 && net.ParseIP(domain) == nil {
			domain = strings.Join(labels[len(labels)-2:], ".")
		}
		hosts = append(hosts, api.AllowedHost{Name: domain})
	}

	domains := []string{}
	for _, h := range hosts {
		if h.Name != "localhost" && !strings.Contains(h.Name, ".") {
			continue
		}
		if h.Subdomains {
			domains = append(domains, "*."+h.Name)
			continue
		}
		domains = append(domains, h.Name)
	}
	return domains
}

// Run all application objects
func (a *serverApp) run(ctx context.Context) error {
	if a.AdminPasswd != "" {
		log.Printf("[WARN] admin basic auth enabled")
	}

	// shutdown on context cancellation, or when the server stops on its own, as the https server does when its
	// port is taken while the http one keeps serving; shutdownDone tells run that the shutdown has finished
	serverStopped, shutdownDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-ctx.Done():
			log.Print("[INFO] shutdown initiated")
		case <-serverStopped:
		}
		a.restSrv.Shutdown()
	}()

	stopBackups := a.activateBackup(ctx)
	if a.Auth.Dev {
		go a.devAuth.Run(ctx) // dev oauth2 server on :8084
	}
	go a.expireCache(ctx, a.restSrv.Cache)

	// the pictures of comments posted before a restart are submitted again, then the cleanup of staging starts.
	// Staging is read before the server answers anything, as a preview moves the staging time of the pictures it
	// shows past the comments that hold them
	startPicturesRecovery(ctx, a.dataService, a.Sites, a.imageService.Cleanup)

	// a listener that failed, as on a taken port, is returned once the rest has stopped, so the process exits with
	// an error and a supervisor that restarts it on failure does so; a shutdown asked for ends with nil
	srvErr := a.restSrv.Serve(a.Address, a.Port)
	close(serverStopped)
	<-shutdownDone // the http server returns from Serve as soon as its shutdown starts, not when it ends

	// shutdown procedures after HTTP server is stopped
	stopBackups() // before the data store closes under an export in progress
	if a.devAuth != nil {
		a.devAuth.Shutdown()
	}
	// commit the pictures of comments still in their edit window before the data store closes, as each
	// commit reads its comment from the store. Bounded by a minute, as a safeguard against a store that hangs
	minuteCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a.imageService.Close(minuteCtx)
	closeAll(a.opened)
	a.notifyService.Close()

	close(a.terminated)
	if srvErr != nil {
		return fmt.Errorf("rest server failed: %w", srvErr)
	}
	return nil
}

// Wait for application completion (termination)
func (a *serverApp) Wait() {
	<-a.terminated
}

// prepareBackups checks the automatic backup options and makes the backup directory
func (s *ServerCommand) prepareBackups() error {
	if s.MaxBackupFiles < 0 {
		return fmt.Errorf("invalid --max-back (MAX_BACKUP_FILES) %d, set the number of automatic backups to keep, 0 or more",
			s.MaxBackupFiles)
	}
	if err := makeDirs(s.BackupLocation); err != nil {
		return fmt.Errorf("failed to create backup store: %w", err)
	}
	return nil
}

// activateBackup runs background backups for each site. The returned function stops them and waits,
// for up to backupStopWait, for an export in progress to end
func (a *serverApp) activateBackup(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, siteID := range a.Sites {
		backup := migrator.AutoBackup{
			Exporter:       a.exporter,
			BackupLocation: a.BackupLocation,
			SiteID:         siteID,
			KeepMax:        a.MaxBackupFiles,
			Duration:       24 * time.Hour,
			Guard:          a.backupGuard,
		}
		wg.Go(func() { backup.Do(ctx) })
	}
	return func() {
		cancel()
		if !waitGroupTimeout(&wg, backupStopWait) {
			log.Printf("[WARN] a backup did not stop in %s, shutdown goes on without it", backupStopWait)
		}
	}
}

// picturesResubmitRetry is how long the pictures cleanup waits before it tries a failed resubmit again
const picturesResubmitRetry = time.Minute

// stagingSinceService is the part of the data service that tells which comments may hold staged pictures
type stagingSinceService interface {
	StagingImagesSince() (time.Time, error)
}

// stagingRecoveryService is the part of the data service that submits the pictures of comments posted before a restart
type stagingRecoveryService interface {
	stagingSinceService
	ResubmitStagingImagesSince(sites []string, since time.Time) error
}

// startPicturesRecovery reads staging, then returns and recovers the staged pictures of the sites in the background,
// starting cleanup once that has succeeded. The caller starts the server after it returns: a preview moves the
// staging time of the pictures it shows past the comments that hold them
func startPicturesRecovery(ctx context.Context, ds stagingRecoveryService, sites []string, cleanup func(context.Context)) {
	since := stagingRecoveryStart(ds)
	go runPicturesCleanup(ctx, func() error { return ds.ResubmitStagingImagesSince(sites, since) }, cleanup,
		picturesResubmitRetry)
}

// stagingRecoveryStart returns the time the recovery of staged pictures goes through the comments from, or the zero
// time, all comments, when staging can't be read
func stagingRecoveryStart(ds stagingSinceService) time.Time {
	since, err := ds.StagingImagesSince()
	if err != nil {
		log.Printf("[WARN] can't read the staged pictures, their recovery goes through all comments, %v", err)
		return time.Time{}
	}
	return since
}

// runPicturesCleanup runs cleanup, the cleanup of staged pictures, once resubmit has succeeded. resubmit submits the
// pictures of comments posted before a restart, and the cleanup would delete the ones it missed, so a failed resubmit
// is tried again every retry, and the cleanup waits for it. It returns when ctx is done.
func runPicturesCleanup(ctx context.Context, resubmit func() error, cleanup func(context.Context), retry time.Duration) {
	for {
		err := resubmit()
		if err == nil {
			break
		}
		log.Printf("[WARN] failed to resubmit comments with staging images, the cleanup of staged pictures waits "+
			"and the resubmit runs again in %s, %s", retry, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
	cleanup(ctx)
}

// backupStopWait is how long shutdown waits for a backup in progress. An export stops at its next write,
// but with a remote store that has stopped answering it sits in a read for the rpc timeout of each call
const backupStopWait = 10 * time.Second

// waitGroupTimeout waits for wg for up to d and reports whether it finished in that time
func waitGroupTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// makeRestrictedWordsLister makes the lister of the words prohibited in comments. A configured file is
// loaded up front, so a wrong path fails before any resource is allocated
func (s *ServerCommand) makeRestrictedWordsLister() (service.RestrictedWordsLister, error) {
	if s.RestrictedWordsFile == "" {
		return service.StaticRestrictedWordsLister{Words: s.RestrictedWords}, nil
	}
	fileWords := &service.FileRestrictedWordsLister{Path: s.RestrictedWordsFile, Words: s.RestrictedWords}
	if err := fileWords.Load(); err != nil {
		return nil, fmt.Errorf("invalid --restricted-words-file: %w", err)
	}
	return fileWords, nil
}

// makeDataStore creates store for all sites
func (s *ServerCommand) makeDataStore() (result engine.Interface, err error) {
	log.Printf("[INFO] make data store, type=%s", s.Store.Type)

	switch s.Store.Type {
	case "bolt":
		if err = makeDirs(s.Store.Bolt.Path); err != nil {
			return nil, fmt.Errorf("failed to create bolt store: %w", err)
		}
		sites := []engine.BoltSite{}
		for _, site := range s.Sites {
			sites = append(sites, engine.BoltSite{SiteID: site, FileName: fmt.Sprintf("%s/%s.db", s.Store.Bolt.Path, site)})
		}
		result, err = engine.NewBoltDB(bolt.Options{Timeout: s.Store.Bolt.Timeout}, sites...)
	case "rpc":
		remote := &engine.RPC{Client: s.Store.RPC.client()}
		if checkErr := s.checkGithubAccountSupport(remote); checkErr != nil {
			return nil, checkErr
		}
		return remote, nil
	default:
		return nil, fmt.Errorf("unsupported store type %s", s.Store.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("can't initialize data store: %w", err)
	}
	return result, nil
}

func (s *ServerCommand) makeAvatarStore() (avatar.Store, error) {
	log.Printf("[INFO] make avatar store, type=%s", s.Avatar.Type)
	return newAvatarStore(s.Avatar)
}

// makeCommentFormatter makes the image proxy and the formatter of comment text, which proxies images, sizes
// the ones the image store holds and, when enabled, turns emoji codes into emoji. With external images cached,
// the image store fetches the ones posted comments show through the proxy
func (s *ServerCommand) makeCommentFormatter(imageService *image.Service) (*proxy.Image, *store.CommentFormatter) {
	imgProxy := &proxy.Image{
		HTTP2HTTPS:    s.ImageProxy.HTTP2HTTPS,
		CacheExternal: s.ImageProxy.CacheExternal,
		RoutePath:     "/api/v1/img",
		RemarkURL:     s.sanitizedRemarkURL(),
		ImageService:  imageService,
		Secret:        s.SharedSecret,
	}
	if s.ImageProxy.CacheExternal {
		imageService.FetchExternal = imgProxy.Download
	}
	emojiFmt := store.CommentConverterFunc(func(text string) string { return text })
	if s.EnableEmoji {
		emojiFmt = newEmojiConverter(s.emojiTable())
	}
	// sizes go on after the proxy, which turns an external image into one the image store may hold
	converters := []store.CommentConverter{imgProxy, store.CommentConverterFunc(imageService.SetSizes), emojiFmt}
	if s.Image.Disable {
		// first in the chain, so an image dropped from the comment is never proxied or cached
		converters = append([]store.CommentConverter{store.CommentConverterFunc(store.StripImages)}, converters...)
	}
	return imgProxy, store.NewCommentFormatter(converters...)
}

// sanitizedRemarkURL returns RemarkURL as the comment sanitizer writes it in a link or an image source, with a
// host name that is not ASCII percent-encoded. The image proxy and the image service find remark42's own
// images in comment text by this prefix, and the text they see is sanitized.
func (s *ServerCommand) sanitizedRemarkURL() string {
	u, err := url.Parse(s.RemarkURL)
	if err != nil {
		return s.RemarkURL
	}
	return u.String()
}

// makePicturesStore makes the image service. The closer is nil when its store has nothing to close
func (s *ServerCommand) makePicturesStore() (*image.Service, io.Closer, error) {
	remarkURL := s.sanitizedRemarkURL()
	imageServiceParams := image.ServiceParams{
		ImageAPI:     remarkURL + "/api/v1/picture/",
		ProxyAPI:     remarkURL + "/api/v1/img",
		EditDuration: s.EditDuration,
		MaxSize:      s.Image.MaxSize,
		MaxHeight:    s.Image.ResizeHeight,
		MaxWidth:     s.Image.ResizeWidth,
	}
	switch s.Image.Type {
	case "bolt":
		boltImageStore, err := image.NewBoltStorage(s.Image.Bolt.File, bolt.Options{})
		if err != nil {
			return nil, nil, err
		}
		return image.NewService(boltImageStore, imageServiceParams), boltImageStore, nil
	case "fs":
		if err := makeDirs(s.Image.FS.Path); err != nil {
			return nil, nil, fmt.Errorf("failed to create pictures store: %w", err)
		}
		if s.EditDuration > 0 { // a zero edit time turns the cleanup of staging off
			if err := checkPicturesDirs(s.Image.FS.Path, s.Image.FS.Staging); err != nil {
				return nil, nil, err
			}
		}
		return image.NewService(&image.FileSystem{
			Location:   s.Image.FS.Path,
			Staging:    s.Image.FS.Staging,
			Partitions: s.Image.FS.Partitions,
		}, imageServiceParams), nil, nil
	case "rpc":
		return image.NewService(&image.RPC{Client: s.Image.RPC.client()}, imageServiceParams), nil, nil
	}
	return nil, nil, fmt.Errorf("unsupported pictures store type %s", s.Image.Type)
}

// checkPicturesDirs refuses a permanent pictures location that is the staging location or inside it: the cleanup
// removes every old file under staging, committed pictures included. Staging inside the permanent location is fine.
func checkPicturesDirs(location, staging string) error {
	// resolve returns the absolute path with symlinks resolved in the part of it that exists
	resolve := func(dir string) string {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return filepath.Clean(dir)
		}
		for existing, rest := abs, ""; ; {
			if resolved, err := filepath.EvalSymlinks(existing); err == nil {
				return filepath.Join(resolved, rest)
			}
			parent := filepath.Dir(existing)
			if parent == existing {
				return abs
			}
			existing, rest = parent, filepath.Join(filepath.Base(existing), rest)
		}
	}
	loc, stg := resolve(location), resolve(staging)
	inside := loc == stg
	if rel, err := filepath.Rel(stg, loc); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		inside = true
	}
	if locInfo, err := os.Stat(loc); err == nil {
		if stgInfo, err := os.Stat(stg); err == nil && os.SameFile(locInfo, stgInfo) {
			inside = true
		}
	}
	if inside {
		return fmt.Errorf("pictures location %s (--image.fs.path, IMAGE_FS_PATH) is the staging location %s (--image.fs.staging, "+
			"IMAGE_FS_STAGING) or inside it, and the cleanup of staging would delete its pictures; set two separate directories",
			location, staging)
	}
	return nil
}

func (s *ServerCommand) makeAdminStore() (admin.Store, error) {
	log.Printf("[INFO] make admin store, type=%s", s.Admin.Type)

	switch s.Admin.Type {
	case "shared":
		sharedAdminEmail := ""
		if len(s.Admin.Shared.Email) == 0 { // no admin email, use admin@domain
			if u, err := url.Parse(s.RemarkURL); err == nil {
				sharedAdminEmail = "admin@" + u.Host
			}
		} else {
			sharedAdminEmail = s.Admin.Shared.Email[0]
		}
		return admin.NewStaticStore(s.SharedSecret, s.Sites, s.Admin.Shared.Admins, sharedAdminEmail), nil
	case "rpc":
		return &admin.RPC{Client: s.Admin.RPC.client()}, nil
	default:
		return nil, fmt.Errorf("unsupported admin store type %s", s.Admin.Type)
	}
}

// openedResource is a store, a cache or a connection the server has opened and has to close
type openedResource struct {
	name string // for the log
	// nil for a store that has nothing to close
	io.Closer
}

// closeAll closes the resources in the order of the list; one that fails is logged and the rest are still closed
func closeAll(opened []openedResource) {
	for _, r := range opened {
		if r.Closer == nil {
			continue
		}
		if err := r.Close(); err != nil {
			log.Printf("[WARN] failed to close %s, %s", r.name, err)
		}
	}
}

// redisBus is the event bus of the redis_pub_sub cache, which the cache doesn't close
type redisBus interface {
	eventbus.PubSub
	Close() error
}

// newRedisBus connects the event bus of the redis_pub_sub cache, changed in tests
var newRedisBus = func(addr, channel string) (redisBus, error) { return eventbus.NewRedisPubSub(addr, channel) }

// busCache is a cache on an event bus it owns, and closes the bus with itself
type busCache struct {
	*cache.Scache[[]byte]
	bus io.Closer
}

// Close closes the cache, then its event bus
func (c busCache) Close() error {
	return errors.Join(c.Scache.Close(), c.bus.Close())
}

// cachedFor is how long an answer stays in the cache at most. A block that runs out and a post that gets too old for
// new comments change the answers with nothing written, so no write removes them
const cachedFor = 5 * time.Minute

// expireCache empties the cache of every site each cachedFor, until ctx is done
func (s *ServerCommand) expireCache(ctx context.Context, c api.LoadingCache) {
	ticker := time.NewTicker(cachedFor)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, site := range s.Sites {
				c.Flush(cache.Flusher(site))
			}
		}
	}
}

// maxCacheKey is the size of the longest key the cache takes, in bytes. An answer with a longer one is served, not cached
const maxCacheKey = 16 * 1024

func (s *ServerCommand) makeCache() (api.LoadingCache, error) {
	log.Printf("[INFO] make cache, type=%s", s.Cache.Type)
	o := cache.NewOpts[[]byte]()
	switch s.Cache.Type {
	case "redis_pub_sub":
		redisPubSub, err := newRedisBus(s.Cache.RedisAddr, "remark42-cache")
		if err != nil {
			return nil, fmt.Errorf("cache backend initialization, redis PubSub initialisation: %w", err)
		}
		backend, err := cache.NewLruCache(o.MaxCacheSize(s.Cache.Max.Size), o.MaxValSize(s.Cache.Max.Value),
			o.MaxKeys(s.Cache.Max.Items), o.MaxKeySize(maxCacheKey), o.EventBus(redisPubSub))
		if err != nil {
			_ = redisPubSub.Close()
			return nil, fmt.Errorf("cache backend initialization: %w", err)
		}
		return busCache{Scache: cache.NewScache[[]byte](backend), bus: redisPubSub}, nil
	case "mem":
		backend, err := cache.NewLruCache(o.MaxCacheSize(s.Cache.Max.Size), o.MaxValSize(s.Cache.Max.Value),
			o.MaxKeys(s.Cache.Max.Items), o.MaxKeySize(maxCacheKey))
		if err != nil {
			return nil, fmt.Errorf("cache backend initialization: %w", err)
		}
		return cache.NewScache[[]byte](backend), nil
	case "none":
		return cache.NewScache[[]byte](&cache.Nop[[]byte]{}), nil
	}
	return nil, fmt.Errorf("unsupported cache type %s", s.Cache.Type)
}

// checkEmailSenders reports email login and email notifications set up without a from address:
// go-pkgz/email rejects a mail without a sender, so every such send would fail, and both are left off
func (s *ServerCommand) checkEmailSenders() error {
	var errs []error
	if s.Auth.Email.Enable && !s.hasAuthEmailSender() {
		errs = append(errs, errors.New("--auth.email.from (AUTH_EMAIL_FROM) is not set, so email login is off: it can't send a mail without a sender"))
	}
	if s.emailNotifications() && !s.hasNotifyEmailSender() {
		errs = append(errs, errors.New("--notify.email.from_address (NOTIFY_EMAIL_FROM) is not set, so email notifications are off: "+
			"they can't be sent without a sender"))
	}
	return errors.Join(errs...)
}

func (s *ServerCommand) makeSSLConfig() (config api.SSLConfig, err error) {
	switch s.SSL.Type {
	case "none":
		config.SSLMode = api.None
	case "static":
		if s.SSL.Cert == "" {
			return config, fmt.Errorf("path to cert.pem is required")
		}
		if s.SSL.Key == "" {
			return config, fmt.Errorf("path to key.pem is required")
		}
		config.SSLMode = api.Static
		config.Port = s.SSL.Port
		config.Cert = s.SSL.Cert
		config.Key = s.SSL.Key
	case "auto":
		config.SSLMode = api.Auto
		config.Port = s.SSL.Port
		config.ACMELocation = s.SSL.ACMELocation
		if s.SSL.ACMEEmail != "" {
			config.ACMEEmail = s.SSL.ACMEEmail
		} else if s.Admin.Type == "shared" && len(s.Admin.Shared.Email) != 0 {
			config.ACMEEmail = s.Admin.Shared.Email[0]
		} else if u, e := url.Parse(s.RemarkURL); e == nil {
			config.ACMEEmail = "admin@" + u.Hostname()
		}
	}
	return config, err
}

// demoSiteID is the site the demo pages under /web show: the first configured one, as the docker
// image picks it from SITE. It is returned exactly as configured, since the stores register it
// that way and look it up by exact match
func (s *ServerCommand) demoSiteID() string {
	for _, site := range s.Sites {
		if strings.TrimSpace(site) != "" {
			return site
		}
	}
	return ""
}

// splitAtCommas split s at commas, ignoring commas in strings.
// Eliminate leading and trailing dbl quotes in each element only if both presented
// based on https://stackoverflow.com/a/59318708
func splitAtCommas(s string) []string {
	cleanup := func(s string) string {
		res := strings.TrimSpace(s)
		if res == "" {
			return res
		}
		if res[0] == '"' && res[len(res)-1] == '"' {
			res = strings.TrimPrefix(res, `"`)
			res = strings.TrimSuffix(res, `"`)
		}
		return res
	}

	var res []string
	var beg int
	var inString bool

	for i := 0; i < len(s); i++ {
		if s[i] == ',' && !inString {
			res = append(res, cleanup(s[beg:i]))
			beg = i + 1
			continue
		}

		if s[i] == '"' {
			if !inString {
				inString = true
			} else if i > 0 && s[i-1] != '\\' { // also allow \"
				inString = false
			}
		}
	}
	res = append(res, cleanup(s[beg:]))
	if len(res) == 1 && res[0] == "" {
		return []string{}
	}
	return res
}
