package auth

import (
	"context"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/internal/roster"

	"github.com/kheesu/tether/server/internal/l10n"
)

// AuthService answers the hub's public AuthService.
func (a *Auth) AuthService() hubv1connect.AuthServiceHandler { return authService{a} }

// DeviceService answers DeviceService for a signed-in device.
func (a *Auth) DeviceService() hubv1connect.DeviceServiceHandler { return deviceService{a: a} }

// AdminDeviceService answers DeviceService for the owner on the admin socket.
func (a *Auth) AdminDeviceService(origin string) hubv1connect.DeviceServiceHandler {
	return deviceService{a: a, admin: true, origin: origin}
}

type authService struct{ a *Auth }

func (s authService) Hello(ctx context.Context, req *hubv1.HelloRequest) (*hubv1.HelloResponse, error) {
	return s.a.Hello(req.Nonce)
}

func (s authService) Me(ctx context.Context, _ *hubv1.MeRequest) (*hubv1.MeResponse, error) {
	device, _, err := s.a.device(infoOf(ctx).token)
	if err != nil {
		return nil, err
	}
	d, err := s.a.deviceProto(device)
	if err != nil {
		return nil, err
	}
	return &hubv1.MeResponse{Device: d}, nil
}

func (s authService) StartPairing(ctx context.Context, req *hubv1.StartPairingRequest) (*hubv1.StartPairingResponse, error) {
	return s.a.StartPairing(req, infoOf(ctx))
}

func (s authService) FinishPairing(ctx context.Context, req *hubv1.FinishPairingRequest) (*hubv1.FinishPairingResponse, error) {
	return &hubv1.FinishPairingResponse{}, s.a.FinishPairing(req, infoOf(ctx))
}

func (s authService) AwaitPairing(ctx context.Context, req *hubv1.AwaitPairingRequest) (*hubv1.AwaitPairingResponse, error) {
	res, err := s.a.AwaitPairing(ctx.Done(), req.Pairing)
	if err != nil {
		return nil, err
	}
	if res.SignIn != nil {
		setCookie(ctx, res.SignIn.Token)
	}
	return res, nil
}

func (s authService) StartLogin(ctx context.Context, req *hubv1.StartLoginRequest) (*hubv1.StartLoginResponse, error) {
	return s.a.StartLogin(req, infoOf(ctx))
}

func (s authService) FinishLogin(ctx context.Context, req *hubv1.FinishLoginRequest) (*hubv1.FinishLoginResponse, error) {
	signIn, err := s.a.FinishLogin(req, infoOf(ctx))
	if err != nil {
		return nil, err
	}
	setCookie(ctx, signIn.Token)
	return &hubv1.FinishLoginResponse{SignIn: signIn}, nil
}

func (s authService) Logout(ctx context.Context, _ *hubv1.LogoutRequest) (*hubv1.LogoutResponse, error) {
	if err := s.a.logout(infoOf(ctx).token); err != nil {
		return nil, err
	}
	setCookie(ctx, "")
	return &hubv1.LogoutResponse{}, nil
}

// setCookie keeps the token in a browser; apps read it from the response.
func setCookie(ctx context.Context, token string) {
	call, _ := connect.CallInfoForServerContext(ctx)
	call.ResponseHeader().Add("Set-Cookie", SessionCookie(token, infoOf(ctx).secure))
}

type deviceService struct {
	a      *Auth
	admin  bool
	origin string
}

// CreateBootstrap makes a one-time first-device link over the admin socket.
func (s deviceService) CreateBootstrap(context.Context, *hubv1.CreateBootstrapRequest) (*hubv1.CreateBootstrapResponse, error) {
	if !s.admin {
		return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("The first-device pairing link can only be made on the hub's own machine"))
	}
	return s.a.CreateBootstrap(s.origin)
}

// ListDevices lists the roster's devices in the order they were paired.
func (s deviceService) ListDevices(ctx context.Context, _ *hubv1.ListDevicesRequest) (*hubv1.ListDevicesResponse, error) {
	seen, err := s.a.store.DevicesSeen()
	if err != nil {
		return nil, err
	}
	devices := slices.Clone(s.a.roster.Current().Members(rosterv1.Role_ROLE_DEVICE))
	slices.SortStableFunc(devices, func(x, y *roster.Member) int {
		return x.Proto.CreateTime.AsTime().Compare(y.Proto.CreateTime.AsTime())
	})
	res := &hubv1.ListDevicesResponse{}
	for _, d := range devices {
		res.Devices = append(res.Devices, deviceProto(d, seen))
	}
	return res, nil
}

func (s deviceService) RevokeDevice(ctx context.Context, req *hubv1.RevokeDeviceRequest) (*hubv1.RevokeDeviceResponse, error) {
	id, ok := strings.CutPrefix(req.Name, "devices/")
	if !ok {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "%q is not a device name", req.Name)
	}
	return &hubv1.RevokeDeviceResponse{}, s.a.Revoke(id)
}

func (s deviceService) ListPairings(ctx context.Context, _ *hubv1.ListPairingsRequest) (*hubv1.ListPairingsResponse, error) {
	return &hubv1.ListPairingsResponse{Pairings: s.a.Pairings()}, nil
}

func (s deviceService) DecidePairing(ctx context.Context, req *hubv1.DecidePairingRequest) (*hubv1.DecidePairingResponse, error) {
	return &hubv1.DecidePairingResponse{}, s.a.decidePairing(req.Pairing, req.Approve, s.admin)
}

// ListEntries lists the roster's entries that clients can reach: those with
// an origin (decentralization-spec S9.4).
func (s deviceService) ListEntries(context.Context, *hubv1.ListEntriesRequest) (*hubv1.ListEntriesResponse, error) {
	res := &hubv1.ListEntriesResponse{}
	for _, m := range s.a.roster.Current().Members(rosterv1.Role_ROLE_ENTRY) {
		if m.Proto.Origin != "" {
			res.Entries = append(res.Entries, &hubv1.Entry{Name: "entries/" + m.ID, Title: m.Proto.Title, Origin: m.Proto.Origin, PublicKey: m.Proto.PublicKey})
		}
	}
	return res, nil
}
