package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/node/files"
	"github.com/kheesu/tether/server/node/session"
	wstarget "github.com/kheesu/tether/server/node/target"
)

func (h orchHandler) dispatchFile(ctx context.Context, claims session.CallerClaims, localID, method string, body io.Reader) (any, error) {
	isRemote := func(target string) bool {
		return target != "" && target != localID
	}

	switch method {
	case orch.MethodFileList:
		var req orch.FileListRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if isRemote(req.TargetNode) {
			var res orch.FileListResponse
			if err := h.n.bridge.Call(ctx, method, req, &res); err != nil {
				return nil, err
			}
			return res, nil
		}
		ws, err := h.resolveLocalWorkspace(ctx, claims.Session, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		atCtx, dir, err := h.n.workspaces.At(ctx, ws)
		if err != nil {
			return nil, err
		}
		listed, err := files.List(atCtx, dir, req.Path)
		if err != nil {
			return nil, err
		}
		return convertFileListResponse(localID, ws, listed), nil

	case orch.MethodFileSearch:
		var req orch.FileSearchRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if strings.TrimSpace(req.Query) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("query can't be empty"))
		}
		if isRemote(req.TargetNode) {
			var res orch.FileSearchResponse
			if err := h.n.bridge.Call(ctx, method, req, &res); err != nil {
				return nil, err
			}
			return res, nil
		}
		ws, err := h.resolveLocalWorkspace(ctx, claims.Session, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		atCtx, dir, err := h.n.workspaces.At(ctx, ws)
		if err != nil {
			return nil, err
		}
		n, err := limit(req.Limit, 50)
		if err != nil {
			return nil, err
		}
		matches, err := fileIndex.Search(atCtx, dir, req.Query, n)
		if err != nil {
			return nil, err
		}
		out := orch.FileSearchResponse{NodeID: localID, Workspace: ws, Matches: make([]orch.FileSearchMatch, 0, len(matches))}
		for _, m := range matches {
			out.Matches = append(out.Matches, orch.FileSearchMatch{Path: m.Path, Directory: m.Directory})
		}
		return out, nil

	case orch.MethodFileRead:
		var req orch.FileReadRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if strings.TrimSpace(req.Path) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("path can't be empty"))
		}
		if isRemote(req.TargetNode) {
			var res orch.FileReadResponse
			if err := h.n.bridge.Call(ctx, method, req, &res); err != nil {
				return nil, err
			}
			return res, nil
		}
		ws, err := h.resolveLocalWorkspace(ctx, claims.Session, req.TargetWorkspace)
		if err != nil {
			return nil, err
		}
		atCtx, dir, err := h.n.workspaces.At(ctx, ws)
		if err != nil {
			return nil, err
		}
		res, err := files.Read(atCtx, dir, req.Path)
		if err != nil {
			return nil, err
		}
		return convertFileReadResponse(localID, ws, res), nil

	case orch.MethodFilePull:
		var req orch.FilePullRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if strings.TrimSpace(req.SourcePath) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("path can't be empty"))
		}
		callerSess, err := h.n.sessions.Get(claims.Session)
		if err != nil {
			return nil, err
		}
		callerSnap, err := callerSess.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		destPath := strings.TrimSpace(req.DestPath)
		if destPath == "" {
			destPath = files.DefaultTransferDest(req.SourcePath)
		}
		if isRemote(req.SourceNode) {
			req.DestPath = destPath
			req.CallerWorkspace = callerSnap.Workspace
			req.CallerSession = claims.Session
			var res orch.FileTransferResponse
			if err := h.n.bridge.Call(ctx, method, req, &res); err != nil {
				return nil, err
			}
			return res, nil
		}

		srcWS := strings.TrimSpace(req.SourceWorkspace)
		if srcWS == "" {
			srcWS = callerSnap.Workspace
		}
		srcTarget, srcDir, err := h.n.workspaces.Place(srcWS)
		if err != nil {
			return nil, err
		}
		dstTarget, dstDir, err := h.n.resolveTransferRoot(callerSnap.Workspace, claims.Session)
		if err != nil {
			return nil, err
		}
		srcCtx := wstarget.WithContext(ctx, srcTarget)
		dstCtx := wstarget.WithContext(ctx, dstTarget)
		plan, err := files.PlanTransfer(srcCtx, srcDir, req.SourcePath)
		if err != nil {
			return nil, err
		}
		xfer, err := files.CopyPlan(srcCtx, srcDir, plan, dstCtx, dstDir, destPath, req.Force)
		if err != nil {
			return nil, err
		}
		fileIndex.Invalidate(dstCtx, dstDir)
		return orch.FileTransferResponse{
			Kind:            string(xfer.Kind),
			SourceNode:      localID,
			SourceWorkspace: srcWS,
			SourcePath:      plan.SourcePath,
			TargetNode:      localID,
			TargetWorkspace: callerSnap.Workspace,
			DestPath:        xfer.DestPath,
			FilesCopied:     xfer.FilesCopied,
			BytesCopied:     xfer.BytesCopied,
			Paths:           xfer.Paths,
			TruncatedPaths:  xfer.TruncatedPaths,
		}, nil

	case orch.MethodFilePush:
		var req orch.FilePushRequest
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			return nil, connect.Errorf(connect.CodeInvalidArgument, l10n.T("Invalid request: %v"), err)
		}
		if strings.TrimSpace(req.SourcePath) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, l10n.T("path can't be empty"))
		}
		callerSess, err := h.n.sessions.Get(claims.Session)
		if err != nil {
			return nil, err
		}
		callerSnap, err := callerSess.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		destPath := strings.TrimSpace(req.DestPath)
		if destPath == "" {
			destPath = files.DefaultTransferDest(req.SourcePath)
		}

		// Inspect the caller's source first so errors fail fast and any approval
		// card displays exact file counts and byte sizes.
		srcTarget, srcDir, err := h.n.resolveTransferRoot(callerSnap.Workspace, claims.Session)
		if err != nil {
			return nil, err
		}
		srcCtx := wstarget.WithContext(ctx, srcTarget)
		plan, err := files.PlanTransfer(srcCtx, srcDir, req.SourcePath)
		if err != nil {
			return nil, err
		}

		if isRemote(req.TargetNode) {
			targetLabel, wsLabel, resolvedWS, err := h.resolveRemotePushTarget(ctx, req.TargetNode, req.TargetWorkspace)
			if err != nil {
				return nil, err
			}
			if resolvedWS != "" {
				req.TargetWorkspace = resolvedWS
			}
			if err := h.authorizeRemoteFileWrite(ctx, callerSess, plan, targetLabel, wsLabel, destPath, req.Force); err != nil {
				return nil, err
			}
			req.DestPath = destPath
			req.CallerWorkspace = callerSnap.Workspace
			req.CallerSession = claims.Session
			var res orch.FileTransferResponse
			if err := h.n.bridge.Call(ctx, method, req, &res); err != nil {
				return nil, err
			}
			return res, nil
		}

		dstWSName := strings.TrimSpace(req.TargetWorkspace)
		if dstWSName == "" {
			dstWSName = callerSnap.Workspace
		}
		dstWS, err := h.n.workspaces.get(dstWSName)
		if err != nil {
			return nil, err
		}
		dstTarget, dstDir, err := h.n.workspaces.Place(dstWSName)
		if err != nil {
			return nil, err
		}
		// Pushing between a local workspace and an SSH remote target (or between
		// two different SSH targets) crosses machine boundaries and follows the
		// remote file write policy.
		if dstTarget.ID() != srcTarget.ID() {
			targetLabel := dstTarget.ID()
			if dstWS.Target != "" {
				targetLabel = dstWS.Target
			}
			wsLabel := formatWorkspaceLabel(dstWS.Title, dstWS.Name)
			if err := h.authorizeRemoteFileWrite(ctx, callerSess, plan, targetLabel, wsLabel, destPath, req.Force); err != nil {
				return nil, err
			}
		}

		dstCtx := wstarget.WithContext(ctx, dstTarget)
		xfer, err := files.CopyPlan(srcCtx, srcDir, plan, dstCtx, dstDir, destPath, req.Force)
		if err != nil {
			return nil, err
		}
		fileIndex.Invalidate(dstCtx, dstDir)
		return orch.FileTransferResponse{
			Kind:            string(xfer.Kind),
			SourceNode:      localID,
			SourceWorkspace: callerSnap.Workspace,
			SourcePath:      plan.SourcePath,
			TargetNode:      localID,
			TargetWorkspace: dstWSName,
			DestPath:        xfer.DestPath,
			FilesCopied:     xfer.FilesCopied,
			BytesCopied:     xfer.BytesCopied,
			Paths:           xfer.Paths,
			TruncatedPaths:  xfer.TruncatedPaths,
		}, nil

	default:
		return nil, connect.Errorf(connect.CodeNotFound, "unknown file method %q", method)
	}
}

func (h orchHandler) resolveLocalWorkspace(ctx context.Context, callerSession, requested string) (string, error) {
	if ws := strings.TrimSpace(requested); ws != "" {
		return ws, nil
	}
	sess, err := h.n.sessions.Get(callerSession)
	if err != nil {
		return "", err
	}
	snap, err := sess.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	return snap.Workspace, nil
}

// resolveRemotePushTarget resolves display labels and validates workspace
// selection before showing an approval prompt.
func (h orchHandler) resolveRemotePushTarget(ctx context.Context, targetNode, targetWS string) (nodeLabel, wsLabel, resolvedWS string, err error) {
	nodeLabel = targetNode
	resolvedWS = strings.TrimSpace(targetWS)
	wsLabel = resolvedWS

	var nodesRes orch.NodesListResponse
	if berr := h.n.bridge.Call(ctx, orch.MethodNodesList, orch.NodesListRequest{SkipAgents: true}, &nodesRes); berr != nil {
		return nodeLabel, wsLabel, resolvedWS, nil
	}
	for _, n := range nodesRes.Nodes {
		if n.ID != targetNode {
			continue
		}
		if !n.Online {
			return "", "", "", connect.Errorf(connect.CodeUnavailable, l10n.T("Node %q is unavailable for now"), targetNode)
		}
		if n.Title != "" && n.Title != n.ID {
			nodeLabel = fmt.Sprintf("%s (%s)", n.Title, n.ID)
		}
		if resolvedWS == "" {
			if len(n.Workspaces) == 1 {
				resolvedWS = n.Workspaces[0].Name
				wsLabel = formatWorkspaceLabel(n.Workspaces[0].Title, n.Workspaces[0].Name)
			} else {
				return "", "", "", connect.Errorf(connect.CodeInvalidArgument, l10n.T("Target node %s has several workspaces; choose one with --workspace"), targetNode)
			}
		} else {
			for _, w := range n.Workspaces {
				if w.Name == resolvedWS {
					wsLabel = formatWorkspaceLabel(w.Title, w.Name)
					break
				}
			}
		}
		break
	}
	return nodeLabel, wsLabel, resolvedWS, nil
}

func (h orchHandler) authorizeRemoteFileWrite(ctx context.Context, callerSess *session.Session, plan *files.TransferPlan, targetLabel, wsLabel, destPath string, force bool) error {
	switch h.n.RemoteFileWritePolicy() {
	case nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_ALLOW:
		return nil
	case nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_DENY:
		return connect.NewError(connect.CodePermissionDenied, l10n.T("Writing files to another machine is disabled in Settings"))
	default:
		title := l10n.T("Write files to another machine")
		body := formatRemoteWritePromptBody(plan, targetLabel, wsLabel, destPath, force)
		allowed, err := callerSess.RequestApproval(ctx, title, body)
		if err != nil {
			return err
		}
		if !allowed {
			return connect.NewError(connect.CodePermissionDenied, l10n.T("User denied writing files to another machine"))
		}
		return nil
	}
}

func formatWorkspaceLabel(title, name string) string {
	if title != "" && title != name {
		return fmt.Sprintf("%s (%s)", title, name)
	}
	return name
}

func formatRemoteWritePromptBody(plan *files.TransferPlan, targetLabel, wsLabel, destPath string, force bool) string {
	srcDisplay := cmp.Or(plan.SourcePath, ".")
	destDisplay := cmp.Or(destPath, ".")
	var summary string
	if plan.Kind == files.TransferKindDir {
		summary = fmt.Sprintf(l10n.T("Copy directory `%s` (%d files, %s) to another machine:"), srcDisplay, plan.FileCount, formatByteCount(plan.TotalBytes))
	} else {
		summary = fmt.Sprintf(l10n.T("Copy file `%s` (%s) to another machine:"), srcDisplay, formatByteCount(plan.TotalBytes))
	}
	var b strings.Builder
	b.WriteString(summary)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "- **%s:** %s\n", l10n.T("Machine"), targetLabel)
	fmt.Fprintf(&b, "- **%s:** %s\n", l10n.T("Workspace"), wsLabel)
	if force {
		fmt.Fprintf(&b, "- **%s:** `%s` (%s)", l10n.T("Destination"), destDisplay, l10n.T("overwrite existing"))
	} else {
		fmt.Fprintf(&b, "- **%s:** `%s`", l10n.T("Destination"), destDisplay)
	}
	return b.String()
}

func formatByteCount(n int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
	)
	switch {
	case n >= mb:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func convertFileListResponse(nodeID, ws string, res *nodev1.ListDirectoryResponse) orch.FileListResponse {
	out := orch.FileListResponse{
		NodeID:    nodeID,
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
	return out
}

func convertFileReadResponse(nodeID, ws string, res *nodev1.ReadFileResponse) orch.FileReadResponse {
	return orch.FileReadResponse{
		NodeID:    nodeID,
		Workspace: ws,
		Path:      res.GetFile().GetPath(),
		Size:      res.GetFile().GetSize(),
		MimeType:  res.MimeType,
		Text:      res.Text,
		Binary:    res.Binary,
		Truncated: res.Truncated,
		SHA256:    res.Sha256,
	}
}
