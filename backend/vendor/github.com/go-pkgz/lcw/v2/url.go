package lcw

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// New parses uri and makes any of supported caches
// supported URIs:
//   - redis://<ip>:<port>?db=123&max_keys=10&redis_key_prefix=lcw:
//   - mem://lru?max_keys=10&max_cache_size=1024
//   - mem://expirable?ttl=30s&max_val_size=100
//   - nop://
func New[V any](uri string) (LoadingCache[V], error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, uriError("parse cache uri", uri, err)
	}
	if strings.Contains(uri, "#") { // u.Fragment is empty for a # at the end
		return nil, uriError("parse cache uri", uri, errors.New("unescaped # in uri"))
	}

	query, err := url.ParseQuery(u.RawQuery) // unlike u.Query, returns an error for an option it can't read
	if err != nil {
		return nil, uriError("parse uri options", uri, err)
	}
	opts, err := optionsFromQuery[V](query)
	if err != nil {
		return nil, uriError("parse uri options", uri, err)
	}

	switch u.Scheme {
	case "redis":
		redisOpts, e := redisOptionsFromURL(u)
		if e != nil {
			return nil, e
		}
		client := redis.NewClient(redisOpts)
		res, e := NewRedisCache(client, opts...)
		if e != nil {
			_ = client.Close()
			return nil, uriError("make redis for", uri, e)
		}
		return res, nil
	case "mem":
		switch u.Hostname() {
		case "lru":
			return NewLruCache[V](opts...)
		case "expirable":
			return NewExpirableCache[V](opts...)
		default:
			if canHavePassword(uri) {
				return nil, errors.New("unsupported mem cache type in [hidden uri]")
			}
			return nil, fmt.Errorf("unsupported mem cache type %s", u.Hostname())
		}
	case "nop":
		return NewNopCache[V](), nil
	}
	return nil, fmt.Errorf("unsupported cache type %s", u.Scheme)
}

func optionsFromQuery[V any](q url.Values) (opts []Option[V], err error) {
	var errs []error
	o := NewOpts[V]()

	intOption := func(name string, makeOpt func(int) Option[V]) {
		raw := q.Get(name)
		if raw == "" {
			return
		}
		n, e := strconv.Atoi(raw)
		if e != nil {
			errs = append(errs, fmt.Errorf("%s query param %s: %w", name, raw, e))
			return
		}
		opts = append(opts, makeOpt(n))
	}
	intOption("max_val_size", o.MaxValSize)
	intOption("max_key_size", o.MaxKeySize)
	intOption("max_keys", o.MaxKeys)

	if v := q.Get("max_cache_size"); v != "" {
		vv, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			errs = append(errs, fmt.Errorf("max_cache_size query param %s: %w", v, e))
		} else {
			opts = append(opts, o.MaxCacheSize(vv))
		}
	}

	if v := q.Get("ttl"); v != "" {
		vv, e := time.ParseDuration(v)
		if e != nil {
			errs = append(errs, fmt.Errorf("ttl query param %s: %w", v, e))
		} else {
			opts = append(opts, o.TTL(vv))
		}
	}

	if v := q.Get("redis_key_prefix"); v != "" {
		opts = append(opts, o.RedisKeyPrefix(v))
	}

	return opts, errors.Join(errs...)
}

func redisOptionsFromURL(u *url.URL) (*redis.Options, error) {
	query := u.Query()

	db, err := strconv.Atoi(query.Get("db"))
	if err != nil {
		return nil, uriError("db from", u.String(), err)
	}

	var errs []error
	timeout := func(name string) time.Duration {
		raw := query.Get(name)
		if raw == "" {
			return 0
		}
		d, e := time.ParseDuration(raw)
		if e != nil {
			errs = append(errs, fmt.Errorf("%s query param %s: %w", name, raw, e))
		}
		return d
	}

	res := &redis.Options{
		Addr:         net.JoinHostPort(u.Hostname(), u.Port()),
		DB:           db,
		Password:     query.Get("password"),
		Network:      query.Get("network"),
		DialTimeout:  timeout("dial_timeout"),
		ReadTimeout:  timeout("read_timeout"),
		WriteTimeout: timeout("write_timeout"),
	}
	if err := errors.Join(errs...); err != nil {
		return nil, uriError("redis options from", u.String(), err)
	}

	return res, nil
}

// uriError says what failed for which uri. If the uri can have the redis password in it, it is not in the text,
// and neither is an error that can quote a part of it.
func uriError(action, uri string, err error) error {
	if !canHavePassword(uri) {
		return fmt.Errorf("%s %s: %w", action, uri, err)
	}
	var urlErr *url.Error
	var escapeErr url.EscapeError
	if errors.As(err, &urlErr) || errors.As(err, &escapeErr) || canHavePassword(err.Error()) || strings.Contains(err.Error(), "://") {
		return fmt.Errorf("%s [hidden uri]: invalid uri", action)
	}
	return fmt.Errorf("%s [hidden uri]: %w", action, err)
}

// canHavePassword looks for the name of the password parameter and for the end of a password before the host
func canHavePassword(text string) bool {
	return strings.Contains(strings.ToLower(text), "password") || strings.Contains(text, "@")
}
