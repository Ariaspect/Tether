package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"rsc.io/qr"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/totp"
)

type passwordSetup struct {
	tokenHash [32]byte
	secret    []byte
	attempts  int
	finishing bool
}

func (s passwordTOTPService) StartPasswordTOTPSetup(ctx context.Context, req *hubv1.StartPasswordTOTPSetupRequest) (*hubv1.StartPasswordTOTPSetupResponse, error) {
	passwordResponseNoStore(ctx)
	info := infoOf(ctx)
	if !s.a.passwordOriginAllowed(info) {
		return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("Open the hub's configured HTTPS address to set up an authenticator"))
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if !passwordUsername.MatchString(username) {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("Use a username with up to 64 letters, digits, periods, underscores or hyphens"))
	}
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	p, err := s.a.newPairingLocked(username, info, time.Now())
	if err != nil {
		return nil, err
	}
	token := b64(randomBytes(32))
	p.kind = hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP
	p.passwordSetup = &passwordSetup{tokenHash: sha256.Sum256([]byte(token))}
	s.a.pairings[p.id] = p
	s.a.publishPairingsLocked()
	return &hubv1.StartPasswordTOTPSetupResponse{Pairing: p.id, Code: p.code, SetupToken: token}, nil
}

func (s passwordTOTPService) AwaitPasswordTOTPSetup(ctx context.Context, req *hubv1.AwaitPasswordTOTPSetupRequest) (*hubv1.AwaitPasswordTOTPSetupResponse, error) {
	passwordResponseNoStore(ctx)
	info := infoOf(ctx)
	s.a.mu.Lock()
	p := s.a.findPasswordSetupLocked(req.Pairing, req.SetupToken, info)
	if p == nil {
		s.a.mu.Unlock()
		return &hubv1.AwaitPasswordTOTPSetupResponse{State: hubv1.PairingState_PAIRING_STATE_EXPIRED}, nil
	}
	expires := p.expires
	s.a.mu.Unlock()
	waitForDecision(ctx.Done(), p.decided, expires)

	s.a.mu.Lock()
	p = s.a.findPasswordSetupLocked(req.Pairing, req.SetupToken, info)
	if p == nil {
		s.a.mu.Unlock()
		return &hubv1.AwaitPasswordTOTPSetupResponse{State: hubv1.PairingState_PAIRING_STATE_EXPIRED}, nil
	}
	res := &hubv1.AwaitPasswordTOTPSetupResponse{State: p.state}
	if p.state != hubv1.PairingState_PAIRING_STATE_APPROVED {
		s.a.mu.Unlock()
		return res, nil
	}
	secret := p.passwordSetup.secret
	s.a.mu.Unlock()
	code, err := qr.Encode(totp.ProvisioningURI(p.title, secret), qr.M)
	if err != nil {
		return nil, err
	}
	res.QrPng = code.PNG()
	res.SetupKey = totp.EncodeSecret(secret)
	return res, nil
}

func (s passwordTOTPService) FinishPasswordTOTPSetup(ctx context.Context, req *hubv1.FinishPasswordTOTPSetupRequest) (*hubv1.FinishPasswordTOTPSetupResponse, error) {
	passwordResponseNoStore(ctx)
	p, step, err := s.a.takePasswordSetup(req, infoOf(ctx))
	if err != nil {
		return nil, err
	}
	device, err := s.a.enrollPasswordTOTP(p.title, req.Password, p.passwordSetup.secret, step, time.Now())
	s.a.mu.Lock()
	// After a valid code a fresh approval is required on a failed enrollment.
	delete(s.a.pairings, p.id)
	s.a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	signIn, err := s.a.issue(device)
	if err != nil {
		return nil, err
	}
	setCookie(ctx, signIn.Token)
	return &hubv1.FinishPasswordTOTPSetupResponse{Device: signIn.Device}, nil
}

func (a *Auth) takePasswordSetup(req *hubv1.FinishPasswordTOTPSetupRequest, info requestInfo) (*pairing, int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.findPasswordSetupLocked(req.Pairing, req.SetupToken, info)
	if p == nil || p.state != hubv1.PairingState_PAIRING_STATE_APPROVED || p.passwordSetup.finishing {
		return nil, 0, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Password setup is awaiting approval or has expired"))
	}
	if !utf8.ValidString(req.Password) || utf8.RuneCountInString(req.Password) < 15 || len(req.Password) > passwordMaxBytes {
		return nil, 0, connect.NewError(connect.CodeInvalidArgument, l10n.T("Use a password with at least 15 characters and at most 1024 bytes"))
	}
	setup := p.passwordSetup
	step, ok := totp.Match(setup.secret, req.Code, time.Now())
	if !ok {
		setup.attempts++
		if setup.attempts == 5 {
			delete(a.pairings, p.id)
			return nil, 0, connect.NewError(connect.CodeResourceExhausted, l10n.T("Too many incorrect authenticator codes. Start setup again"))
		}
		return nil, 0, connect.NewError(connect.CodeInvalidArgument, l10n.T("Invalid authenticator code"))
	}
	setup.finishing = true
	return p, step, nil
}

func (a *Auth) findPasswordSetupLocked(id, token string, info requestInfo) *pairing {
	a.pruneLocked(time.Now())
	p := a.pairings[id]
	if p == nil || p.passwordSetup == nil || p.origin != info.origin || !a.passwordOriginAllowed(info) {
		return nil
	}
	hash := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(hash[:], p.passwordSetup.tokenHash[:]) != 1 {
		return nil
	}
	return p
}

func passwordResponseNoStore(ctx context.Context) {
	call, _ := connect.CallInfoForServerContext(ctx)
	call.ResponseHeader().Set("Cache-Control", "no-store")
}
