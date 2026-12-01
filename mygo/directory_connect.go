package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
)

func directoryRootConfig(provider directoryProvider, raw string) (string, string, error) {
	root, typeID := raw, provider.Root.DefaultType
	if root == "" {
		root = provider.Root.DefaultID
	}
	if strings.HasPrefix(strings.ToLower(raw), "https:") {
		safe, err := directoryURL(raw, provider)
		if err != nil {
			return "", "", err
		}
		u, _ := url.Parse(safe)
		path := strings.Trim(u.EscapedPath(), "/")
		found := false
		for prefix, kind := range provider.Root.URLTypes {
			if strings.HasPrefix(path, prefix+"/") {
				root, err = url.PathUnescape(strings.TrimPrefix(path, prefix+"/"))
				if err != nil {
					return "", "", fmt.Errorf("BAD_REQUEST")
				}
				typeID = kind
				found = true
				break
			}
		}
		if !found {
			return "", "", fmt.Errorf("BAD_REQUEST")
		}
	}
	if !directoryRemoteID(root) || !directoryRemoteID(typeID) {
		return "", "", fmt.Errorf("BAD_REQUEST")
	}
	return root, typeID, nil
}

// kdocsRootRef 描述用户给出的挂载入口：文件夹 ID、分享链接 ID 或团队文档库盘 ID。
type kdocsRootRef struct {
	FileID  string
	LinkID  string
	ScopeID string
}

// parseKdocsRoot 接受空值（我的文档）、文件夹 ID、365 团队文档库链接与金山分享链接。
// URL 中的数字 ID 与接口真实 ID 可能不同，由后续 get_file_info 解析后采用。
func parseKdocsRoot(p directoryProvider, raw string) (kdocsRootRef, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return kdocsRootRef{FileID: p.Root.DefaultID}, nil
	}
	if strings.HasPrefix(strings.ToLower(raw), "https:") {
		if _, err := directoryURL(raw, p); err != nil {
			return kdocsRootRef{}, err
		}
		u, err := url.Parse(raw)
		if err != nil {
			return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
		}
		segments := []string{}
		for _, part := range strings.Split(strings.Trim(u.Path, "/"), "/") {
			decoded, err := url.PathUnescape(part)
			if err != nil || decoded == "" {
				return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
			}
			segments = append(segments, decoded)
		}
		// https://365.kdocs.cn/ent/<company>/<drive>/<folder>
		if segments[0] == "ent" && (len(segments) == 3 || len(segments) == 4) {
			drive, folder := segments[2], "0"
			if len(segments) == 4 {
				folder = segments[3]
			}
			if !directoryRemoteID(drive) || !directoryRemoteID(folder) {
				return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
			}
			return kdocsRootRef{FileID: folder, ScopeID: drive}, nil
		}
		// https://www.kdocs.cn/l/<link_id>：分享链接，交给 get_file_info 解析实体。
		if len(segments) == 2 && segments[0] == "l" {
			if !directoryRemoteID(segments[1]) {
				return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
			}
			return kdocsRootRef{FileID: segments[1], LinkID: segments[1]}, nil
		}
		return kdocsRootRef{}, fmt.Errorf("KDOCS_LINK_UNSUPPORTED")
	}
	if !directoryRemoteID(raw) {
		return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
	}
	return kdocsRootRef{FileID: raw}, nil
}
func (s *directoryPluginService) connect(input map[string]any) (any, error) {
	return s.connectWithSeq(input, nil)
}
func (s *directoryPluginService) connectWithSeq(input map[string]any, expectedSeq *int) (any, error) {
	s.mu.Lock()
	seq := s.seq
	if expectedSeq != nil && seq != *expectedSeq {
		s.mu.Unlock()
		return nil, fmt.Errorf("SUPERSEDED")
	}
	if s.root == "" {
		s.mu.Unlock()
		return nil, fmt.Errorf("NO_WORKSPACE")
	}
	saved := s.savedLocked()
	mountID := directoryText(input["id"], 256)
	m := directoryMount{ProviderID: directoryText(input["providerId"], 256), RootID: directoryText(input["rootId"], 4096), Name: directoryText(input["name"], 256)}
	if mountID != "" {
		for _, one := range saved {
			if one.ID == mountID {
				m = one
				// 旧版本的挂载没有盘号：固定时带来的所选盘号在这里补上，之后的请求才带 drive_id。
				if m.ScopeID == "" {
					m.ScopeID = directoryText(input["scopeId"], 256)
				}
			}
		}
		if m.ID == "" {
			s.mu.Unlock()
			return nil, fmt.Errorf("NOT_FOUND")
		}
	}
	p, exists := s.providers[m.ProviderID]
	s.mu.Unlock()
	rootLink := ""
	if exists && mountID == "" {
		if p.Transport == "kdocs-skill" {
			ref, err := parseKdocsRoot(p, m.RootID)
			if err != nil {
				return nil, err
			}
			m.RootID, m.RootType, rootLink = ref.FileID, p.Root.DefaultType, ref.LinkID
			if ref.ScopeID != "" {
				m.ScopeID = ref.ScopeID
			}
			if scope := directoryText(input["scopeId"], 256); scope != "" {
				m.ScopeID = scope
			}
		} else {
			root, rootType, err := directoryRootConfig(p, m.RootID)
			if err != nil {
				return nil, err
			}
			m.RootID = root
			m.RootType = rootType
		}
	}
	token := directoryText(input["token"], 4096)
	if !exists || !directoryRemoteID(m.RootID) || (p.Transport != "kdocs-skill" && (token == "" || strings.ContainsAny(token, " \t\r\n"))) {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	if p.Transport == "kdocs-skill" && token != "" {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	if m.ID == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("NETWORK")
		}
		m.ID = hex.EncodeToString(buf)
	}
	if m.Name == "" {
		m.Name = "云文档"
	}
	ctx, cancel := context.WithCancel(context.Background())
	rootType := m.RootType
	if rootType == "" {
		rootType = p.Root.DefaultType
	}
	root := directoryNode{ID: m.RootID, Name: m.Name, Type: rootType, Kind: p.Root.Kind, ScopeID: m.ScopeID, LinkID: rootLink}
	session := &directorySession{attemptID: directoryText(input["attemptId"], 128), cursors: map[string]map[string]bool{}, mount: m, provider: p, token: token, seq: seq, ctx: ctx, cancel: cancel, nodes: map[string]directoryNode{root.ID: root}, cache: map[string]directoryCache{}}
	s.mu.Lock()
	s.connecting[session] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.connecting, session); s.mu.Unlock() }()
	if p.Transport == "kdocs-skill" {
		identity, err := s.kdocs.identity(ctx)
		if err != nil {
			cancel()
			return nil, err
		}
		session.kdocsIdentity = identity
		if root.ID == "0" {
			// 团队文档库根：没有文件夹实体，用盘 ID 直接列根目录。
			if p.Library != nil {
				if body, err := s.request(session, *p.Library, root, ""); err == nil {
					if name := directoryText(directoryGet(directoryGet(body, "data"), "drive.name"), 256); name != "" && (m.Name == "" || m.Name == "云文档") {
						m.Name, root.Name = name, name
					}
				}
			}
			session.nodes[root.ID] = root
		} else if root.ID != p.Root.DefaultID {
			body, err := s.request(session, p.Details, root, "")
			if err != nil {
				cancel()
				return nil, err
			}
			items, ok := directoryGet(body, p.Details.Entries).([]any)
			if !ok || len(items) != 1 {
				cancel()
				return nil, fmt.Errorf("BAD_RESPONSE")
			}
			resolved, err := directoryNormalize(items[0], p, p.Details.Fields)
			if err != nil {
				cancel()
				return nil, err
			}
			if resolved.Kind != "directory" {
				cancel()
				return nil, fmt.Errorf("KDOCS_FOLDER_ONLY")
			}
			if resolved.ScopeID == "" {
				resolved.ScopeID = m.ScopeID
			}
			// 链接别名只在首次连接时换成真实实体；重连已保存的挂载必须仍是同一个文件夹和盘。
			if mountID != "" && (resolved.ID != root.ID || (m.ScopeID != "" && resolved.ScopeID != "" && resolved.ScopeID != m.ScopeID)) {
				cancel()
				return nil, fmt.Errorf("BAD_RESPONSE")
			}
			// 链接里的数字 ID 与接口真实 ID 可能不同，采用解析后的实体。
			delete(session.nodes, root.ID)
			root = resolved
			if m.Name != "" && m.Name != "云文档" {
				root.Name = m.Name
			} else {
				m.Name, root.Name = resolved.Name, resolved.Name
			}
			m.RootID, m.ScopeID = root.ID, root.ScopeID
			session.nodes[root.ID] = root
		}
		session.mount = m
	}
	if p.Initialize != nil {
		body, err := s.request(session, *p.Initialize, root, "")
		if err != nil {
			cancel()
			return nil, err
		}
		resolved, err := directoryNormalize(directoryGet(body, p.Initialize.Node), p, p.Initialize.Fields)
		if err != nil {
			cancel()
			return nil, err
		}
		if resolved.ID != root.ID {
			cancel()
			return nil, fmt.Errorf("BAD_RESPONSE")
		}
		root = resolved
		root.Kind = p.Root.Kind
		root.Name = m.Name
		session.nodes[root.ID] = root
		session.scopeID = root.ScopeID
	}
	if _, err := s.page(session, root.ID, "", false); err != nil {
		cancel()
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if seq != s.seq || ctx.Err() != nil {
		cancel()
		return nil, fmt.Errorf("SUPERSEDED")
	}
	next := s.savedLocked()
	found := false
	for i := range next {
		if next[i].ID == m.ID {
			found = true
			// 重连已保存的挂载时写回解析结果，旧版本保存的挂载会在这里补上盘号。
			next[i] = m
		}
	}
	if !found {
		if mountID != "" {
			cancel()
			return nil, fmt.Errorf("NOT_FOUND")
		}
		if len(next) >= 32 {
			cancel()
			return nil, fmt.Errorf("LIMIT")
		}
		next = append(next, m)
	}
	s.persistLocked(next)
	if old := s.sessions[m.ID]; old != nil {
		old.cancel()
	}
	s.sessions[m.ID] = session
	return map[string]any{"id": m.ID, "providerId": m.ProviderID, "rootId": m.RootID, "scopeId": m.ScopeID, "name": m.Name, "rootKind": p.Root.Kind, "connected": true}, nil
}
