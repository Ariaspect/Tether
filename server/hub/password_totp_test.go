package hub_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	"github.com/kheesu/tether/server/hub"
)

func TestPasswordTOTPBrowser(t *testing.T) {
	ctx := t.Context()
	const origin = "https://tether.example"
	h, err := hub.New(ctx, hub.Config{
		DataDir: t.TempDir(), NoLocalNode: true, Origin: origin, Origins: []string{origin},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	server := httptest.NewTLSServer(h.Handler())
	t.Cleanup(server.Close)
	adminServer := httptest.NewServer(h.AdminHandler())
	t.Cleanup(adminServer.Close)
	admin := hubv1connect.NewDeviceServiceClient(client(adminServer.URL, ""))
	newBrowser := func(site string) *connect.Client {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		httpClient := &http.Client{Transport: withOrigin{server.Client().Transport, site}, Jar: jar}
		return connect.NewClient(connecthttp.NewTransport(httpClient, server.URL))
	}
	wrongSite := hubv1connect.NewPasswordTOTPServiceClient(newBrowser("https://other.example"))
	if _, err := wrongSite.StartPasswordTOTPSetup(ctx, &hubv1.StartPasswordTOTPSetupRequest{Username: "laptop"}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("setup from a different origin = %v", err)
	}
	owner := newBrowser(origin)
	ownerAuth := hubv1connect.NewAuthServiceClient(owner)
	key := newKey(t)
	phone := startPairing(t, ctx, ownerAuth, key, "phone")
	finishPairing(t, ctx, ownerAuth, key, phone)
	if _, err := admin.DecidePairing(ctx, &hubv1.DecidePairingRequest{Pairing: phone.Code, Approve: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerAuth.AwaitPairing(ctx, &hubv1.AwaitPairingRequest{Pairing: phone.Pairing}); err != nil {
		t.Fatal(err)
	}

	browser := newBrowser(origin)
	passwordAPI := hubv1connect.NewPasswordTOTPServiceClient(browser)
	status, err := passwordAPI.GetPasswordTOTPStatus(ctx, &hubv1.GetPasswordTOTPStatusRequest{})
	if err != nil || !status.GetCanEnroll() || status.GetCanSignIn() {
		t.Fatalf("status before enrollment = %v, %v", status, err)
	}
	start, err := passwordAPI.StartPasswordTOTPSetup(ctx, &hubv1.StartPasswordTOTPSetupRequest{Username: "Laptop"})
	if err != nil {
		t.Fatal(err)
	}
	await := &hubv1.AwaitPasswordTOTPSetupRequest{Pairing: start.Pairing, SetupToken: start.SetupToken}
	const password = "p9#Rst2!"
	finish := &hubv1.FinishPasswordTOTPSetupRequest{
		Pairing: start.Pairing, SetupToken: start.SetupToken, Password: password, Code: "abcdef",
	}
	if _, err := passwordAPI.FinishPasswordTOTPSetup(ctx, finish); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("finish before approval = %v", err)
	}
	if _, err := hubv1connect.NewAuthServiceClient(browser).AwaitPairing(ctx, &hubv1.AwaitPairingRequest{Pairing: start.Pairing}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("ordinary pairing consumed password setup = %v", err)
	}
	approval := &hubv1.DecidePairingRequest{Pairing: start.Code, Approve: true}
	if _, err := hubv1connect.NewDeviceServiceClient(owner).DecidePairing(ctx, approval); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("approval from a paired browser = %v", err)
	}
	if _, err := admin.DecidePairing(ctx, approval); err != nil {
		t.Fatal(err)
	}
	if _, err := hubv1connect.NewAuthServiceClient(browser).Me(ctx, &hubv1.MeRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("approval issued a session = %v", err)
	}
	for _, untrusted := range []struct {
		client hubv1connect.PasswordTOTPServiceClient
		token  string
	}{{wrongSite, start.SetupToken}, {passwordAPI, start.Code}} {
		res, err := untrusted.client.AwaitPasswordTOTPSetup(ctx, &hubv1.AwaitPasswordTOTPSetupRequest{Pairing: start.Pairing, SetupToken: untrusted.token})
		if err != nil || res.GetState() != hubv1.PairingState_PAIRING_STATE_EXPIRED || len(res.GetQrPng()) != 0 || res.GetSetupKey() != "" {
			t.Fatal("setup information leaked to a requester without the correct origin and token")
		}
	}
	setup, err := passwordAPI.AwaitPasswordTOTPSetup(ctx, await)
	if err != nil || setup.GetState() != hubv1.PairingState_PAIRING_STATE_APPROVED || !bytes.HasPrefix(setup.GetQrPng(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("approved setup did not return a QR code: %v", err)
	}
	if _, err := passwordAPI.FinishPasswordTOTPSetup(ctx, finish); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("incorrect OTP = %v", err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.SetupKey)
	if err != nil {
		t.Fatal(err)
	}
	step := time.Now().Unix() / 30
	finish.Code = testOTP(secret, step)
	finish.Password = password[:7]
	if _, err := passwordAPI.FinishPasswordTOTPSetup(ctx, finish); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("seven-character password = %v", err)
	}
	finish.Password = password
	res, err := passwordAPI.FinishPasswordTOTPSetup(ctx, finish)
	if err != nil || res.GetDevice().GetKind() != hubv1.DeviceKind_DEVICE_KIND_PASSWORD_TOTP {
		t.Fatalf("finish setup = %v, %v", res, err)
	}
	if _, err := passwordAPI.FinishPasswordTOTPSetup(ctx, finish); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("setup token could be reused = %v", err)
	}
	status, err = passwordAPI.GetPasswordTOTPStatus(ctx, &hubv1.GetPasswordTOTPStatusRequest{})
	if err != nil || !status.GetCanSignIn() {
		t.Errorf("status after enrollment = %v, %v", status, err)
	}
	browserAuth := hubv1connect.NewAuthServiceClient(browser)
	if me, err := browserAuth.Me(ctx, &hubv1.MeRequest{}); err != nil || me.GetDevice().GetName() != res.Device.Name {
		t.Fatalf("setup cookie not signed in: %v, %v", me, err)
	}
	if _, err := browserAuth.Logout(ctx, &hubv1.LogoutRequest{}); err != nil {
		t.Fatal(err)
	}
	login := &hubv1.SignInWithPasswordTOTPRequest{Username: "laptop", Password: password, Code: finish.Code}
	if _, err := passwordAPI.SignInWithPasswordTOTP(ctx, login); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("replayed enrollment code = %v", err)
	}
	login.Code = testOTP(secret, step+1)
	login.Password = "wrong password"
	if _, err := passwordAPI.SignInWithPasswordTOTP(ctx, login); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("login accepted only the authenticator code = %v", err)
	}
	login.Password = password
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := passwordAPI.SignInWithPasswordTOTP(ctx, login)
			results <- err
		}()
	}
	successes := 0
	for range 2 {
		if err := <-results; err == nil {
			successes++
		} else if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("sign-in with simultaneous requests = %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("sign-ins accepted for one code = %d, want 1", successes)
	}
	if _, err := passwordAPI.SignInWithPasswordTOTP(ctx, login); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("replayed sign-in code = %v", err)
	}
	if _, err := admin.RevokeDevice(ctx, &hubv1.RevokeDeviceRequest{Name: res.Device.Name}); err != nil {
		t.Fatal(err)
	}
	if _, err := browserAuth.Me(ctx, &hubv1.MeRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("revoked browser still authorized = %v", err)
	}
	status, err = passwordAPI.GetPasswordTOTPStatus(ctx, &hubv1.GetPasswordTOTPStatusRequest{})
	if err != nil || status.GetCanSignIn() {
		t.Errorf("status after revocation = %v, %v", status, err)
	}
}

type withOrigin struct {
	base   http.RoundTripper
	origin string
}

func (t withOrigin) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Origin", t.origin)
	return t.base.RoundTrip(req)
}

func testOTP(secret []byte, step int64) string {
	mac := hmac.New(sha1.New, secret)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1_000_000)
}
