package upload

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// TokenMaxFiles and TokenMaxBytes bound what one token can store over its
	// whole lifetime, whatever the number of requests.
	TokenMaxFiles = 30
	TokenMaxBytes = 300 << 20
)

var (
	// ErrTokenExpired: the token is unknown or expired.
	ErrTokenExpired = errors.New("upload: token expired")
	// ErrTokenQuota: the token already stored TokenMaxFiles files or
	// TokenMaxBytes bytes.
	ErrTokenQuota = errors.New("upload: token quota reached")
)

// Tokens holds the phone upload tokens. They live in memory only: a restart
// invalidates every QR code shown, and the user simply generates a new one.
type Tokens struct {
	ttl time.Duration
	now func() time.Time
	// maxFiles and maxBytes are the per-token quota (lowered in tests).
	maxFiles int
	maxBytes int64

	mu sync.Mutex
	m  map[string]*tokenState
}

type tokenState struct {
	expires time.Time
	// files and bytes count what was stored or is being stored (reserved).
	files int
	bytes int64
}

// NewTokens returns an empty token set; each token is valid for ttl.
func NewTokens(ttl time.Duration, now func() time.Time) *Tokens {
	return &Tokens{ttl: ttl, now: now, maxFiles: TokenMaxFiles, maxBytes: TokenMaxBytes, m: make(map[string]*tokenState)}
}

// Issue creates a token: 32 random bytes, base64url without padding. It can
// be used for several uploads until it expires.
func (t *Tokens) Issue() (token string, expires time.Time) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	token = base64.RawURLEncoding.EncodeToString(b[:])

	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.purge(now)
	expires = now.Add(t.ttl)
	t.m[token] = &tokenState{expires: expires}
	return token, expires
}

// Valid reports whether token was issued and has not expired.
func (t *Tokens) Valid(token string) bool {
	_, ok := t.Remaining(token)
	return ok
}

// Remaining returns how long token stays valid, or false if it is not.
func (t *Tokens) Remaining(token string) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.purge(now)
	s, ok := t.m[token]
	if !ok {
		return 0, false
	}
	return s.expires.Sub(now), true
}

// Reservation is room taken on a token's quota for one file being stored.
type Reservation struct {
	t     *Tokens
	token string
	// Bytes is the most the file may hold: the per-file limit, or less when
	// the token's byte quota is nearly used up.
	Bytes int64
}

// Reserve takes one file and up to maxFile bytes on token's quota. It fails
// with ErrTokenExpired or ErrTokenQuota. The caller must call Commit or
// Cancel exactly once.
func (t *Tokens) Reserve(token string, maxFile int64) (*Reservation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.purge(t.now())
	s, ok := t.m[token]
	if !ok {
		return nil, ErrTokenExpired
	}
	left := t.maxBytes - s.bytes
	if s.files >= t.maxFiles || left <= 0 {
		return nil, ErrTokenQuota
	}
	r := &Reservation{t: t, token: token, Bytes: min(maxFile, left)}
	s.files++
	s.bytes += r.Bytes
	return r, nil
}

// Commit keeps the file, which holds used bytes (≤ r.Bytes), on the quota.
func (r *Reservation) Commit(used int64) { r.release(false, r.Bytes-used) }

// Cancel gives the whole reservation back (the file was not stored).
func (r *Reservation) Cancel() { r.release(true, r.Bytes) }

func (r *Reservation) release(file bool, bytes int64) {
	r.t.mu.Lock()
	defer r.t.mu.Unlock()
	s, ok := r.t.m[r.token]
	if !ok { // expired meanwhile: nothing left to account for
		return
	}
	if file {
		s.files--
	}
	s.bytes -= bytes
}

func (t *Tokens) purge(now time.Time) {
	for tok, s := range t.m {
		if !now.Before(s.expires) {
			delete(t.m, tok)
		}
	}
}

// Limiter allows n events per sliding window and per key (client IP).
type Limiter struct {
	n      int
	window time.Duration
	now    func() time.Time

	mu        sync.Mutex
	hits      map[string][]time.Time // oldest first
	lastSweep time.Time
}

// NewLimiter returns a limiter allowing n events per window and per key.
func NewLimiter(n int, window time.Duration, now func() time.Time) *Limiter {
	return &Limiter{n: n, window: window, now: now, hits: make(map[string][]time.Time)}
}

// Allow records one event for key and reports true, or reports false and how
// long to wait before the next event is allowed (nothing is recorded then).
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	return l.check(key, true)
}

// Check is Allow without recording the event.
func (l *Limiter) Check(key string) (bool, time.Duration) {
	return l.check(key, false)
}

func (l *Limiter) check(key string, record bool) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	h := l.live(key, now)
	if len(h) >= l.n {
		return false, h[0].Add(l.window).Sub(now)
	}
	if record {
		l.hits[key] = append(h, now)
	}
	return true, 0
}

// live drops key's events that left the window and returns the others.
func (l *Limiter) live(key string, now time.Time) []time.Time {
	h := l.hits[key]
	i := 0
	for i < len(h) && !h[i].After(now.Add(-l.window)) {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(l.hits, key)
		return nil
	}
	l.hits[key] = h
	return h
}

// sweep forgets idle keys, at most once per window, so memory stays bounded.
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < l.window {
		return
	}
	l.lastSweep = now
	for k := range l.hits {
		l.live(k, now)
	}
}

// retryAfterSeconds formats d for a Retry-After header (whole seconds, ≥ 1).
func retryAfterSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}

// TrustedProxies are the peers whose X-Forwarded-For header is believed: the
// Kubernetes pod network, where Traefik runs.
var TrustedProxies = []*net.IPNet{mustCIDR("10.244.0.0/16")}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// clientIP is the peer address, or, when the peer is a trusted proxy, the
// last X-Forwarded-For entry: the address Traefik itself appended (entries
// to its left come from the client and can be forged).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !trusted(peer) {
		return host
	}
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return host
	}
	parts := strings.Split(xff[len(xff)-1], ",")
	if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
		return ip.String()
	}
	return host
}

func trusted(ip net.IP) bool {
	for _, n := range TrustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// rateKey is the rate limit key of a client address: the address itself for
// IPv4 (IPv4-mapped IPv6 included), its /64 prefix for IPv6, since one client
// usually holds a whole /64.
func rateKey(ip string) string {
	parsed := net.ParseIP(ip)
	switch {
	case parsed == nil:
		return ip
	case parsed.To4() != nil:
		return parsed.To4().String()
	default:
		return parsed.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
}
