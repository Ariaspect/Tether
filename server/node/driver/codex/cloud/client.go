// Package cloud connects to an existing OpenAI-hosted Codex conversation.
package cloud

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

const (
	service        = "/oaiproto.codex_app_server_backend.ThreadService/"
	origin         = "https://codex-cloud-backend.chatgpt.com"
	workOrigin     = "https://chatgpt.com/backend-api"
	requestTimeout = 20 * time.Second
	maxMessage     = 64 << 20
)

var httpClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type credential struct {
	AccessToken string `json:"access_token"`
	Account     string `json:"account_id"`
}

type client struct {
	endpoint     string
	workEndpoint string
	http         *http.Client
	login        func() (credential, error)
	account      string
}

func login() (credential, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return credential{}, err
		}
		home = filepath.Join(userHome, ".codex")
	}
	var auth struct {
		Mode   string     `json:"auth_mode"`
		Tokens credential `json:"tokens"`
	}
	raw, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil || json.Unmarshal(raw, &auth) != nil || (auth.Mode != "chatgpt" && auth.Mode != "") || auth.Tokens.AccessToken == "" || auth.Tokens.Account == "" {
		return credential{}, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Sign in with ChatGPT using Codex file credential storage on this node"))
	}
	return auth.Tokens, nil
}

func newClient() (*client, error) {
	cred, err := login()
	if err != nil {
		return nil, err
	}
	return &client{endpoint: origin, workEndpoint: workOrigin, http: httpClient, login: login, account: cred.Account}, nil
}

func (c *client) credentials() (credential, error) {
	cred, err := c.login()
	if err != nil {
		return credential{}, err
	}
	if cred.Account != c.account {
		return credential{}, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Sign in to the original ChatGPT workspace for this Cloud thread"))
	}
	return cred, nil
}

func (c *client) request(ctx context.Context, method string, data []byte) (*http.Response, error) {
	cred, err := c.credentials()
	if err != nil {
		return nil, err
	}
	if len(data) > maxMessage {
		return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("The Codex Cloud message is too large"))
	}
	header := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(data)))
	body := append(header, data...)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+service+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/grpc")
	request.Header.Set("TE", "trailers")
	request.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	request.Header.Set("ChatGPT-Account-ID", cred.Account)
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/grpc") {
		response.Body.Close()
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return nil, rpcError("16")
		}
		return nil, fmt.Errorf("Codex Cloud %s returned HTTP %d", method, response.StatusCode)
	}
	if status := response.Header.Get("Grpc-Status"); status != "" {
		response.Body.Close()
		return nil, rpcError(status)
	}
	return response, nil
}

func rpcError(status string) error {
	switch status {
	case "5":
		return connect.NewError(connect.CodeNotFound, l10n.T("The Codex Cloud thread was not found"))
	case "7", "16":
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("Codex Cloud rejected this login. Sign in again with Codex on this node"))
	case "8":
		return connect.NewError(connect.CodeResourceExhausted, l10n.T("Codex Cloud is rate limited"))
	default:
		return fmt.Errorf("Codex Cloud returned gRPC status %q", status)
	}
}

func readFrame(r io.Reader) ([]byte, error) {
	var buf [5]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(buf[1:])
	if buf[0] != 0 || size > maxMessage {
		return nil, errors.New("invalid Codex Cloud response frame")
	}
	data := make([]byte, size)
	_, err := io.ReadFull(r, data)
	return data, err
}

func (c *client) call(ctx context.Context, method string, data []byte) (message, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	res, err := c.request(ctx, method, data)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	frame, err := readFrame(res.Body)
	if err != nil {
		if status := res.Trailer.Get("Grpc-Status"); status != "" && status != "0" {
			return nil, rpcError(status)
		}
		return nil, err
	}
	// A response body alone does not acknowledge a mutation. Read the final
	// status and never retry a write with an uncertain outcome.
	if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != io.EOF {
		return nil, errors.New("expected one Codex Cloud response frame")
	}
	if status := res.Trailer.Get("Grpc-Status"); status != "0" {
		return nil, rpcError(status)
	}
	return decode(frame)
}

func Conversations(ctx context.Context) ([]driver.CloudConversation, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	var threads []driver.CloudConversation
	var missingNames []int
	err = collectPages(func(cursor string) (message, error) {
		data := appendNumber(nil, 2, 50)
		data = appendNumber(data, 3, 3) // recent first
		data = appendNumber(data, 4, 2)
		data = appendNumber(data, 5, 0)  // current threads
		data = appendBytes(data, 6, nil) // all client originators
		if cursor != "" {
			data = appendText(data, 1, cursor)
		}
		return c.call(ctx, "ListThreads", data)
	}, func(row message) (bool, error) {
		id := row.text(14)
		if id == "" || (len(row[3]) > 0 && row.number(3) == 0) || row.number(9) != 0 {
			return false, nil
		}
		git, err := row.child(12)
		if err != nil {
			return false, err
		}
		status, err := row.child(29)
		if err != nil {
			return false, err
		}
		title := strings.TrimSpace(row.text(17))
		if title == "" {
			missingNames = append(missingNames, len(threads))
			title = row.text(21)
		}
		threads = append(threads, driver.CloudConversation{
			ID: id, Handle: c.account + "/" + id, Title: title, Model: row.text(15), Repository: repositoryLabel(git.text(2)),
			Updated: time.Unix(row.number(32), 0), Active: len(status[4]) != 0,
		})
		return false, nil
	})
	if err == nil && len(missingNames) != 0 {
		c.fillWorkTitles(ctx, threads, missingNames)
	}
	return threads, err
}

func repositoryLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host + u.EscapedPath()
}
