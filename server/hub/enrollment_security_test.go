package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/coder/websocket"

	hubv1 "github.com/kheesu/tether/server/gen/tether/hub/v1"
	"github.com/kheesu/tether/server/gen/tether/hub/v1/hubv1connect"
	rosterv1 "github.com/kheesu/tether/server/gen/tether/roster/v1"
	"github.com/kheesu/tether/server/hub/store"
	"github.com/kheesu/tether/server/internal/nodeauth"
)

func TestSecurityEnrollmentValidationNoAmplificationAndCodeRequired(t *testing.T) {
	h, pubSrv, admSrv := newBareHub(t)

	enrollClient := hubv1connect.NewNodeEnrollmentServiceClient(
		connect.NewClient(connecthttp.NewTransport(pubSrv.Client(), pubSrv.URL)),
	)
	admNodes := hubv1connect.NewNodeServiceClient(
		connect.NewClient(connecthttp.NewTransport(admSrv.Client(), admSrv.URL)),
	)

	nodeKey, nodeSPKI := newTestKey(t)

	// Issue #3: Field length constraints at trust boundary.
	if _, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       strings.Repeat("a", 65),
		PublicKey:   nodeSPKI,
		ClientNonce: nodeauth.RandomBytes(24),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: "box"},
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("title > 64 bytes: code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	if _, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       "box",
		PublicKey:   nodeSPKI,
		ClientNonce: nodeauth.RandomBytes(65),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: "box"},
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("nonce > 64 bytes: code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	if _, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       "box",
		PublicKey:   nodeSPKI,
		ClientNonce: nodeauth.RandomBytes(24),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: strings.Repeat("h", 257)},
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("metadata > 256 bytes: code = %v, want InvalidArgument", connect.CodeOf(err))
	}

	// Issue #3: Oversized HTTP body (>8 KiB) rejected by ReadMaxBytes.
	req, _ := http.NewRequest(http.MethodPost, pubSrv.URL+"/"+hubv1connect.NodeEnrollmentServiceName+"/StartNodeEnrollment", bytes.NewReader(bytes.Repeat([]byte("x"), 16<<10)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := pubSrv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusRequestEntityTooLarge && resp.StatusCode != http.StatusBadRequest {
		// Connect maps ReadMaxBytes to CodeResourceExhausted (HTTP 429).
		t.Errorf("oversized enrollment body status = %d, want 429/413", resp.StatusCode)
	}

	// Issue #3 + #8: Hub-bound enrollment signature and no broadcast amplification on repeated Finish.
	sub := h.events.Subscribe(0, "")
	defer sub.Close()

	startRes, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       "secure-box",
		PublicKey:   nodeSPKI,
		ClientNonce: nodeauth.RandomBytes(24),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: "secure-box"},
	})
	if err != nil {
		t.Fatalf("StartNodeEnrollment: %v", err)
	}

	// Signature bound to a DIFFERENT hub key must be rejected (Issue #8).
	_, otherHubSPKI := newTestKey(t)
	wrongHubSig, _ := nodeauth.Sign(nodeKey, nodeauth.EnrollNodeMessage(startRes.Enrollment, startRes.Challenge, otherHubSPKI))
	if _, err := enrollClient.FinishNodeEnrollment(t.Context(), &hubv1.FinishNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Signature:  wrongHubSig,
	}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("enrollment sig for wrong hub: code = %v, want PermissionDenied", connect.CodeOf(err))
	}

	// Valid hub-bound signature succeeds once and emits 1 NodeEnrollmentsChanged (with redacted code!).
	validSig, _ := nodeauth.Sign(nodeKey, nodeauth.EnrollNodeMessage(startRes.Enrollment, startRes.Challenge, startRes.HubPublicKey))
	if _, err := enrollClient.FinishNodeEnrollment(t.Context(), &hubv1.FinishNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Signature:  validSig,
	}); err != nil {
		t.Fatalf("FinishNodeEnrollment #1: %v", err)
	}

	// Drain event emitted for first Finish and assert code is NOT leaked on public event stream (Issue #7).
	select {
	case ev := <-sub.C():
		enrolls := ev.GetNodeEnrollments().GetEnrollments()
		if len(enrolls) != 1 {
			t.Fatalf("expected 1 enrollment in event, got %d", len(enrolls))
		}
		if enrolls[0].Code != "" {
			t.Errorf("NodeEnrollmentsChanged leaked 6-digit code %q", enrolls[0].Code)
		}
	case <-time.After(time.Second):
		t.Fatal("missing NodeEnrollmentsChanged after Finish")
	}

	// Repeating FinishNodeEnrollment must NOT broadcast again (Issue #3).
	for range 3 {
		if _, err := enrollClient.FinishNodeEnrollment(t.Context(), &hubv1.FinishNodeEnrollmentRequest{
			Enrollment: startRes.Enrollment,
			Signature:  validSig,
		}); err != nil {
			t.Fatalf("repeated FinishNodeEnrollment: %v", err)
		}
	}
	select {
	case ev := <-sub.C():
		t.Errorf("repeated FinishNodeEnrollment amplified event broadcast: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// Issue #7: Approving by enrollment ID without code or with wrong code must fail!
	if _, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Approve:    true,
	}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("approve without code: code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	if _, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Approve:    true,
		Code:       "000000",
	}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("approve with wrong code: code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	if _, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Approve:    true,
		Code:       startRes.Code,
	}); err != nil {
		t.Errorf("approve with right code failed: %v", err)
	}
}

func TestSecurityChallengeKeyBindingTransientErrorsAndCaps(t *testing.T) {
	h, pubSrv, admSrv := newBareHub(t)

	enrollClient := hubv1connect.NewNodeEnrollmentServiceClient(
		connect.NewClient(connecthttp.NewTransport(pubSrv.Client(), pubSrv.URL)),
	)
	admNodes := hubv1connect.NewNodeServiceClient(
		connect.NewClient(connecthttp.NewTransport(admSrv.Client(), admSrv.URL)),
	)
	wsURL := "ws" + strings.TrimPrefix(pubSrv.URL, "http") + "/nodes-connect"

	// Enroll node A with hostname "shared-box".
	keyA, spkiA := newTestKey(t)
	startA, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       "box-a",
		PublicKey:   spkiA,
		ClientNonce: nodeauth.RandomBytes(24),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: "shared-box"},
	})
	if err != nil {
		t.Fatal(err)
	}
	sigA, _ := nodeauth.Sign(keyA, nodeauth.EnrollNodeMessage(startA.Enrollment, startA.Challenge, startA.HubPublicKey))
	if _, err := enrollClient.FinishNodeEnrollment(t.Context(), &hubv1.FinishNodeEnrollmentRequest{
		Enrollment: startA.Enrollment,
		Signature:  sigA,
	}); err != nil {
		t.Fatal(err)
	}
	decA, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: startA.Enrollment,
		Approve:    true,
		Code:       startA.Code,
	})
	if err != nil {
		t.Fatal(err)
	}
	idA := strings.TrimPrefix(decA.Node.Name, "nodes/")

	// Issue #2: Unknown/expired challenge on /nodes-connect returns retryable 409 (NOT 401/403).
	if _, resp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
		nodeauth.HeaderConnectID:     {"expired-or-after-restart"},
		nodeauth.HeaderNodeSignature: {"AAAA"},
	}}); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("unknown/expired challenge status = %v (err=%v), want 409 Conflict", resp, err)
	}

	// Issue #5: Even if a stale challenge for idA survived RemoveNode and idA was
	// reused by a new node with keyB, HandleNodeConnect MUST reject keyA because
	// ch.spki != current node's PublicKey!
	chRes, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
		NodeId:      idA,
		ClientNonce: nodeauth.RandomBytes(24),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Snapshot the challenge to simulate a race where challenge wasn't cleared yet.
	h.enrollment.mu.Lock()
	savedCh := *h.enrollment.challenges[chRes.ConnectId]
	h.enrollment.mu.Unlock()

	if _, err := admNodes.RemoveNode(t.Context(), &hubv1.RemoveNodeRequest{Name: "nodes/" + idA}); err != nil {
		t.Fatal(err)
	}
	// Re-create same ID with a new keyB.
	_, spkiB := newTestKey(t)
	if err := h.store.AddNode(store.Node{
		ID:             idA,
		Title:          "box-b",
		Kind:           store.NodeKindReverse,
		PublicKey:      spkiB,
		KeyFingerprint: nodeauth.KeyFingerprint(spkiB),
	}); err != nil {
		t.Fatal(err)
	}
	h.enrollment.mu.Lock()
	h.enrollment.challenges[chRes.ConnectId] = &savedCh
	h.enrollment.mu.Unlock()

	sigOldKey, _ := nodeauth.Sign(keyA, nodeauth.ConnectNodeMessage(idA, chRes.ConnectId, chRes.Challenge, h.auth.PublicKeySPKI()))
	_, resp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
		nodeauth.HeaderConnectID:     {chRes.ConnectId},
		nodeauth.HeaderNodeSignature: {base64.RawURLEncoding.EncodeToString(sigOldKey)},
	}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden || resp.Header.Get(nodeauth.HeaderRevoked) != "1" {
		t.Errorf("revoked keyA against reused ID: resp=%v (revoked hdr=%q) err=%v, want 403 + X-Tether-Revoked: 1",
			resp, resp.Header.Get(nodeauth.HeaderRevoked), err)
	}

	// Issue #4: MITM client stealing valid pre-upgrade headers cannot pass inner mTLS 1.3!
	keyB, spkiB2 := newTestKey(t)
	_ = h.store.DeleteNode(idA)
	if err := h.store.AddNode(store.Node{
		ID:             "mtls-box",
		Title:          "mTLS Box",
		Kind:           store.NodeKindReverse,
		PublicKey:      spkiB2,
		KeyFingerprint: nodeauth.KeyFingerprint(spkiB2),
	}); err != nil {
		t.Fatal(err)
	}
	h.addReverseNode(store.Node{ID: "mtls-box", Title: "mTLS Box", Kind: store.NodeKindReverse, PublicKey: spkiB2})
	cStart, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
		NodeId:      "mtls-box",
		ClientNonce: nodeauth.RandomBytes(24),
	})
	if err != nil {
		t.Fatal(err)
	}
	validHdrSig, _ := nodeauth.Sign(keyB, nodeauth.ConnectNodeMessage("mtls-box", cStart.ConnectId, cStart.Challenge, h.auth.PublicKeySPKI()))
	ws, _, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
		nodeauth.HeaderConnectID:     {cStart.ConnectId},
		nodeauth.HeaderNodeSignature: {base64.RawURLEncoding.EncodeToString(validHdrSig)},
	}})
	if err != nil {
		t.Fatalf("pre-upgrade WS dial failed: %v", err)
	}
	defer ws.CloseNow()
	mitmKey, _ := newTestKey(t)
	mitmCert, _ := nodeauth.SelfSignedCert(mitmKey, "mitm")
	raw := websocket.NetConn(t.Context(), ws, websocket.MessageBinary)
	tlsMITM := tls.Client(raw, nodeauth.ClientTLSConfig(mitmCert, h.auth.PublicKeySPKI()))
	hsCtx, hsCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer hsCancel()
	if err := tlsMITM.HandshakeContext(hsCtx); err == nil {
		// In TLS 1.3 client handshake finishes before server reads client cert alert;
		// reading from the conn must immediately fail with alert/EOF and node must stay offline.
		buf := make([]byte, 1)
		_ = tlsMITM.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, rerr := tlsMITM.Read(buf); rerr == nil {
			t.Fatal("MITM client passed inner mTLS 1.3 without owning node key")
		}
	}
	_ = tlsMITM.Close()

	// Issue #6: Per-node StartNodeConnect challenge cap returns ResourceExhausted.
	var hitCap atomic.Bool
	for range 20 {
		_, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
			NodeId:      "mtls-box",
			ClientNonce: nodeauth.RandomBytes(24),
		})
		if connect.CodeOf(err) == connect.CodeResourceExhausted {
			hitCap.Store(true)
			break
		}
		if err != nil {
			t.Fatalf("unexpected StartNodeConnect error: %v", err)
		}
	}
	if !hitCap.Load() {
		t.Error("StartNodeConnect did not enforce per-node pending challenge cap")
	}

	// Issue #2: Store DB error on StartNodeConnect must NOT return NotFound!
	// Also test DB error on HandleNodeConnect returns HTTP 500 (not 403/revoked).
	dbErrStart, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
		NodeId:      "mtls-box",
		ClientNonce: nodeauth.RandomBytes(24),
	})
	// If per-node cap was just hit above, clear challenges for mtls-box so we can mint 1 fresh challenge.
	if connect.CodeOf(err) == connect.CodeResourceExhausted {
		h.enrollment.ClearNodeChallenges("mtls-box")
		dbErrStart, err = enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
			NodeId:      "mtls-box",
			ClientNonce: nodeauth.RandomBytes(24),
		})
	}
	if err != nil {
		t.Fatalf("StartNodeConnect before closing store: %v", err)
	}
	dbErrSig, _ := nodeauth.Sign(keyB, nodeauth.ConnectNodeMessage("mtls-box", dbErrStart.ConnectId, dbErrStart.Challenge, h.auth.PublicKeySPKI()))

	_ = h.store.Close()
	if _, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
		NodeId:      "mtls-box",
		ClientNonce: nodeauth.RandomBytes(24),
	}); connect.CodeOf(err) == connect.CodeNotFound {
		t.Errorf("DB error on StartNodeConnect returned NotFound (would permanently REVOKE node!): %v", err)
	}
	if _, resp, err := websocket.Dial(t.Context(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
		nodeauth.HeaderConnectID:     {dbErrStart.ConnectId},
		nodeauth.HeaderNodeSignature: {base64.RawURLEncoding.EncodeToString(dbErrSig)},
	}}); err == nil || resp == nil || resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("DB error on HandleNodeConnect status = %v (err=%v), want 500 Internal Server Error", resp, err)
	}
}

func TestSecuritySixDigitCodeNoCollisionAndBruteForceDeny(t *testing.T) {
	h, pubSrv, admSrv := newBareHub(t)

	enrollClient := hubv1connect.NewNodeEnrollmentServiceClient(
		connect.NewClient(connecthttp.NewTransport(pubSrv.Client(), pubSrv.URL)),
	)
	admNodes := hubv1connect.NewNodeServiceClient(
		connect.NewClient(connecthttp.NewTransport(admSrv.Client(), admSrv.URL)),
	)

	// Verify pairing and enrollment managers reserve each other's 6-digit codes.
	nodeKey, nodeSPKI := newTestKey(t)
	startRes, err := enrollClient.StartNodeEnrollment(t.Context(), &hubv1.StartNodeEnrollmentRequest{
		Title:       "code-test",
		PublicKey:   nodeSPKI,
		ClientNonce: nodeauth.RandomBytes(24),
		Metadata:    &hubv1.NodeIdentityMetadata{Hostname: "code-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !h.enrollment.HasCode(startRes.Code) {
		t.Fatalf("enrollment.HasCode(%q) = false, want true", startRes.Code)
	}
	sig, _ := nodeauth.Sign(nodeKey, nodeauth.EnrollNodeMessage(startRes.Enrollment, startRes.Challenge, startRes.HubPublicKey))
	if _, err := enrollClient.FinishNodeEnrollment(t.Context(), &hubv1.FinishNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Signature:  sig,
	}); err != nil {
		t.Fatal(err)
	}

	// 5 wrong verification codes auto-deny the enrollment so brute-forcing fails.
	for i := range maxWrongCodeHint {
		wrong := "000000"
		if startRes.Code == wrong {
			wrong = "111111"
		}
		_, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
			Enrollment: startRes.Enrollment,
			Approve:    true,
			Code:       wrong,
		})
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("wrong attempt #%d: code = %v, want PermissionDenied", i+1, connect.CodeOf(err))
		}
	}
	// Even the right code is now rejected because the enrollment was denied after 5 wrong guesses.
	if _, err := admNodes.DecideNodeEnrollment(t.Context(), &hubv1.DecideNodeEnrollmentRequest{
		Enrollment: startRes.Enrollment,
		Approve:    true,
		Code:       startRes.Code,
	}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("approve after brute-force lockout: code = %v, want NotFound", connect.CodeOf(err))
	}
}

func TestStartNodeConnectAllowsRosterLargerThanEnrollmentCap(t *testing.T) {
	h, pubSrv, _ := newBareHub(t)

	_, nodeSPKI := newTestKey(t)
	if err := h.store.AddNode(store.Node{
		ID:             "large-roster-box",
		Title:          "large-roster-box",
		Kind:           store.NodeKindReverse,
		PublicKey:      nodeSPKI,
		KeyFingerprint: nodeauth.KeyFingerprint(nodeSPKI),
	}); err != nil {
		t.Fatal(err)
	}

	enrollClient := hubv1connect.NewNodeEnrollmentServiceClient(
		connect.NewClient(connecthttp.NewTransport(pubSrv.Client(), pubSrv.URL)),
	)

	// Build a StartNodeConnect request well over enrollmentReadMaxBytes (8 KiB)
	// to ensure signed roster payloads aren't rejected with ResourceExhausted.
	stmts := make([]*rosterv1.Signed, 0, 64)
	for range 64 {
		stmts = append(stmts, &rosterv1.Signed{
			Body:      bytes.Repeat([]byte("a"), 256),
			Signature: bytes.Repeat([]byte("b"), 64),
		})
	}
	res, err := enrollClient.StartNodeConnect(t.Context(), &hubv1.StartNodeConnectRequest{
		NodeId:      "large-roster-box",
		ClientNonce: nodeauth.RandomBytes(24),
		Statements:  stmts,
	})
	if err != nil {
		t.Fatalf("StartNodeConnect with >8 KiB roster statements failed: %v", err)
	}
	if res.ConnectId == "" {
		t.Fatal("StartNodeConnect returned empty ConnectId")
	}
}
