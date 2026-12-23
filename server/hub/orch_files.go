package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/node/files"
)

func (h *Hub) bridgeNodeHTTPClient(targetNode string) (*http.Client, error) {
	hc, err := h.nodes.HTTPClient(targetNode)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil, connect.Errorf(connect.CodeUnavailable, l10n.T("Node %q is unavailable for now"), targetNode)
	}
	return hc, err
}

func (h *Hub) resolveBridgeWorkspace(ctx context.Context, client *connect.Client, targetNode, requested string) (string, error) {
	if ws := strings.TrimSpace(requested); ws != "" {
		return ws, nil
	}
	wsRes, err := nodev1connect.NewWorkspaceServiceClient(client).ListWorkspaces(ctx, &nodev1.ListWorkspacesRequest{})
	if err != nil {
		return "", err
	}
	if len(wsRes.Workspaces) == 1 {
		return wsRes.Workspaces[0].Name, nil
	}
	return "", connect.Errorf(connect.CodeInvalidArgument, l10n.T("Target node %s has several workspaces; choose one with --workspace"), targetNode)
}

func (h *Hub) handleBridgeFileCall(ctx context.Context, fromNodeID, method string, payload []byte) ([]byte, error) {
	switch method {
	case orch.MethodFileList:
		var req orch.FileListRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		ws, err := h.resolveBridgeWorkspace(ctx, c, req.TargetNode, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		res, err := nodev1connect.NewFileServiceClient(c).ListDirectory(ctx, &nodev1.ListDirectoryRequest{
			Workspace: ws,
			Path:      req.Path,
		})
		if err != nil {
			return nil, err
		}
		out := orch.FileListResponse{
			NodeID:    req.TargetNode,
			Workspace: ws,
			Directory: res.GetDirectory().GetPath(),
			Entries:   make([]orch.FileEntry, 0, len(res.Entries)),
			Truncated: res.Truncated,
		}
		for _, e := range res.Entries {
			fe := orch.FileEntry{
				Path:      e.Path,
				Directory: e.Directory,
				Size:      e.Size,
				Symlink:   e.Symlink,
				Ignored:   e.Ignored,
			}
			if e.ModifyTime != nil {
				fe.ModifyTime = e.ModifyTime.AsTime().UTC().Format(time.RFC3339)
			}
			out.Entries = append(out.Entries, fe)
		}
		return json.Marshal(out)

	case orch.MethodFileSearch:
		var req orch.FileSearchRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		ws, err := h.resolveBridgeWorkspace(ctx, c, req.TargetNode, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		res, err := nodev1connect.NewFileServiceClient(c).SearchFiles(ctx, &nodev1.SearchFilesRequest{
			Workspace: ws,
			Query:     req.Query,
			Limit:     req.Limit,
		})
		if err != nil {
			return nil, err
		}
		out := orch.FileSearchResponse{
			NodeID:    req.TargetNode,
			Workspace: ws,
			Matches:   make([]orch.FileSearchMatch, 0, len(res.Matches)),
		}
		for _, m := range res.Matches {
			out.Matches = append(out.Matches, orch.FileSearchMatch{Path: m.Path, Directory: m.Directory})
		}
		return json.Marshal(out)

	case orch.MethodFileRead:
		var req orch.FileReadRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		c, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		ws, err := h.resolveBridgeWorkspace(ctx, c, req.TargetNode, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		res, err := nodev1connect.NewFileServiceClient(c).ReadFile(ctx, &nodev1.ReadFileRequest{
			Workspace: ws,
			Path:      req.Path,
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.FileReadResponse{
			NodeID:    req.TargetNode,
			Workspace: ws,
			Path:      res.GetFile().GetPath(),
			Size:      res.GetFile().GetSize(),
			MimeType:  res.MimeType,
			Text:      res.Text,
			Binary:    res.Binary,
			Truncated: res.Truncated,
			SHA256:    res.Sha256,
		})

	case orch.MethodFilePull:
		var req orch.FilePullRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		srcConnect, err := h.bridgeNodeClient(req.SourceNode)
		if err != nil {
			return nil, err
		}
		srcWS, err := h.resolveBridgeWorkspace(ctx, srcConnect, req.SourceNode, req.SourceWorkspace)
		if err != nil {
			return nil, err
		}
		srcHTTP, err := h.bridgeNodeHTTPClient(req.SourceNode)
		if err != nil {
			return nil, err
		}
		dstHTTP, err := h.bridgeNodeHTTPClient(fromNodeID)
		if err != nil {
			return nil, err
		}
		srcQuery := url.Values{"workspace": {srcWS}, "path": {req.SourcePath}}
		dstQuery := url.Values{
			"workspace": {req.CallerWorkspace},
			"session":   {req.CallerSession},
			"dest":      {req.DestPath},
		}
		if req.Force {
			dstQuery.Set("force", "1")
		}
		xfer, err := streamTransferBetweenNodes(ctx, srcHTTP, srcQuery, dstHTTP, dstQuery)
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.FileTransferResponse{
			Kind:            string(xfer.Kind),
			SourceNode:      req.SourceNode,
			SourceWorkspace: srcWS,
			SourcePath:      req.SourcePath,
			TargetNode:      fromNodeID,
			TargetWorkspace: req.CallerWorkspace,
			DestPath:        xfer.DestPath,
			FilesCopied:     xfer.FilesCopied,
			BytesCopied:     xfer.BytesCopied,
			Paths:           xfer.Paths,
			TruncatedPaths:  xfer.TruncatedPaths,
		})

	case orch.MethodFilePush:
		var req orch.FilePushRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if cfg, err := h.fleetConfig(); err == nil && cfg.GetRemoteFileWritePolicy() == nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_DENY {
			return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("Writing files to another machine is disabled in Settings"))
		}
		dstConnect, err := h.bridgeNodeClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		dstWS, err := h.resolveBridgeWorkspace(ctx, dstConnect, req.TargetNode, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		srcHTTP, err := h.bridgeNodeHTTPClient(fromNodeID)
		if err != nil {
			return nil, err
		}
		dstHTTP, err := h.bridgeNodeHTTPClient(req.TargetNode)
		if err != nil {
			return nil, err
		}
		srcQuery := url.Values{
			"workspace": {req.CallerWorkspace},
			"session":   {req.CallerSession},
			"path":      {req.SourcePath},
		}
		dstQuery := url.Values{
			"workspace": {dstWS},
			"dest":      {req.DestPath},
		}
		if req.Force {
			dstQuery.Set("force", "1")
		}
		xfer, err := streamTransferBetweenNodes(ctx, srcHTTP, srcQuery, dstHTTP, dstQuery)
		if err != nil {
			return nil, err
		}
		return json.Marshal(orch.FileTransferResponse{
			Kind:            string(xfer.Kind),
			SourceNode:      fromNodeID,
			SourceWorkspace: req.CallerWorkspace,
			SourcePath:      req.SourcePath,
			TargetNode:      req.TargetNode,
			TargetWorkspace: dstWS,
			DestPath:        xfer.DestPath,
			FilesCopied:     xfer.FilesCopied,
			BytesCopied:     xfer.BytesCopied,
			Paths:           xfer.Paths,
			TruncatedPaths:  xfer.TruncatedPaths,
		})

	default:
		return nil, connect.Errorf(connect.CodeNotFound, "unknown file bridge method %q", method)
	}
}

func streamTransferBetweenNodes(ctx context.Context, srcHTTP *http.Client, srcQuery url.Values, dstHTTP *http.Client, dstQuery url.Values) (*files.TransferResult, error) {
	exportURL := "http://node/internal/transfer/export?" + srcQuery.Encode()
	exportReq, err := http.NewRequestWithContext(ctx, http.MethodGet, exportURL, nil)
	if err != nil {
		return nil, err
	}
	exportResp, err := srcHTTP.Do(exportReq)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	defer exportResp.Body.Close()
	if exportResp.StatusCode < 200 || exportResp.StatusCode >= 300 {
		return nil, readTransferHTTPError(exportResp)
	}

	kind := exportResp.Header.Get(files.HeaderTransferKind)
	dstQuery.Set("kind", kind)
	importURL := "http://node/internal/transfer/import?" + dstQuery.Encode()
	importReq, err := http.NewRequestWithContext(ctx, http.MethodPost, importURL, exportResp.Body)
	if err != nil {
		return nil, err
	}
	importReq.Header.Set("Content-Type", "application/x-tar")
	importResp, err := dstHTTP.Do(importReq)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	defer importResp.Body.Close()
	if importResp.StatusCode < 200 || importResp.StatusCode >= 300 {
		return nil, readTransferHTTPError(importResp)
	}
	var res files.TransferResult
	if err := json.NewDecoder(importResp.Body).Decode(&res); err != nil {
		return nil, connect.Errorf(connect.CodeInternal, l10n.T("Couldn't parse the transfer result: %v"), err)
	}
	return &res, nil
}

func readTransferHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return connect.NewError(connectCodeFromString(e.Code), e.Message)
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = resp.Status
	}
	return connect.NewError(connect.CodeInternal, msg)
}

func connectCodeFromString(code string) connect.Code {
	switch code {
	case "canceled":
		return connect.CodeCanceled
	case "invalid_argument":
		return connect.CodeInvalidArgument
	case "deadline_exceeded":
		return connect.CodeDeadlineExceeded
	case "not_found":
		return connect.CodeNotFound
	case "already_exists":
		return connect.CodeAlreadyExists
	case "permission_denied":
		return connect.CodePermissionDenied
	case "resource_exhausted":
		return connect.CodeResourceExhausted
	case "failed_precondition":
		return connect.CodeFailedPrecondition
	case "unavailable":
		return connect.CodeUnavailable
	case "unauthenticated":
		return connect.CodeUnauthenticated
	default:
		return connect.CodeInternal
	}
}
