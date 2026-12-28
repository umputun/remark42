package provider

// This is implementation need for fetch and parse Apple public key to verify the ID token signature.
// Apple endpoint can return multiple keys, and the count of keys can vary over time.
// From this set of keys, select the key with the matching key identifier (kid) to verify the signature of any JSON Web Token (JWT) issued by Apple.
// For more details go to link https://developer.apple.com/documentation/signinwithapplerestapi/fetch-apple%27s-public-key-for-verifying-token-signature

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// appleKeysURL is the endpoint URL for fetch Apple’s public key
const appleKeysURL = "https://appleid.apple.com/auth/keys"

// appleKeySet holds Apple's public keys by key ID.
type appleKeySet map[string]*rsa.PublicKey

// appleRawKey is a JSON Web Key from Apple.
type appleRawKey struct {
	KTY string `json:"kty"`
	KID string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// fetchAppleJWK fetches a non-empty set of Apple public keys.
func fetchAppleJWK(ctx context.Context, keyURL string) (appleKeySet, error) {
	client := http.Client{Timeout: time.Second * 5}

	if keyURL == "" {
		keyURL = appleKeysURL
	}

	req, err := http.NewRequestWithContext(ctx, "GET", keyURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare new request for fetch Apple public keys: %w", err)
	}

	req.Header.Add("accept", AcceptJSONHeader)
	req.Header.Add("user-agent", defaultUserAgent) // apple requires a user agent

	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch Apple public keys: %w", err)
	}
	defer func() { _ = res.Body.Close() }()

	// an error body parses as a key set with no keys, caching it would break every login until it expires
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("failed to fetch Apple public keys, status %s", res.Status)
	}

	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("failed read data after Apple public key fetched: %w", err)
	}

	set, err := parseAppleJWK(data)
	if err != nil {
		return nil, fmt.Errorf("get set of apple public key failed: %w", err)
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("no keys in Apple public key response")
	}

	return set, nil
}

// parseAppleJWK rejects the whole set if any key fails to decode.
func parseAppleJWK(keyData []byte) (appleKeySet, error) {
	var rawKeys struct {
		Keys []appleRawKey `json:"keys"`
	}
	if err := json.Unmarshal(keyData, &rawKeys); err != nil {
		return nil, fmt.Errorf("parse json data with Apple keys failed: %w", err)
	}

	keys := make(appleKeySet, len(rawKeys.Keys))
	for _, raw := range rawKeys.Keys {
		key, err := parseApplePublicKey(raw)
		if err != nil {
			return nil, err
		}
		keys[raw.KID] = key
	}
	return keys, nil
}

func parseApplePublicKey(raw appleRawKey) (*rsa.PublicKey, error) {
	n, err := base64.RawURLEncoding.DecodeString(raw.N)
	if err != nil {
		return nil, fmt.Errorf("failed to decode Apple public key modulus (n): %w", err)
	}
	e, err := base64.RawURLEncoding.DecodeString(raw.E)
	if err != nil {
		return nil, fmt.Errorf("failed to decode Apple public key exponent (e): %w", err)
	}
	return &rsa.PublicKey{
		N: new(big.Int).SetBytes(n),
		E: int(new(big.Int).SetBytes(e).Int64()),
	}, nil
}

func (s appleKeySet) get(kid string) (*rsa.PublicKey, error) {
	if len(s) == 0 {
		return nil, fmt.Errorf("failed to get key in appleKeySet, key set is nil or empty")
	}
	key, ok := s[kid]
	if !ok {
		return nil, fmt.Errorf("key with ID %s not found", kid)
	}
	return key, nil
}

// appleJWKTTL is how long a successfully fetched key set is reused before a refresh
const appleJWKTTL = time.Hour

// appleJWKStaleTTL bounds the use of a cached key set when the key service is unreachable
const appleJWKStaleTTL = 12 * time.Hour

// appleJWKCache keeps the last fetched Apple key set. AppleHandler is copied by value on
// every request, so the cache is held behind a pointer and shared by all copies.
type appleJWKCache struct {
	lock      sync.Mutex
	set       appleKeySet
	fetchedAt time.Time
}

// jwkSet returns a set of Apple public keys able to verify kid. The cached set is reused
// until appleJWKTTL passes; an unknown kid forces a refresh to pick up Apple's key rotation.
// If the refresh fails, a cached set holding the kid is used for up to appleJWKStaleTTL, so
// logins survive a short outage of the key service.
func (ah AppleHandler) jwkSet(ctx context.Context, kid string) (appleKeySet, error) {
	if ah.jwkCache == nil { // handler constructed without NewApple
		return fetchAppleJWK(ctx, ah.conf.jwkURL)
	}

	ah.jwkCache.lock.Lock()
	defer ah.jwkCache.lock.Unlock()

	cached := ah.jwkCache.set
	_, known := cached[kid]
	if known && time.Since(ah.jwkCache.fetchedAt) < appleJWKTTL {
		return cached, nil
	}

	set, err := fetchAppleJWK(ctx, ah.conf.jwkURL)
	if err != nil {
		if known && time.Since(ah.jwkCache.fetchedAt) < appleJWKStaleTTL {
			ah.Logf("[WARN] failed to refresh Apple public keys, using cached set: %v", err)
			return cached, nil
		}
		return set, err
	}

	ah.jwkCache.set, ah.jwkCache.fetchedAt = set, time.Now()
	return set, nil
}

// jwkKeyFunc verifies an Apple id_token signature with the key named by the token's kid header
func (ah AppleHandler) jwkKeyFunc(ctx context.Context) jwt.Keyfunc {
	return func(jwtToken *jwt.Token) (any, error) {
		kid, ok := jwtToken.Header["kid"].(string)
		if !ok {
			return nil, fmt.Errorf("get JWT kid header not found")
		}

		set, err := ah.jwkSet(ctx, kid)
		if err != nil {
			ah.Logf("[ERROR] failed to fetch JWK from Apple key service: %v", err)
			return nil, fmt.Errorf("failed to fetch JWK from Apple key service: %w", err)
		}

		key, err := set.get(kid)
		if err != nil {
			return nil, err
		}
		return key, nil
	}
}
