package session

import (
	"testing"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestNativeReconcile(t *testing.T) {
	st := openStore(t)
	m := newManagerOn(t, st)
	s, data := create(t, m, &nodev1.CreateSessionRequest{Text: "again"})
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	view, err := s.View(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	start := view.Items[0].CreateTime.AsTime().Truncate(time.Second)
	turn := func(id, reply string, offset time.Duration) driver.NativeTurn {
		at := start.Add(offset)
		return driver.NativeTurn{ID: id, UserText: "again", AssistantText: reply, StartedAt: at, EndedAt: at}
	}
	one := turn("1", "done: again", 0)
	two := turn("2", "from terminal", 0)
	three := turn("3", "web", 5*time.Second)
	four := turn("4", "failed", 10*time.Second)
	four.Failed = true
	check := func(want int, turns ...driver.NativeTurn) {
		t.Helper()
		if err := s.do(t.Context(), func() error {
			if err := s.wake(); err != nil {
				return err
			}
			if got := s.syncNativeHistory(turns); got != want {
				t.Errorf("appended %d items, want %d", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.do(t.Context(), func() error {
		user, assistant := userSaid("web-user", "again"), agentSaid("web-assistant", "web")
		end := &nodev1.Item{Id: "web-end", Body: &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{}}}
		user.CreateTime = timestamppb.New(start.Add(4*time.Second + 900*time.Millisecond))
		assistant.CreateTime = timestamppb.New(start.Add(6 * time.Second))
		end.CreateTime = assistant.CreateTime
		user.Turn, assistant.Turn, end.Turn = "web", "web", "web"
		s.appendNativeItems([]*nodev1.Item{user, assistant, end})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(3, turn("prior", "old", -time.Hour), two, one, three, two, turn("unfinished", "", time.Minute))
	check(0, one, two, three)
	check(3, four, three, two)
	m.Close()
	m = newManagerOn(t, st)
	s, err = m.Get(data.Name)
	if err != nil {
		t.Fatal(err)
	}
	check(0, four, two, one, three)
	check(0, two)
	// A rotated suffix can contain the same exchange text under a new ID.
	five := turn("5", two.AssistantText, 20*time.Second)
	check(3, four, five)
	check(0, five, four, two, three, one)
	check(0, five)
	view, err = s.View(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	items := view.Items
	if len(items) < 9 {
		t.Fatalf("only %d items", len(items))
	}
	tail := items[len(items)-9 : len(items)-3]
	if tail[0].GetUser().GetText() != "again" || tail[1].GetText().GetText() != two.AssistantText || tail[2].GetTurnEnd().GetOutcome() != nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED || tail[0].Turn != tail[2].Turn || tail[4].GetText().GetText() != four.AssistantText || tail[5].GetTurnEnd().GetOutcome() != nodev1.TurnOutcome_TURN_OUTCOME_FAILED {
		t.Errorf("unexpected reconciled timeline %v", tail)
	}
}
