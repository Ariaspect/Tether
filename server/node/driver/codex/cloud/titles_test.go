package cloud

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kheesu/tether/server/node/driver"
)

func TestWorkTitlesJoinByConversationIDInBatches(t *testing.T) {
	var mapped, read []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("ChatGPT-Account-ID") != "test-account" {
			t.Error("Work metadata requests must use the selected ChatGPT account")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/conversations/by-work-thread":
			var payload struct {
				ThreadIDs []string `json:"thread_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
				return
			}
			mapped = append(mapped, len(payload.ThreadIDs))
			rows := make(map[string]any)
			for _, id := range payload.ThreadIDs {
				if id != "no-work-link" {
					rows[id] = map[string]string{"conversation_id": "conversation-" + id}
				}
			}
			rows["not-in-cloud-list"] = map[string]string{"conversation_id": "other-conversation"}
			_ = json.NewEncoder(w).Encode(rows)
		case "/conversations/batch":
			var payload struct {
				ConversationIDs    []string `json:"conversation_ids"`
				IncludeFullHistory bool     `json:"include_full_history"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
				return
			}
			if payload.IncludeFullHistory {
				t.Error("title lookup requested full conversation history")
			}
			read = append(read, len(payload.ConversationIDs))
			rows := make([]map[string]string, 0, len(payload.ConversationIDs))
			for _, id := range payload.ConversationIDs {
				if id == "other-conversation" {
					t.Error("requested metadata for an unlisted thread")
				}
				rows = append(rows, map[string]string{"id": id, "title": "원래 제목 " + id})
			}
			_ = json.NewEncoder(w).Encode(rows)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c := &client{
		workEndpoint: server.URL,
		http:         server.Client(),
		account:      "test-account",
		login: func() (credential, error) {
			return credential{Account: "test-account", AccessToken: "test-token"}, nil
		},
	}

	threads := []driver.CloudConversation{{ID: "already-named", Title: "Native Cloud name"}}
	var missing []int
	for i := range 11 {
		missing = append(missing, len(threads))
		threads = append(threads, driver.CloudConversation{ID: fmt.Sprintf("thread-%d", i)})
	}
	missing = append(missing, len(threads))
	threads = append(threads, driver.CloudConversation{ID: "no-work-link", Title: "Existing Cloud preview"})

	c.fillWorkTitles(t.Context(), threads, missing)
	if fmt.Sprint(mapped) != "[10 2]" || fmt.Sprint(read) != "[10 1]" {
		t.Fatalf("incorrect batch sizes: mapped %v, read %v", mapped, read)
	}
	if threads[0].Title != "Native Cloud name" || threads[len(threads)-1].Title != "Existing Cloud preview" {
		t.Fatalf("existing metadata changed: %q, %q", threads[0].Title, threads[len(threads)-1].Title)
	}
	for _, thread := range threads[1 : len(threads)-1] {
		if want := "원래 제목 conversation-" + thread.ID; thread.Title != want {
			t.Errorf("%s has title %q, want %q", thread.ID, thread.Title, want)
		}
	}
}
