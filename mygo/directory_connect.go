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
			}
		}
		if m.ID == "" {
			s.mu.Unlock()
			return nil, fmt.Errorf("NOT_FOUND")
		}
	}
	p, exists := s.providers[m.ProviderID]
	s.mu.Unlock()
	if exists && mountID == "" {
		root, rootType, err := directoryRootConfig(p, m.RootID)
		if err != nil {
			return nil, err
		}
		m.RootID = root
		m.RootType = rootType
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
	root := directoryNode{ID: m.RootID, Name: m.Name, Type: rootType, Kind: p.Root.Kind}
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
		if root.ID != p.Root.DefaultID {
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
			if resolved.ID != root.ID || resolved.Kind != "directory" {
				cancel()
				return nil, fmt.Errorf("BAD_REQUEST")
			}
			root = resolved
			root.Name = m.Name
			session.nodes[root.ID] = root
		}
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
	for _, one := range next {
		if one.ID == m.ID {
			found = true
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
	return map[string]any{"id": m.ID, "providerId": m.ProviderID, "rootId": m.RootID, "name": m.Name, "rootKind": p.Root.Kind, "connected": true}, nil
}
