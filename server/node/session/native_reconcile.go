package session

import (
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

const nativeTurnPrefix = "native-"

// syncNativeHistory runs on the idle, awake session actor. History can be a
// replacement or a suffix, so a high-water mark would miss intervening turns.
func (s *Session) syncNativeHistory(turns []driver.NativeTurn) int {
	var candidates []driver.NativeTurn
	seen := make(map[string]bool)
	for _, t := range turns {
		if t.ID == "" || seen[t.ID] || strings.TrimSpace(t.UserText) == "" || strings.TrimSpace(t.AssistantText) == "" ||
			t.StartedAt.IsZero() || t.EndedAt.Before(t.StartedAt) || t.StartedAt.Unix() < s.data.CreateTime.AsTime().Unix() {
			continue
		}
		seen[t.ID] = true
		id := nativeTurnPrefix + t.ID
		if _, ok := s.index[id+"-end"]; ok {
			continue
		}
		candidates = append(candidates, t)
	}
	if len(candidates) == 0 {
		return 0
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].StartedAt.Before(candidates[j].StartedAt) })
	s.excludeManagedTurns(candidates)
	var items []*nodev1.Item
	for _, t := range candidates {
		if t.ID == "" {
			continue
		}
		id := nativeTurnPrefix + t.ID
		outcome := nodev1.TurnOutcome_TURN_OUTCOME_COMPLETED
		if t.Failed {
			outcome = nodev1.TurnOutcome_TURN_OUTCOME_FAILED
		}
		items = append(items,
			&nodev1.Item{Id: id + "-user", Turn: id, CreateTime: timestamppb.New(t.StartedAt), Body: &nodev1.Item_User{User: &nodev1.UserMessage{Text: t.UserText}}},
			&nodev1.Item{Id: id + "-assistant", Turn: id, CreateTime: timestamppb.New(t.EndedAt), Body: &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: t.AssistantText}}},
			&nodev1.Item{Id: id + "-end", Turn: id, CreateTime: timestamppb.New(t.EndedAt), Body: &nodev1.Item_TurnEnd{TurnEnd: &nodev1.TurnEnd{Outcome: outcome}}},
		)
	}
	return int(s.appendNativeItems(items))
}

// A managed send has no provider step ID. Consume at most one transcript
// exchange per stored prompt within its turn, comparing whole seconds since
// the provider can truncate timestamps. A matching answer breaks ties.
func (s *Session) excludeManagedTurns(turns []driver.NativeTurn) {
	ends := make(map[string]int64)
	answers := make(map[string]string)
	for _, it := range s.items {
		if strings.HasPrefix(it.Turn, nativeTurnPrefix) {
			continue
		}
		if it.GetTurnEnd() != nil {
			ends[it.Turn] = it.CreateTime.AsTime().Unix()
		}
		if it.GetText() != nil && it.ParentToolId == "" {
			answers[it.Turn] = strings.TrimSpace(it.GetText().Text)
		}
	}
	for _, it := range s.items {
		if it.GetUser() == nil || strings.HasPrefix(it.Turn, nativeTurnPrefix) {
			continue
		}
		text := strings.TrimSpace(it.GetUser().Text)
		start := it.CreateTime.AsTime().Unix()
		end, ok := ends[it.Turn]
		if !ok {
			end = start
		}
		best := -1
		first := sort.Search(len(turns), func(i int) bool { return turns[i].StartedAt.Unix() >= start })
		for i := first; i < len(turns) && turns[i].StartedAt.Unix() <= end; i++ {
			t := turns[i]
			if t.ID == "" {
				continue
			}
			prompt := strings.TrimSpace(t.UserText)
			// Pinned items and handoffs can prepend context to the stored prompt.
			if prompt != text && !strings.HasSuffix(prompt, "\n\n"+text) {
				continue
			}
			if best < 0 {
				best = i
			}
			if strings.TrimSpace(t.AssistantText) == answers[it.Turn] {
				best = i
				break
			}
		}
		if best >= 0 {
			turns[best].ID = ""
		}
	}
}
