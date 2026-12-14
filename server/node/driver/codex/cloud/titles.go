package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/kheesu/tether/server/node/driver"
)

// Work stores the sidebar title on a ChatGPT conversation associated with the
// Cloud thread. The metadata calls are read-only, including their POST requests.
func (c *client) fillWorkTitles(ctx context.Context, threads []driver.CloudConversation, missing []int) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// The thread lookup accepts at most ten IDs at a time.
	for batch := range slices.Chunk(missing, 10) {
		threadIDs := make([]string, 0, len(batch))
		for _, i := range batch {
			threadIDs = append(threadIDs, threads[i].ID)
		}
		var links map[string]struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := c.workMetadata(ctx, "/conversations/by-work-thread", map[string]any{"thread_ids": threadIDs}, &links); err != nil {
			return
		}
		var conversationIDs []string
		for _, id := range threadIDs {
			if link := links[strings.ToLower(id)].ConversationID; link != "" && !slices.Contains(conversationIDs, link) {
				conversationIDs = append(conversationIDs, link)
			}
		}
		if len(conversationIDs) == 0 {
			continue
		}
		var metadata []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		request := map[string]any{"conversation_ids": conversationIDs, "include_full_history": false}
		if err := c.workMetadata(ctx, "/conversations/batch", request, &metadata); err != nil {
			return
		}
		titles := make(map[string]string, len(metadata))
		for _, row := range metadata {
			titles[row.ID] = strings.TrimSpace(row.Title)
		}
		for _, i := range batch {
			if title := titles[links[strings.ToLower(threads[i].ID)].ConversationID]; title != "" {
				threads[i].Title = title
			}
		}
	}
}

func (c *client) workMetadata(ctx context.Context, path string, in, out any) error {
	cred, err := c.credentials()
	if err != nil {
		return err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.workEndpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", cred.Account)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("ChatGPT Work metadata returned HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(out)
}
