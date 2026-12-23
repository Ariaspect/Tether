package session

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

func TestSessionRequestApproval(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	mgr, _ := startManager(t, st, &fakeDriver{
		catalog: &nodev1.Agent{Id: "fake", Title: "Fake", Version: "1.0"},
	})

	created, err := mgr.Create(ctx, &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Title:     "Approval test",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.Get(created.Name)
	if err != nil {
		t.Fatal(err)
	}

	waitForPendingPrompt := func() string {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			view, err := sess.View(ctx, 0)
			if err == nil {
				for _, it := range view.Items {
					if p := it.GetPrompt(); p != nil && p.State == nodev1.PromptState_PROMPT_STATE_PENDING {
						return it.Id
					}
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for pending approval prompt")
		return ""
	}

	// 1. User allows the request.
	allowDone := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := sess.RequestApproval(ctx, "Write files", "Copy main.tex")
		allowDone <- struct {
			ok  bool
			err error
		}{ok, err}
	}()

	promptID := waitForPendingPrompt()
	if err := sess.Answer(ctx, promptID, "allow", "", nil); err != nil {
		t.Fatalf("Answer allow: %v", err)
	}
	res := <-allowDone
	if res.err != nil || !res.ok {
		t.Fatalf("RequestApproval(allow) = (%v, %v), want (true, nil)", res.ok, res.err)
	}

	// 2. User denies the request.
	denyDone := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := sess.RequestApproval(ctx, "Write files", "Copy secret.tex")
		denyDone <- struct {
			ok  bool
			err error
		}{ok, err}
	}()

	promptID = waitForPendingPrompt()
	if err := sess.Answer(ctx, promptID, "deny", "", nil); err != nil {
		t.Fatalf("Answer deny: %v", err)
	}
	res = <-denyDone
	if res.err != nil || res.ok {
		t.Fatalf("RequestApproval(deny) = (%v, %v), want (false, nil)", res.ok, res.err)
	}

	// 3. Context cancellation cancels the pending prompt cleanly.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancelDone := make(chan error, 1)
	go func() {
		_, err := sess.RequestApproval(cancelCtx, "Write files", "Copy canceled.tex")
		cancelDone <- err
	}()

	canceledID := waitForPendingPrompt()
	cancel()
	if err := <-cancelDone; err == nil {
		t.Fatal("expected error after ctx cancel")
	}
	view, err := sess.View(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	var foundCanceled bool
	for _, it := range view.Items {
		if it.Id == canceledID {
			if it.GetPrompt().GetState() != nodev1.PromptState_PROMPT_STATE_CANCELED {
				t.Fatalf("prompt %s state = %v, want CANCELED", canceledID, it.GetPrompt().GetState())
			}
			foundCanceled = true
		}
	}
	if !foundCanceled {
		t.Fatalf("canceled prompt %s missing from timeline", canceledID)
	}

	// 4. Closing the session cancels any pending approval prompt.
	closeDone := make(chan error, 1)
	go func() {
		_, err := sess.RequestApproval(ctx, "Write files", "Copy shutdown.tex")
		closeDone <- err
	}()
	_ = waitForPendingPrompt()
	mgr.Close()
	if err := <-closeDone; connect.CodeOf(err) != connect.CodeCanceled {
		t.Fatalf("expected CodeCanceled on session close, got %v", err)
	}
}
