// Package auth decides who may use the hub: it proves the hub's identity,
// pairs new devices with the owner's approval, signs devices in with
// passkeys or device keys, and checks every request's token.
package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/go-webauthn/webauthn/webauthn"
	"google.golang.org/protobuf/types/known/timestamppb"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/hub/store"
	"github.com/kheesu/tether/server/internal/nodeauth"
	"github.com/kheesu/tether/server/internal/roster"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	tokenTTL   = 30 * 24 * time.Hour
	renewEvery = time.Hour
	// renewAfter is the age past which a ticket is renewed.
	renewAfter = 24 * time.Hour
	CookieName = "tether_session"
	// TicketHeader carries a fresh ticket that replaces the one the client
	// sent (decentralization-spec S10.4).
	TicketHeader = "X-Tether-Token"
)

var (
	errUnauthenticated = connect.NewError(connect.CodeUnauthenticated, l10n.T("Sign-in required"))
	errLoggedOut       = connect.NewError(connect.CodeUnauthenticated, l10n.T("Signed out at this entry; sign in again"))
)

// Roster lists the devices that may sign in (decentralization-spec S8.7).
type Roster interface {
	// Current returns the members in effect.
	Current() *roster.Roster
	// Admit signs a statement adding m and takes it in.
	Admit(m *rosterv1.Member) error
	// Remove signs the statements taking out the member with role and id
	// and takes them in. A device taken out has Cut called on it.
	Remove(role rosterv1.Role, id string) error
}

type Auth struct {
	key      *ecdsa.PrivateKey
	spki     []byte
	tlsCert  tls.Certificate
	instance string
	store    *store.Store
	parties  map[string]*webauthn.WebAuthn
	publish  func(*hubv1.Event)
	roster   Roster

	mu           sync.Mutex
	codeReserved func(string) bool
	bootstrap    *bootstrapToken
	pairings     map[string]*pairing
	logins       map[string]*login
	starts       []time.Time
	active       map[string]map[*activeRequest]struct{}
	// seen is when each device signed in with a ticket was last recorded
	// as seen.
	seen map[string]time.Time

	passwordEnrollMu sync.Mutex
	passwordAttempts passwordAttempts
}

// New loads the hub's identity key from keyPath, creating it on first use.
// origins are the web origins passkeys may be used from.
func New(keyPath string, st *store.Store, origins []string, publish func(*hubv1.Event)) (*Auth, error) {
	key, err := loadOrCreateKey(keyPath)
	if err != nil {
		return nil, err
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	cert, err := nodeauth.SelfSignedCert(key, "tether-hub")
	if err != nil {
		return nil, err
	}
	parties := make(map[string]*webauthn.WebAuthn)
	for _, origin := range origins {
		if parties[origin], err = newParty(origin); err != nil {
			return nil, fmt.Errorf("origin %q: %w", origin, err)
		}
	}
	if err := st.PruneTicketLogouts(time.Now()); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(spki)
	return &Auth{
		key:      key,
		spki:     spki,
		tlsCert:  cert,
		instance: hex.EncodeToString(sum[:])[:16],
		store:    st,
		parties:  parties,
		publish:  publish,
		pairings: make(map[string]*pairing),
		logins:   make(map[string]*login),
		active:   make(map[string]map[*activeRequest]struct{}),
		seen:     make(map[string]time.Time),
	}, nil
}

func loadOrCreateKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		pemData := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		return key, os.WriteFile(path, pemData, 0o600)
	}
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s holds no PEM block", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s holds no ECDSA key", path)
	}
	return key, nil
}

// Hello signs the caller's nonce with the hub's identity key.
func (a *Auth) Hello(nonce []byte) (*hubv1.HelloResponse, error) {
	ts := time.Now().UnixMilli()
	sig, err := a.Sign(nodeauth.HelloMessage(nonce, ts))
	if err != nil {
		return nil, err
	}
	return &hubv1.HelloResponse{InstanceId: a.instance, PublicKey: a.spki, Timestamp: ts, Signature: sig}, nil
}

// PublicKeySPKI returns the hub's P-256 identity public key in SPKI DER form.
func (a *Auth) PublicKeySPKI() []byte { return a.spki }

// TLSCert returns the self-signed certificate wrapping the hub's identity key
// for pinned-key TLS 1.3 authentication inside /nodes-connect WebSockets.
func (a *Auth) TLSCert() tls.Certificate { return a.tlsCert }

// Sign signs sha256(msg) with the hub's P-256 identity key.
func (a *Auth) Sign(msg string) ([]byte, error) { return nodeauth.Sign(a.key, msg) }

// Key returns the hub's identity key, which signs its roster statements.
func (a *Auth) Key() *ecdsa.PrivateKey { return a.key }

// SetRoster sets where devices are listed; call it before serving.
func (a *Auth) SetRoster(r Roster) { a.roster = r }

// ClientAddr returns the caller's address recorded by Auth.Wrap.
func ClientAddr(ctx context.Context) string { return infoOf(ctx).remoteAddr }

// SetCodeReserved registers an external check (e.g. pending node enrollments)
// so device pairings never allocate a 6-digit code already in use.
func (a *Auth) SetCodeReserved(fn func(string) bool) {
	a.mu.Lock()
	a.codeReserved = fn
	a.mu.Unlock()
}

// HasPairingCode reports whether code is currently held by a pending pairing.
func (a *Auth) HasPairingCode(code string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	for _, p := range a.pendingLocked() {
		if p.code == code {
			return true
		}
	}
	return false
}

// issue signs a ticket for the device (decentralization-spec S10.2).
func (a *Auth) issue(device *roster.Member) (*hubv1.SignIn, error) {
	ticket, t, err := roster.IssueTicket(a.key, device.ID, time.Now())
	if err != nil {
		return nil, err
	}
	d, err := a.deviceProto(device)
	if err != nil {
		return nil, err
	}
	return &hubv1.SignIn{Token: ticket, Device: d, ExpireTime: t.ExpireTime}, nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// tokenOf reads the token of a request, the bearer token else the cookie,
// and reports whether it came in the cookie.
func tokenOf(authorization, cookies string) (string, bool) {
	if t, ok := strings.CutPrefix(authorization, "Bearer "); ok {
		return t, false
	}
	parsed, err := http.ParseCookie(cookies)
	if err != nil {
		return "", false
	}
	for _, c := range parsed {
		if c.Name == CookieName {
			return c.Value, true
		}
	}
	return "", false
}

// device returns the device a token signs in, and whether the response is
// to carry a fresh ticket: the token is a ticket issued over a day ago, or
// a legacy token (decentralization-spec S10.3, S10.4, S10.7).
func (a *Auth) device(token string) (*roster.Member, bool, error) {
	if !strings.HasPrefix(token, roster.TicketPrefix) {
		device, err := a.tokenDevice(token)
		return device, true, err
	}
	now := time.Now()
	cur := a.roster.Current()
	t, err := a.ticket(token, cur, now)
	if err != nil {
		return nil, false, err
	}
	device := cur.FindID(rosterv1.Role_ROLE_DEVICE, t.Device)
	if err := a.see(device.ID, now); err != nil {
		return nil, false, err
	}
	return device, now.Sub(t.IssueTime.AsTime()) > renewAfter, nil
}

// ticket returns the ticket in token if this entry accepts it at now: an
// entry cur lists signed it for a device cur lists, it has not expired and
// it was not logged out here (decentralization-spec S10.3).
func (a *Auth) ticket(token string, cur *roster.Roster, now time.Time) (*rosterv1.Ticket, error) {
	t, err := roster.ParseTicket(token)
	if err != nil {
		return nil, err
	}
	if err := cur.CheckTicket(t, now); err != nil {
		return nil, err
	}
	out, err := a.store.TicketLoggedOut(t.Id)
	if err != nil {
		return nil, err
	}
	if out {
		return nil, errLoggedOut
	}
	return t, nil
}

// see records the device as seen at now, at most once an hour like the
// renewal of legacy tokens does.
func (a *Auth) see(deviceID string, now time.Time) error {
	a.mu.Lock()
	recent := now.Sub(a.seen[deviceID]) < renewEvery
	if !recent {
		a.seen[deviceID] = now
	}
	a.mu.Unlock()
	if recent {
		return nil
	}
	return a.store.SetDeviceSeen(deviceID, now)
}

// renew has the response carry a fresh ticket for the device, and keep it
// in the cookie when the request brought its token in one
// (decentralization-spec S10.4).
func (a *Auth) renew(header http.Header, deviceID string, info requestInfo) error {
	ticket, _, err := roster.IssueTicket(a.key, deviceID, time.Now())
	if err != nil {
		return err
	}
	header.Set(TicketHeader, ticket)
	if info.cookie {
		header.Add("Set-Cookie", SessionCookie(ticket, info.secure))
	}
	return nil
}

// logout ends the request's token on this entry: an accepted ticket is
// recorded as logged out until it expires, a legacy token is deleted
// (decentralization-spec S10.6).
func (a *Auth) logout(token string) error {
	if !strings.HasPrefix(token, roster.TicketPrefix) {
		return a.store.DeleteToken(hashToken(token))
	}
	t, err := a.ticket(token, a.roster.Current(), time.Now())
	if err != nil {
		return err
	}
	return a.store.AddTicketLogout(t.Id, t.ExpireTime.AsTime())
}

// tokenDevice returns the device a legacy token belongs to while the roster
// lists it, renewing the token at most once an hour. Legacy tokens are good
// until the next version, which drops this path (decentralization-spec
// S10.7).
func (a *Auth) tokenDevice(token string) (*roster.Member, error) {
	if token == "" {
		return nil, errUnauthenticated
	}
	hash := hashToken(token)
	id, _, renewed, err := a.store.Token(hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	device := a.roster.Current().FindID(rosterv1.Role_ROLE_DEVICE, id)
	if device == nil {
		return nil, errUnauthenticated
	}
	if time.Since(renewed) > renewEvery {
		if err := a.store.RenewToken(hash, id, time.Now().Add(tokenTTL)); err != nil {
			return nil, err
		}
	}
	return device, nil
}

type deviceKey struct{}

// DeviceOf returns the signed-in device of a request that passed Wrap.
func DeviceOf(ctx context.Context) (*roster.Member, bool) {
	d, ok := ctx.Value(deviceKey{}).(*roster.Member)
	return d, ok
}

type requestKey struct{}

// requestInfo is what handlers need from the HTTP request.
type requestInfo struct {
	remoteAddr string
	origin     string
	secure     bool
	trustedTLS bool
	token      string
	// cookie is whether token came in the session cookie.
	cookie bool
}

func infoOf(ctx context.Context) requestInfo {
	info, _ := ctx.Value(requestKey{}).(requestInfo)
	return info
}

// activeRequest is a running request of a device, ended when it is revoked.
type activeRequest struct{ cancel context.CancelFunc }

// Wrap lets public paths through and requires a signed-in device on the
// others, renewing its ticket when due; a stream's renewal goes out with
// the headers that open it. Requests of a device are canceled when the
// device is revoked.
func (a *Auth) Wrap(next http.Handler, public func(path string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedTLS := r.Header.Get("X-Forwarded-Proto") == "https"
		peer, _ := netip.ParseAddr(peerHost(r.RemoteAddr))
		info := requestInfo{
			remoteAddr: clientAddr(r),
			origin:     r.Header.Get("Origin"),
			secure:     r.TLS != nil || forwardedTLS,
			trustedTLS: r.TLS != nil || (peer.IsLoopback() && forwardedTLS),
		}
		info.token, info.cookie = tokenOf(r.Header.Get("Authorization"), r.Header.Get("Cookie"))
		ctx := context.WithValue(r.Context(), requestKey{}, info)
		if public(r.URL.Path) {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		device, renew, err := a.device(info.token)
		if err != nil {
			writeError(w, r, err)
			return
		}
		ctx, cancel := context.WithCancel(context.WithValue(ctx, deviceKey{}, device))
		defer cancel()
		req := &activeRequest{cancel: cancel}
		if !a.track(device.ID, req) {
			writeError(w, r, errUnauthenticated)
			return
		}
		defer a.untrack(device.ID, req)
		if renew {
			if err := a.renew(w.Header(), device.ID, info); err != nil {
				writeError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *Auth) track(deviceID string, r *activeRequest) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.roster.Current().FindID(rosterv1.Role_ROLE_DEVICE, deviceID) == nil {
		return false
	}
	if a.active[deviceID] == nil {
		a.active[deviceID] = make(map[*activeRequest]struct{})
	}
	a.active[deviceID][r] = struct{}{}
	return true
}

func (a *Auth) untrack(deviceID string, r *activeRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.active[deviceID], r)
	if len(a.active[deviceID]) == 0 {
		delete(a.active, deviceID)
	}
}

// Revoke takes a device off the roster, which cuts it off.
func (a *Auth) Revoke(deviceID string) error {
	return a.roster.Remove(rosterv1.Role_ROLE_DEVICE, deviceID)
}

// Cut deletes the tokens of a device the roster no longer lists and ends its
// running requests.
func (a *Auth) Cut(deviceID string) error {
	if err := a.store.DeleteDeviceTokens(deviceID); err != nil {
		return err
	}
	a.mu.Lock()
	running := a.active[deviceID]
	delete(a.active, deviceID)
	a.mu.Unlock()
	for r := range running {
		r.cancel()
	}
	return a.store.DeletePasswordTOTP(deviceID)
}

func peerHost(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	return host
}

// clientAddr returns the best-effort client IP without trusting client-spoofable
// headers:
//   - Direct non-loopback peers (e.g. LAN standalone hub): return TCP peer IP,
//     ignoring all forwarded headers.
//   - Loopback peers (local Cloudflare Tunnel, Tailscale Serve, Nginx/Caddy):
//     take the rightmost valid IP from X-Forwarded-For, which is the entry
//     appended by the local trusted proxy. CF-Connecting-IP, X-Real-IP, and
//     leftmost XFF entries are ignored because clients can spoof them whenever
//     the proxy in front is not Cloudflare.
func clientAddr(r *http.Request) string {
	host := peerHost(r.RemoteAddr)
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if !peer.IsLoopback() {
		return peer.String()
	}
	xffValues := r.Header.Values("X-Forwarded-For")
	for i := len(xffValues) - 1; i >= 0; i-- {
		parts := strings.Split(xffValues[i], ",")
		for j := len(parts) - 1; j >= 0; j-- {
			cand := strings.TrimSpace(parts[j])
			if cand == "" {
				continue
			}
			if ip, err := netip.ParseAddr(cand); err == nil {
				return ip.String()
			}
			// Malformed rightmost entry: do not walk left into client-controlled entries.
			return peer.String()
		}
	}
	return peer.String()
}

var rpcErrors = connecthttp.NewErrorWriter()

// writeError answers an RPC in its protocol's error format, so a streaming
// call ends with an end-stream message a client reads as such, and anything
// else with a plain status.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	if rpcErrors.IsSupported(r) {
		rpcErrors.Write(w, r, err)
		return
	}
	status := http.StatusInternalServerError
	if connect.CodeOf(err) == connect.CodeUnauthenticated {
		status = http.StatusUnauthorized
	}
	http.Error(w, err.Error(), status)
}

// SessionCookie keeps a token in the browser; an empty token clears it.
func SessionCookie(token string, secure bool) string {
	c := &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(roster.TicketTTL.Seconds()),
	}
	if token == "" {
		c.MaxAge = -1
	}
	return c.String()
}

// deviceProto describes a device with when it was last seen here.
func (a *Auth) deviceProto(d *roster.Member) (*hubv1.Device, error) {
	seen, err := a.store.DevicesSeen()
	if err != nil {
		return nil, err
	}
	return deviceProto(d, seen), nil
}

// deviceProto describes a device with when it was last seen here, if it was.
func deviceProto(d *roster.Member, seen map[string]time.Time) *hubv1.Device {
	kind := hubv1.DeviceKind_DEVICE_KIND_DEVICE_KEY
	switch {
	case d.Proto.PasswordTotp:
		kind = hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP
	case d.Proto.Passkey != "":
		kind = hubv1.DeviceKind_DEVICE_KIND_PASSKEY
	}
	out := &hubv1.Device{Name: "devices/" + d.ID, Title: d.Proto.Title, Kind: kind, CreateTime: d.Proto.CreateTime}
	if t, ok := seen[d.ID]; ok {
		out.LastSeenTime = timestamppb.New(t)
	}
	return out
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
