module github.com/umputun/remark42/backend

go 1.27

// keep listeners on plain TCP: Go enables Multipath TCP on Linux listen sockets by default since 1.24,
// and the demonstrated CVE-2026-98432 exploit goes through MPTCP; GODEBUG=multipathtcp=2 at run time restores it
godebug multipathtcp=0

require (
	github.com/Depado/bfchroma/v3 v3.0.0
	github.com/PuerkitoBio/goquery v1.14.0
	github.com/alecthomas/chroma/v3 v3.1.1
	github.com/didip/tollbooth/v8 v8.2.5
	github.com/go-pkgz/auth/v2 v2.8.2-0.20261228191527-e50e54c75f9d
	github.com/go-pkgz/jrpc v0.5.1
	github.com/go-pkgz/lcw/v2 v2.1.6-0.20261230234855-e1eaecb0586c
	github.com/go-pkgz/lgr v0.14.2
	github.com/go-pkgz/notify v1.7.0
	github.com/go-pkgz/repeater/v2 v2.3.0
	github.com/go-pkgz/rest v1.26.3-0.20261230101936-b844541167bf
	github.com/go-pkgz/routegroup v1.6.4
	github.com/golang-jwt/jwt/v5 v5.4.0
	github.com/google/uuid v1.6.0
	github.com/jessevdk/go-flags v1.6.1
	github.com/kyokomi/emoji/v2 v2.2.14
	github.com/microcosm-cc/bluemonday v1.0.27
	github.com/redis/go-redis/v9 v9.24.1
	github.com/russross/blackfriday/v2 v2.1.0
	github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
	github.com/stretchr/testify v1.12.1
	go.etcd.io/bbolt v1.5.1
	go.uber.org/goleak v1.3.0
	golang.org/x/crypto v0.61.0
	golang.org/x/image v0.49.0
	golang.org/x/net v0.65.0
	golang.org/x/oauth2 v0.38.0
	golang.org/x/sys v0.51.0
)

require (
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/andybalholm/cascadia v1.3.5 // indirect
	github.com/aymerick/douceur v0.2.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dghubble/oauth1 v0.7.3 // indirect
	github.com/dlclark/regexp2/v2 v2.14.0 // indirect
	github.com/go-oauth2/oauth2/v4 v4.6.0 // indirect
	github.com/go-pkgz/email v0.9.1 // indirect
	github.com/go-pkgz/expirable-cache/v3 v3.2.1 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/gorilla/css v1.0.1 // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/montanaflynn/stats v0.15.0 // indirect
	github.com/rrivera/identicon v0.0.0-20240116195454-d5ba35832c0d // indirect
	github.com/slack-go/slack v0.36.0 // indirect
	github.com/xdg-go/scram v1.4.1 // indirect
	github.com/xdg-go/stringprep v1.0.5 // indirect
	github.com/youmark/pkcs8 v0.0.0-20240726163527-a2c0da244d78 // indirect
	go.mongodb.org/mongo-driver v1.17.10 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
)
