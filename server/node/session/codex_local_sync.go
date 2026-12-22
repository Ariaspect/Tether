package session

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

const (
	codexLocalFallbackInterval = 2 * time.Second
	// Let adjacent notifications share one read after the rollout is flushed.
	codexLocalEventDelay = 200 * time.Millisecond
)

type codexLocalObserver struct {
	cancel  context.CancelFunc
	live    atomic.Bool
	updates chan struct{}
}

func startCodexLocalObserver(watcher driver.LocalThreadWatcher, handle string) *codexLocalObserver {
	ctx, cancel := context.WithCancel(context.Background())
	o := &codexLocalObserver{cancel: cancel, updates: make(chan struct{}, 1)}
	go func() {
		for ctx.Err() == nil {
			_ = watcher.WatchLocalThread(ctx, handle, func() {
				o.live.Store(true)
				o.notify()
			}, o.notify)
			if o.live.Swap(false) {
				o.notify()
			}
			retry := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
				retry.Stop()
				return
			case <-retry.C:
			}
		}
	}()
	return o
}

func (o *codexLocalObserver) notify() {
	select {
	case o.updates <- struct{}{}:
	default:
	}
}

// Existing imports predate the rollout field. An imported Codex user item
// identifies them without enabling monitoring for Tether-created sessions.
func (s *Session) recoverCodexRollout() {
	if s.codexLookupDone || s.data.Agent != "codex" || s.data.CodexCloudThreadId != "" || s.data.LocalCodexRollout != "" || s.handle == "" {
		return
	}
	s.codexLookupDone = true
	for _, item := range s.items {
		if item.GetUser() != nil && strings.HasPrefix(item.Id, "imp-u-imp-cx-") {
			home, err := os.UserHomeDir()
			if err != nil {
				return
			}
			dir, err := s.mgr.workspaces.Path(s.data.Workspace)
			if err != nil {
				return
			}
			for _, native := range discoverCodexNative(context.Background(), codexHome(home), dir, nil) {
				if native.NativeId == s.handle {
					s.data.LocalCodexRollout = native.FilePath
					s.mgr.persistSession(s.id, s.data, s.handle)
					return
				}
			}
			return
		}
	}
}

func (s *Session) pollCodexRollout() {
	if s.data.State == nodev1.SessionState_SESSION_STATE_RUNNING {
		return
	}
	stat, err := os.Stat(s.data.LocalCodexRollout)
	if err != nil || !stat.Mode().IsRegular() {
		return
	}
	if last := s.codexRolloutStat; last != nil && os.SameFile(last, stat) && last.Size() == stat.Size() && last.ModTime().Equal(stat.ModTime()) {
		return
	}
	var turns codexRolloutTurns
	items, _, err := parseCodexTranscript(s.data.LocalCodexRollout, &turns)
	if err != nil || s.wake() != nil {
		return
	}
	s.syncCodexRollout(items, turns)
	s.codexRolloutStat = stat
}

func liveCodexItems(items []*nodev1.Item, turns codexRolloutTurns) []*nodev1.Item {
	ready := items[:0]
	for _, item := range items {
		if nativeID := turns.nativeIDs[item.Turn]; item.GetTurnEnd() != nil && nativeID != "" && !turns.finished[nativeID] {
			continue
		}
		ready = append(ready, item)
	}
	return ready
}

// noteNativeCodexTurn associates Tether's user item with the Codex turn the
// app-server admitted. The association survives a restart or a manual sync.
func (s *Session) noteNativeCodexTurn(id string) {
	for i := len(s.items) - 1; i >= 0; i-- {
		item := s.items[i]
		if item.Turn != s.turn {
			continue
		}
		if user := item.GetUser(); user != nil && user.NativeCodexTurnId == "" {
			updated := proto.Clone(item).(*nodev1.Item)
			updated.GetUser().NativeCodexTurnId = id
			s.upsert(updated)
			return
		}
	}
}

func (s *Session) syncCodexRollout(items []*nodev1.Item, turns codexRolloutTurns) int32 {
	owned := make(map[string]bool)
	ownedLocal := make(map[string]bool)
	imported := make(map[string]bool)
	legacyLocal := make(map[string]bool)
	var legacyCutoff, ownCutoff time.Time
	for _, item := range s.items {
		if strings.HasPrefix(item.Turn, "imp-cx-") {
			imported[item.Turn] = true
		} else if user := item.GetUser(); user != nil {
			if id := user.NativeCodexTurnId; id != "" {
				owned[id] = true
				ownedLocal[item.Turn] = true
			} else {
				legacyLocal[item.Turn] = true
			}
		}
	}
	for _, item := range s.items {
		if !imported[item.Turn] && item.Turn != "" {
			stamp := item.CreateTime.AsTime()
			if stamp.After(ownCutoff) {
				ownCutoff = stamp
			}
			if legacyLocal[item.Turn] && !ownedLocal[item.Turn] && stamp.After(legacyCutoff) {
				legacyCutoff = stamp
			}
		}
	}
	// Imports from older Tether versions never recorded their own native turn
	// IDs. Use the first source message time as a boundary for those old turns.
	blocked := make(map[string]bool)
	seen := make(map[string]bool)
	var external []*nodev1.Item
	for _, item := range liveCodexItems(items, turns) {
		if !seen[item.Turn] {
			seen[item.Turn] = true
			id := turns.nativeIDs[item.Turn]
			cutoff := legacyCutoff
			if id == "" {
				cutoff = ownCutoff
			}
			blocked[item.Turn] = owned[id] || (!imported[item.Turn] && !item.CreateTime.AsTime().After(cutoff))
		}
		if !blocked[item.Turn] {
			external = append(external, item)
		}
	}
	added := s.appendNativeItems(external)
	if added > 0 && s.conn != nil {
		// The next Tether turn should load the Desktop activity from disk.
		s.restart = true
	}
	return added
}

func (s *Session) appendNativeItems(items []*nodev1.Item) int32 {
	var upserts []*nodev1.Item
	for _, item := range items {
		if _, exists := s.index[item.Id]; exists {
			continue
		}
		s.index[item.Id] = len(s.items)
		s.items = append(s.items, item)
		s.mgr.persistItem(s.id, item)
		upserts = append(upserts, proto.Clone(item).(*nodev1.Item))
	}
	if len(upserts) != 0 {
		s.data.Rev++
		s.mgr.publish(&nodev1.Event{Kind: &nodev1.Event_Items{Items: &nodev1.ItemsChanged{
			Session: s.data.Name,
			Rev:     s.data.Rev,
			Upsert:  upserts,
		}}})
		s.changed()
	}
	return int32(len(upserts))
}
