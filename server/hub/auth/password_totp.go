package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"database/sql"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/crypto/argon2"
	"google.golang.org/protobuf/types/known/timestamppb"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/hub/store"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/roster"
	"github.com/kheesu/tether/server/internal/totp"
)

const (
	passwordMaxBytes = 1024
	passwordSaltSize = 16
	passwordHashSize = 32
)

var passwordUsername = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// PasswordTOTPService serves the public browser-only login methods.
func (a *Auth) PasswordTOTPService() hubv1connect.PasswordTOTPServiceHandler {
	return passwordTOTPService{a}
}

type passwordTOTPService struct{ a *Auth }

func (s passwordTOTPService) GetPasswordTOTPStatus(ctx context.Context, _ *hubv1.GetPasswordTOTPStatusRequest) (*hubv1.GetPasswordTOTPStatusResponse, error) {
	if !s.a.passwordOriginAllowed(infoOf(ctx)) {
		return &hubv1.GetPasswordTOTPStatusResponse{}, nil
	}
	ids, err := s.a.store.PasswordTOTPDevices()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if s.a.passwordDevice(id) != nil {
			return &hubv1.GetPasswordTOTPStatusResponse{CanSignIn: true, CanEnroll: true}, nil
		}
	}
	return &hubv1.GetPasswordTOTPStatusResponse{CanEnroll: true}, nil
}

func (s passwordTOTPService) SignInWithPasswordTOTP(ctx context.Context, req *hubv1.SignInWithPasswordTOTPRequest) (*hubv1.SignInWithPasswordTOTPResponse, error) {
	passwordResponseNoStore(ctx)
	info := infoOf(ctx)
	if !s.a.passwordOriginAllowed(info) {
		return nil, connect.Errorf(connect.CodePermissionDenied, "%s", l10n.T("Sign in from the hub's configured HTTPS address"))
	}
	signIn, err := s.a.signInWithPasswordTOTP(req, info.remoteAddr, time.Now())
	if err != nil {
		return nil, err
	}
	setCookie(ctx, signIn.Token)
	return &hubv1.SignInWithPasswordTOTPResponse{Device: signIn.Device}, nil
}

func (a *Auth) passwordOriginAllowed(info requestInfo) bool {
	if a.parties[info.origin] == nil {
		return false
	}
	if strings.HasPrefix(info.origin, "https://") {
		return info.trustedTLS
	}
	peer, err := netip.ParseAddr(info.remoteAddr)
	return err == nil && peer.IsLoopback() && strings.HasPrefix(info.origin, "http://localhost:")
}

func (a *Auth) passwordDevice(id string) *roster.Member {
	device := a.roster.Current().FindID(rosterv1.Role_ROLE_DEVICE, id)
	if device == nil || !device.Proto.PasswordTotp {
		return nil
	}
	return device
}

func (a *Auth) enrollPasswordTOTP(username, password string, secret []byte, step int64, now time.Time) (*roster.Member, error) {
	a.passwordEnrollMu.Lock()
	defer a.passwordEnrollMu.Unlock()
	previous, err := a.store.PasswordTOTP(username)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	case a.passwordDevice(previous.DeviceID) != nil:
		return nil, connect.Errorf(connect.CodeAlreadyExists, "%s", l10n.T("This username is already enrolled"))
	default:
		if err := a.store.DeletePasswordTOTP(previous.DeviceID); err != nil {
			return nil, err
		}
	}

	// Keep a distinct public identity for roster evaluators on older peers.
	// The private key is discarded, so no device-key login can use it.
	identity, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	spki, err := x509.MarshalPKIXPublicKey(&identity.PublicKey)
	if err != nil {
		return nil, err
	}
	id := ids.New()
	aead, err := a.passwordSecretCipher()
	if err != nil {
		return nil, err
	}
	salt := make([]byte, passwordSaltSize)
	rand.Read(salt)
	credential := store.PasswordTOTP{
		DeviceID: id,
		Salt:     salt,
		Hash:     passwordDigest(password, salt),
		Secret:   aead.Seal(nil, nil, secret, []byte(id)),
	}
	if err := a.store.AddPasswordTOTP(username, credential, step); err != nil {
		return nil, err
	}
	member := &rosterv1.Member{
		Role: rosterv1.Role_ROLE_DEVICE, Id: id, Title: username,
		PublicKey: spki, PasswordTotp: true, CreateTime: timestamppb.New(now),
	}
	err = a.roster.Admit(member)
	device := a.admitted(member)
	if err != nil {
		// Admission may have committed before a later roster update failed.
		if device == nil {
			err = errors.Join(err, a.store.DeletePasswordTOTP(id))
		}
		return nil, err
	}
	if device == nil {
		return nil, connect.NewError(connect.CodeAborted, l10n.T("The hub could not enroll this device"))
	}
	return device, nil
}

func (a *Auth) signInWithPasswordTOTP(req *hubv1.SignInWithPasswordTOTPRequest, address string, now time.Time) (*hubv1.SignIn, error) {
	invalid := func() error {
		return connect.Errorf(connect.CodeUnauthenticated, "%s", l10n.T("Invalid username, password or authenticator code"))
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if !passwordUsername.MatchString(username) || len(req.Password) == 0 || len(req.Password) > passwordMaxBytes || len(req.Code) != 6 {
		return nil, invalid()
	}
	if !a.passwordAttempts.begin(address, username, now) {
		return nil, connect.Errorf(connect.CodeResourceExhausted, "%s", l10n.T("Too many sign-in attempts. Try again in a minute"))
	}
	defer a.passwordAttempts.done()

	credential, err := a.store.PasswordTOTP(username)
	if errors.Is(err, sql.ErrNoRows) {
		// Run the same password work for unknown usernames.
		credential.Salt = make([]byte, passwordSaltSize)
		credential.Hash = make([]byte, passwordHashSize)
	} else if err != nil {
		return nil, err
	}
	passwordOK := subtle.ConstantTimeCompare(passwordDigest(req.Password, credential.Salt), credential.Hash) == 1
	device := a.passwordDevice(credential.DeviceID)
	if !passwordOK || device == nil {
		return nil, invalid()
	}
	aead, err := a.passwordSecretCipher()
	if err != nil {
		return nil, err
	}
	secret, err := aead.Open(nil, nil, credential.Secret, []byte(credential.DeviceID))
	if err != nil {
		return nil, err
	}
	step, ok := totp.Match(secret, req.Code, now)
	if !ok {
		return nil, invalid()
	}
	used, err := a.store.UsePasswordTOTPStep(credential.DeviceID, step)
	if err != nil {
		return nil, err
	}
	if !used || a.passwordDevice(credential.DeviceID) == nil {
		return nil, invalid()
	}
	return a.issue(device)
}

func passwordDigest(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 32*1024, 1, passwordHashSize)
}

func (a *Auth) passwordSecretCipher() (cipher.AEAD, error) {
	private, err := a.key.Bytes()
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, private, nil, "tether-password-totp/v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Bound both password work and code guesses, including concurrent requests
// and attempts spread across many source addresses.
type passwordAttempts struct {
	mu       sync.Mutex
	started  time.Time
	total    int
	running  int
	address  map[string]int
	username map[string]int
}

func (p *passwordAttempts) begin(address, username string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started.IsZero() || now.Sub(p.started) >= time.Minute {
		p.started, p.total = now, 0
		p.address, p.username = make(map[string]int), make(map[string]int)
	}
	if p.running >= 4 || p.total >= 60 || p.address[address] >= 12 || p.username[username] >= 5 {
		return false
	}
	p.running++
	p.total++
	p.address[address]++
	p.username[username]++
	return true
}

func (p *passwordAttempts) done() {
	p.mu.Lock()
	p.running--
	p.mu.Unlock()
}
