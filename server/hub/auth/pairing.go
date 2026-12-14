package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"google.golang.org/protobuf/types/known/timestamppb"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/roster"
	"github.com/kheesu/tether/server/internal/totp"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	pairingTTL   = 3 * time.Minute
	loginTTL     = 2 * time.Minute
	awaitTimeout = 25 * time.Second
	maxPending   = 3
	startWindow  = 10 * time.Minute
	maxStarts    = 10
)

// bootstrapTTL is how long a first-device bootstrap link stays valid.
var bootstrapTTL = 10 * time.Minute

type bootstrapToken struct {
	hash    [32]byte
	expires time.Time
}

// pairing is a device waiting to be let in. It is proven once the device
// showed it holds its credential, and decided by the owner.
type pairing struct {
	id         string
	code       string
	title      string
	kind       hubv1.DeviceKind
	remoteAddr string
	expires    time.Time

	// device keys
	publicKey *ecdsa.PublicKey
	spki      []byte
	challenge []byte
	// passkeys
	origin     string
	user       *passkeyUser
	session    *webauthn.SessionData
	credential *webauthn.Credential

	// bootstrap holds the sha256 hash of a bootstrap token accepted at
	// StartPairing so FinishPairing can auto-approve once the proof checks.
	bootstrap *[32]byte
	// Password and TOTP setup has a private browser token and starts after
	// the administrator approves the pairing.
	passwordSetup *passwordSetup

	proven bool
	state  hubv1.PairingState
	// member is the device's roster member once approved.
	member  *rosterv1.Member
	decided chan struct{}
}

func (p *pairing) proto() *hubv1.Pairing {
	return &hubv1.Pairing{
		Pairing:    p.id,
		Title:      p.title,
		Kind:       p.kind,
		Code:       p.code,
		RemoteAddr: p.remoteAddr,
		Proven:     p.proven,
		ExpireTime: timestamppb.New(p.expires),
	}
}

// CreateBootstrap makes a one-time first-device token, replacing any earlier
// one, while the roster holds no devices.
func (a *Auth) CreateBootstrap(origin string) (*hubv1.CreateBootstrapResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.roster.Current().Members(rosterv1.Role_ROLE_DEVICE)) > 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Devices are already paired, so a first-device pairing link can't be made"))
	}
	token := b64(randomBytes(32))
	expires := time.Now().Add(bootstrapTTL)
	a.bootstrap = &bootstrapToken{hash: sha256.Sum256([]byte(token)), expires: expires}
	res := &hubv1.CreateBootstrapResponse{
		Token:      token,
		ExpireTime: timestamppb.New(expires),
	}
	if origin != "" {
		res.Url = strings.TrimRight(origin, "/") + "/#bootstrap=" + token
	}
	return res, nil
}

func (a *Auth) matchesBootstrapLocked(hash [32]byte, now time.Time) bool {
	return a.bootstrap != nil &&
		!now.After(a.bootstrap.expires) &&
		len(a.roster.Current().Members(rosterv1.Role_ROLE_DEVICE)) == 0 &&
		subtle.ConstantTimeCompare(hash[:], a.bootstrap.hash[:]) == 1
}

// StartPairing opens a pairing and asks the device to prove its credential.
func (a *Auth) StartPairing(req *hubv1.StartPairingRequest, info requestInfo) (*hubv1.StartPairingResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	p, err := a.newPairingLocked(req.Title, info, now)
	if err != nil {
		return nil, err
	}
	if req.Bootstrap != "" {
		sum := sha256.Sum256([]byte(req.Bootstrap))
		if a.matchesBootstrapLocked(sum, now) {
			p.bootstrap = &sum
		}
	}
	res := &hubv1.StartPairingResponse{Pairing: p.id, Code: p.code, ExpireTime: timestamppb.New(p.expires)}
	switch cred := req.Credential.(type) {
	case *hubv1.StartPairingRequest_DeviceKey:
		pub, err := parseDeviceKey(cred.DeviceKey)
		if err != nil {
			return nil, err
		}
		p.kind, p.publicKey, p.spki = hubv1.DeviceKind_DEVICE_KIND_DEVICE_KEY, pub, cred.DeviceKey
		p.challenge = randomBytes(32)
		res.ProofRequest = &hubv1.StartPairingResponse_Challenge{Challenge: p.challenge}
	case *hubv1.StartPairingRequest_Passkey:
		party, err := a.party(info.origin)
		if err != nil {
			return nil, err
		}
		p.kind, p.origin = hubv1.DeviceKind_DEVICE_KIND_PASSKEY, info.origin
		p.user = &passkeyUser{id: ids.New(), title: req.Title}
		creation, session, err := party.BeginRegistration(p.user,
			webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
			webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
				ResidentKey:      protocol.ResidentKeyRequirementRequired,
				UserVerification: protocol.VerificationRequired,
			}),
		)
		if err != nil {
			return nil, err
		}
		options, err := json.Marshal(creation.Response)
		if err != nil {
			return nil, err
		}
		p.session = session
		res.ProofRequest = &hubv1.StartPairingResponse_PasskeyCreationOptions{PasskeyCreationOptions: string(options)}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "a pairing needs a credential")
	}
	a.pairings[p.id] = p
	a.publishPairingsLocked()
	return res, nil
}

func (a *Auth) newPairingLocked(title string, info requestInfo, now time.Time) (*pairing, error) {
	a.pruneLocked(now)
	a.starts = slices.DeleteFunc(a.starts, func(t time.Time) bool { return now.Sub(t) > startWindow })
	if len(a.starts) >= maxStarts || len(a.pendingLocked()) >= maxPending {
		return nil, connect.NewError(connect.CodeResourceExhausted, l10n.T("Too many pairing requests; try again later"))
	}
	a.starts = append(a.starts, now)
	return &pairing{
		id: ids.New(), code: a.uniqueSixDigitsLocked(), title: title,
		remoteAddr: info.remoteAddr, origin: info.origin,
		expires: now.Add(pairingTTL), state: hubv1.PairingState_PAIRING_STATE_PENDING,
		decided: make(chan struct{}),
	}, nil
}

// FinishPairing checks the device's proof of its credential.
func (a *Auth) FinishPairing(req *hubv1.FinishPairingRequest, info requestInfo) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, err := a.pendingPairingLocked(req.Pairing)
	if err != nil {
		return err
	}
	switch proof := req.Proof.(type) {
	case *hubv1.FinishPairingRequest_Signature:
		if p.kind != hubv1.DeviceKind_DEVICE_KIND_DEVICE_KEY {
			return connect.NewError(connect.CodeInvalidArgument, "this pairing expects a passkey")
		}
		msg := fmt.Sprintf("tether-pair-v1\n%s\n%s", p.id, b64(p.challenge))
		if !verify(p.publicKey, msg, proof.Signature) {
			return connect.NewError(connect.CodePermissionDenied, l10n.T("Wrong signature"))
		}
	case *hubv1.FinishPairingRequest_PasskeyCredential:
		if p.kind != hubv1.DeviceKind_DEVICE_KIND_PASSKEY {
			return connect.NewError(connect.CodeInvalidArgument, "this pairing expects a device key")
		}
		if info.origin != p.origin {
			return connect.NewError(connect.CodePermissionDenied, l10n.T("The passkey comes from another address"))
		}
		parsed, err := protocol.ParseCredentialCreationResponseBytes([]byte(proof.PasskeyCredential))
		if err != nil {
			return connect.Errorf(connect.CodeInvalidArgument, "passkey: %v", err)
		}
		party, err := a.party(p.origin)
		if err != nil {
			return err
		}
		cred, err := party.CreateCredential(p.user, *p.session, parsed)
		if err != nil {
			return connect.Errorf(connect.CodePermissionDenied, "passkey: %v", err)
		}
		p.credential = cred
	default:
		return connect.NewError(connect.CodeInvalidArgument, "a pairing needs a proof")
	}
	p.proven = true
	now := time.Now()
	if p.bootstrap != nil && a.matchesBootstrapLocked(*p.bootstrap, now) {
		a.bootstrap = nil
		if err := a.approveLocked(p, now); err != nil {
			return err
		}
		slog.Info("first device approved via bootstrap", "title", p.title, "from", p.remoteAddr)
		a.publishPairingsLocked()
		return nil
	}
	slog.Info("a device waits for approval", "title", p.title, "from", p.remoteAddr, "code", p.code,
		"approve", "tether-hub approve "+p.code)
	a.publishPairingsLocked()
	return nil
}

// DecidePairing lets the owner approve or deny a pairing, named by id or code.
// An approved device joins once it collects its sign-in with AwaitPairing.
func (a *Auth) decidePairing(ref string, approve, admin bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.pruneLocked(now)
	var p *pairing
	for _, candidate := range a.pendingLocked() {
		if candidate.id == ref || candidate.code == ref {
			p = candidate
		}
	}
	if p == nil {
		return connect.NewError(connect.CodeNotFound, l10n.T("No such pairing request; it may have expired"))
	}
	if !approve {
		p.state = hubv1.PairingState_PAIRING_STATE_DENIED
		close(p.decided)
		a.publishPairingsLocked()
		return nil
	}
	if p.passwordSetup != nil {
		if !admin || ref != p.code {
			return connect.NewError(connect.CodePermissionDenied, l10n.T("Approve password setup with its six-digit code on the hub's own machine"))
		}
	} else if !p.proven {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("This device hasn't finished verifying, so it can't be approved"))
	}
	if err := a.approveLocked(p, now); err != nil {
		return err
	}
	a.publishPairingsLocked()
	return nil
}

func (a *Auth) approveLocked(p *pairing, now time.Time) error {
	p.member = &rosterv1.Member{Role: rosterv1.Role_ROLE_DEVICE, Title: p.title, CreateTime: timestamppb.New(now)}
	switch p.kind {
	case hubv1.DeviceKind_DEVICE_KIND_DEVICE_KEY:
		p.member.Id, p.member.PublicKey = ids.New(), p.spki
	case hubv1.DeviceKind_DEVICE_KIND_PASSKEY:
		cred, err := json.Marshal(p.credential)
		if err != nil {
			return err
		}
		p.member.Id, p.member.Passkey = p.user.id, string(cred)
	case hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP:
		p.member = nil
		p.passwordSetup.secret = totp.NewSecret()
	}
	p.state = hubv1.PairingState_PAIRING_STATE_APPROVED
	p.expires = now.Add(pairingTTL)
	close(p.decided)
	return nil
}

// AwaitPairing waits for the owner's decision; the first call after approval
// signs the device in.
func (a *Auth) AwaitPairing(done <-chan struct{}, id string) (*hubv1.AwaitPairingResponse, error) {
	a.mu.Lock()
	p, ok := a.pairings[id]
	if ok && p.passwordSetup != nil {
		a.mu.Unlock()
		return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("This pairing requires authenticator setup"))
	}
	var expires time.Time
	if ok {
		expires = p.expires
	}
	a.mu.Unlock()
	if !ok {
		return &hubv1.AwaitPairingResponse{State: hubv1.PairingState_PAIRING_STATE_EXPIRED}, nil
	}
	waitForDecision(done, p.decided, expires)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	if a.pairings[id] != p { // expired, or finished by another call
		return &hubv1.AwaitPairingResponse{State: hubv1.PairingState_PAIRING_STATE_EXPIRED}, nil
	}
	res := &hubv1.AwaitPairingResponse{State: p.state}
	switch p.state {
	case hubv1.PairingState_PAIRING_STATE_APPROVED:
		// The device joins when it collects its sign-in, so an approval it
		// never collects leaves nothing behind.
		if err := a.roster.Admit(p.member); err != nil {
			return nil, err
		}
		if err := a.store.SetDeviceSeen(p.member.Id, time.Now()); err != nil {
			return nil, err
		}
		signIn, err := a.issue(a.admitted(p.member))
		if err != nil {
			return nil, err
		}
		delete(a.pairings, id)
		res.SignIn = signIn
	case hubv1.PairingState_PAIRING_STATE_DENIED:
		delete(a.pairings, id)
	}
	return res, nil
}

func waitForDecision(done, decided <-chan struct{}, expires time.Time) {
	select {
	case <-decided:
	case <-time.After(min(awaitTimeout, time.Until(expires))):
	case <-done:
	}
}

// admitted returns the roster's member for the device m admitted: the
// roster merges admissions of one device key into one member, whose id
// comes from the admission with the smallest tag.
func (a *Auth) admitted(m *rosterv1.Member) *roster.Member {
	r := a.roster.Current()
	if m.Passkey != "" {
		return r.FindID(rosterv1.Role_ROLE_DEVICE, m.Id)
	}
	return r.FindKey(rosterv1.Role_ROLE_DEVICE, m.PublicKey)
}

// Pairings lists the pairings waiting for the owner.
func (a *Auth) Pairings() []*hubv1.Pairing {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	var out []*hubv1.Pairing
	for _, p := range a.pendingLocked() {
		out = append(out, p.proto())
	}
	return out
}

func (a *Auth) pendingLocked() []*pairing {
	var out []*pairing
	for _, p := range a.pairings {
		if p.state == hubv1.PairingState_PAIRING_STATE_PENDING {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(x, y *pairing) int { return x.expires.Compare(y.expires) })
	return out
}

func (a *Auth) pendingPairingLocked(id string) (*pairing, error) {
	a.pruneLocked(time.Now())
	p, ok := a.pairings[id]
	if !ok || p.state != hubv1.PairingState_PAIRING_STATE_PENDING {
		return nil, connect.NewError(connect.CodeNotFound, l10n.T("The pairing expired; start again"))
	}
	return p, nil
}

// pruneLocked drops expired pairings and logins; a pending pairing that
// expires wakes its waiter.
func (a *Auth) pruneLocked(now time.Time) {
	if a.bootstrap != nil && now.After(a.bootstrap.expires) {
		a.bootstrap = nil
	}
	changed := false
	for id, p := range a.pairings {
		if now.After(p.expires) {
			if p.state == hubv1.PairingState_PAIRING_STATE_PENDING {
				p.state = hubv1.PairingState_PAIRING_STATE_EXPIRED
				close(p.decided)
				changed = true
			}
			delete(a.pairings, id)
		}
	}
	for id, l := range a.logins {
		if now.After(l.expires) {
			delete(a.logins, id)
		}
	}
	if changed {
		a.publishPairingsLocked()
	}
}

func (a *Auth) publishPairingsLocked() {
	var list []*hubv1.Pairing
	for _, p := range a.pendingLocked() {
		list = append(list, p.proto())
	}
	a.publish(&hubv1.Event{Kind: &hubv1.Event_Pairings{Pairings: &hubv1.PairingsChanged{Pairings: list}}})
}

// login is a sign-in waiting for the device's proof.
type login struct {
	expires time.Time
	// device keys
	device    *roster.Member
	challenge []byte
	// passkeys
	origin  string
	session *webauthn.SessionData
}

func (a *Auth) StartLogin(req *hubv1.StartLoginRequest, info requestInfo) (*hubv1.StartLoginResponse, error) {
	l := &login{expires: time.Now().Add(loginTTL)}
	res := &hubv1.StartLoginResponse{Login: ids.New()}
	switch cred := req.Credential.(type) {
	case *hubv1.StartLoginRequest_Device:
		id, ok := strings.CutPrefix(cred.Device, "devices/")
		if !ok {
			return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a device name", cred.Device)
		}
		device := a.roster.Current().FindID(rosterv1.Role_ROLE_DEVICE, id)
		if device == nil || device.Proto.Passkey != "" || device.Proto.PasswordTotp {
			return nil, connect.NewError(connect.CodeNotFound, l10n.T("This device isn't paired, or was removed"))
		}
		l.device, l.challenge = device, randomBytes(32)
		res.ProofRequest = &hubv1.StartLoginResponse_Challenge{Challenge: l.challenge}
	case *hubv1.StartLoginRequest_Passkey:
		party, err := a.party(info.origin)
		if err != nil {
			return nil, err
		}
		assertion, session, err := party.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
		if err != nil {
			return nil, err
		}
		options, err := json.Marshal(assertion.Response)
		if err != nil {
			return nil, err
		}
		l.origin, l.session = info.origin, session
		res.ProofRequest = &hubv1.StartLoginResponse_PasskeyRequestOptions{PasskeyRequestOptions: string(options)}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "a login needs a credential")
	}
	a.mu.Lock()
	a.pruneLocked(time.Now())
	a.logins[res.Login] = l
	a.mu.Unlock()
	return res, nil
}

func (a *Auth) FinishLogin(req *hubv1.FinishLoginRequest, info requestInfo) (*hubv1.SignIn, error) {
	a.mu.Lock()
	a.pruneLocked(time.Now())
	l, ok := a.logins[req.Login]
	delete(a.logins, req.Login)
	a.mu.Unlock()
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, l10n.T("The sign-in expired; try again"))
	}
	switch proof := req.Proof.(type) {
	case *hubv1.FinishLoginRequest_Signature:
		if l.challenge == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "this login expects a passkey")
		}
		pub, err := parseDeviceKey(l.device.Proto.PublicKey)
		if err != nil {
			return nil, err
		}
		if !verify(pub, fmt.Sprintf("tether-login-v1\n%s\n%s", req.Login, b64(l.challenge)), proof.Signature) {
			return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("Wrong signature"))
		}
		return a.issue(l.device)
	case *hubv1.FinishLoginRequest_PasskeyAssertion:
		if l.session == nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "this login expects a device key")
		}
		if info.origin != l.origin {
			return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("The passkey comes from another address"))
		}
		return a.finishPasskeyLogin(l, proof.PasskeyAssertion)
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "a login needs a proof")
	}
}

func (a *Auth) finishPasskeyLogin(l *login, assertion string) (*hubv1.SignIn, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(assertion))
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "passkey: %v", err)
	}
	party, err := a.party(l.origin)
	if err != nil {
		return nil, err
	}
	var device *roster.Member
	unknown := false
	// The roster keeps the credential as approved, so its sign count does
	// not move with logins.
	_, _, err = party.ValidatePasskeyLogin(func(_, userHandle []byte) (webauthn.User, error) {
		device = a.roster.Current().FindID(rosterv1.Role_ROLE_DEVICE, string(userHandle))
		if device == nil || device.Proto.Passkey == "" {
			unknown = true
			return nil, fmt.Errorf("unknown passkey")
		}
		return passkeyUserOf(device)
	}, *l.session, parsed)
	if unknown {
		return nil, connect.NewError(connect.CodeNotFound, l10n.T("This passkey can't sign in: the device was removed or isn't paired. Pair again"))
	}
	if err != nil {
		return nil, connect.Errorf(connect.CodePermissionDenied, l10n.T("Passkey verification failed: %v"), err)
	}
	return a.issue(device)
}

// party is the WebAuthn relying party for a web origin the hub serves.
func (a *Auth) party(origin string) (*webauthn.WebAuthn, error) {
	party, ok := a.parties[origin]
	if !ok {
		return nil, connect.Errorf(connect.CodeFailedPrecondition,
			l10n.T("Passkeys only work at the configured addresses; %q isn't in the hub's --origin"), origin)
	}
	return party, nil
}

func newParty(origin string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{RPID: u.Hostname(), RPDisplayName: "Tether", RPOrigins: []string{origin}})
}

// passkeyUser is a passkey device as WebAuthn sees it: a user of its own,
// whose handle is the device id.
type passkeyUser struct {
	id          string
	title       string
	credentials []webauthn.Credential
}

func passkeyUserOf(d *roster.Member) (*passkeyUser, error) {
	var cred webauthn.Credential
	if err := json.Unmarshal([]byte(d.Proto.Passkey), &cred); err != nil {
		return nil, err
	}
	return &passkeyUser{id: d.ID, title: d.Proto.Title, credentials: []webauthn.Credential{cred}}, nil
}

func (u *passkeyUser) WebAuthnID() []byte                         { return []byte(u.id) }
func (u *passkeyUser) WebAuthnName() string                       { return u.title }
func (u *passkeyUser) WebAuthnDisplayName() string                { return u.title }
func (u *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func parseDeviceKey(spki []byte) (*ecdsa.PublicKey, error) {
	parsed, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "device key: %v", err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, connect.NewError(connect.CodeInvalidArgument, "device key must be P-256")
	}
	return pub, nil
}

func verify(pub *ecdsa.PublicKey, msg string, sig []byte) bool {
	digest := sha256.Sum256([]byte(msg))
	return ecdsa.VerifyASN1(pub, digest[:], sig)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func (a *Auth) uniqueSixDigitsLocked() string {
	for {
		c := sixDigits()
		used := false
		for _, p := range a.pendingLocked() {
			if p.code == c {
				used = true
				break
			}
		}
		if used {
			continue
		}
		if a.codeReserved != nil && a.codeReserved(c) {
			continue
		}
		return c
	}
}

func sixDigits() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
	return fmt.Sprintf("%06d", n.Int64())
}
