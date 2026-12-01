package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

// 目录插件采用共享契约；认证、网络、挂载授权均由宿主管理。

func newDirectoryPlugins() *directoryPluginService {
	s := &directoryPluginService{connecting: map[*directorySession]bool{}, providers: map[string]directoryProvider{}, sessions: map[string]*directorySession{}, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("REDIRECT_DENIED") }}}
	dir, _ := appPathUserData()
	file := ""
	if dir != "" {
		file = filepath.Join(dir, "credentials", "kdocs.bin")
	}
	s.kdocs = newKdocsPlugin(file, s.client)
	if raw, err := frontendFS.ReadFile("frontend/src/shared/directory-providers.json"); err == nil {
		s.loadCatalog(raw)
	}
	return s
}

// 契约版本不匹配时整份清单拒绝加载，而不是只跳过个别条目。
func (s *directoryPluginService) loadCatalog(raw []byte) {
	var catalog struct {
		APIVersion int                 `json:"apiVersion"`
		Providers  []directoryProvider `json:"providers"`
	}
	if json.Unmarshal(raw, &catalog) != nil || catalog.APIVersion != 1 {
		return
	}
	for _, p := range catalog.Providers {
		if p.Transport == "kdocs-skill" {
			if p.ID == "kdocs-skill" && p.Root.Kind == "directory" && p.List.Operation == "list" && p.Details.Operation == "details" && p.DocumentLink != nil && p.DocumentLink.Operation == "open" && (p.Library == nil || p.Library.Operation == "library") && len(p.DocumentHosts) > 0 {
				s.providers[p.ID] = p
				s.providerOrder = append(s.providerOrder, p.ID)
			}
			continue
		}
		origin, err := url.Parse(p.APIOrigin)
		if err != nil || origin.Scheme != "https" || origin.User != nil || origin.Host == "" || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || !directoryID.MatchString(p.ID) || len(p.DocumentHosts) == 0 || p.Success.Field == "" || p.Root.Kind != "directory" {
			continue
		}
		valid := true
		operations := []directoryOperation{p.List}
		if p.Details.Method != "" {
			operations = append(operations, p.Details)
		} else if p.DocumentLink == nil {
			valid = false
		}
		if p.Initialize != nil {
			operations = append(operations, *p.Initialize)
		}
		for _, op := range operations {
			if (op.Method != "GET" && op.Method != "POST") || (strings.HasPrefix(op.Path, "//") || strings.Contains(op.Path, "/../") || !directoryPath.MatchString(op.Path)) || op.Entries == "" || len(op.Fields) == 0 {
				valid = false
			}
		}
		if p.DocumentLink != nil {
			op := p.DocumentLink
			if (op.Method != "GET" && op.Method != "POST") || strings.HasPrefix(op.Path, "//") || strings.Contains(op.Path, "/../") || !directoryPath.MatchString(op.Path) || op.URL == "" {
				valid = false
			}
		}
		if p.Authentication != nil && (p.Authentication.Type != "query" || p.Authentication.Parameter != "access_token") {
			valid = false
		}
		if p.List.Pagination != nil && p.List.Pagination.Type != "offset-filter" {
			valid = false
		}
		if valid {
			s.providers[p.ID] = p
			s.providerOrder = append(s.providerOrder, p.ID)
		}
	}
}
func (s *directoryPluginService) activate(root string) {
	s.kdocs.clear()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range s.sessions {
		session.cancel()
	}
	for session := range s.connecting {
		session.cancel()
	}
	s.connecting = map[*directorySession]bool{}
	s.sessions = map[string]*directorySession{}
	s.root = root
	s.seq++
}
func (s *directoryPluginService) savedLocked() []directoryMount {
	out := []directoryMount{}
	all, _ := loadState()["directoryMounts"].(map[string]any)
	list, _ := all[pathKey(s.root)].([]any)
	for _, raw := range list {
		if len(out) >= 32 {
			break
		}
		data, _ := json.Marshal(raw)
		var m directoryMount
		if json.Unmarshal(data, &m) == nil && directoryID.MatchString(m.ID) && directoryRemoteID(m.RootID) && directoryText(m.Name, 256) != "" {
			if _, ok := s.providers[m.ProviderID]; ok {
				out = append(out, m)
			}
		}
	}
	return out
}
func (s *directoryPluginService) persistLocked(next []directoryMount) {
	all, _ := loadState()["directoryMounts"].(map[string]any)
	if all == nil {
		all = map[string]any{}
	}
	values := []any{}
	for _, m := range next {
		data, _ := json.Marshal(m)
		var value any
		json.Unmarshal(data, &value)
		values = append(values, value)
	}
	all[pathKey(s.root)] = values
	patchInternal(map[string]any{"directoryMounts": all})
}
func (s *directoryPluginService) mounts() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []map[string]any{}
	for _, m := range s.savedLocked() {
		_, connected := s.sessions[m.ID]
		out = append(out, map[string]any{"id": m.ID, "providerId": m.ProviderID, "rootId": m.RootID, "scopeId": m.ScopeID, "name": m.Name, "rootKind": s.providers[m.ProviderID].Root.Kind, "connected": connected})
	}
	return out
}
func (s *directoryPluginService) request(session *directorySession, op directoryOperation, node directoryNode, cursor string) (output map[string]any, failure error) {
	defer func() {
		if failure != nil && failure.Error() == "AUTH_REQUIRED" {
			s.mu.Lock()
			if s.sessions[session.mount.ID] == session {
				session.cancel()
				delete(s.sessions, session.mount.ID)
			}
			s.mu.Unlock()
		}
	}()
	s.mu.Lock()
	if session.seq != s.seq || session.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("SUPERSEDED")
	}
	if session.pending >= 4 {
		s.mu.Unlock()
		return nil, fmt.Errorf("BUSY")
	}
	session.pending++
	s.mu.Unlock()
	defer func() { s.mu.Lock(); session.pending--; s.mu.Unlock() }()
	if session.provider.Transport == "kdocs-skill" {
		return s.kdocs.invoke(session.ctx, op.Operation, node, cursor, session.kdocsIdentity)
	}
	space := node.ScopeID
	if space == "" {
		space = session.scopeID
	}
	docID, docType := node.DocumentID, node.DocumentType
	if docID == "" {
		docID = node.ID
	}
	if docType == "" {
		docType = node.Type
	}
	parentID := node.ID
	if session.provider.Root.OmitDefaultID && node.ID == session.provider.Root.DefaultID {
		parentID = ""
	}
	offset, filter := "", ""
	if session.provider.List.Pagination != nil && cursor != "" {
		var page struct {
			Offset int64  `json:"offset"`
			Filter string `json:"filter"`
		}
		if json.Unmarshal([]byte(cursor), &page) != nil {
			return nil, fmt.Errorf("BAD_REQUEST")
		}
		offset = fmt.Sprint(page.Offset)
		filter = page.Filter
	}
	vars := map[string]string{"parentId": parentID, "offset": offset, "filter": filter, "nodeId": node.ID, "nodeType": node.Type, "cursor": cursor, "scopeId": space, "documentId": docID, "documentType": docType}
	path := op.Path
	for key, value := range vars {
		path = strings.ReplaceAll(path, "$"+key, url.PathEscape(value))
	}
	target, _ := url.Parse(session.provider.APIOrigin + path)
	query := target.Query()
	for key, value := range op.Query {
		v := directorySubstitute(value, vars)
		if v != "" {
			query.Set(key, fmt.Sprint(v))
		}
	}

	var body io.Reader
	if op.Body != nil {
		data, _ := json.Marshal(directorySubstitute(op.Body, vars))
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(session.ctx, 15*time.Second)
	defer cancel()
	token := session.token
	var err error
	if session.provider.Authentication != nil {
		query.Set(session.provider.Authentication.Parameter, token)
	}
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, op.Method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	if session.provider.Authentication == nil {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		if session.ctx.Err() != nil {
			return nil, fmt.Errorf("SUPERSEDED")
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("TIMEOUT")
		}
		return nil, fmt.Errorf("NETWORK")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401:
		return nil, fmt.Errorf("AUTH_REQUIRED")
	case 403:
		return nil, fmt.Errorf("FORBIDDEN")
	case 404:
		return nil, fmt.Errorf("NOT_FOUND")
	case 429:
		return nil, fmt.Errorf("RATE_LIMITED")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("NETWORK")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024+1))
	if err != nil {
		return nil, fmt.Errorf("NETWORK")
	}
	if len(data) > 2*1024*1024 {
		return nil, fmt.Errorf("RESPONSE_TOO_LARGE")
	}
	var result map[string]any
	if json.Unmarshal(data, &result) != nil {
		return nil, fmt.Errorf("BAD_RESPONSE")
	}
	code := directoryGet(result, session.provider.Success.Field)
	for _, auth := range session.provider.AuthCodes {
		if reflect.DeepEqual(code, float64(auth)) {
			return nil, fmt.Errorf("AUTH_REQUIRED")
		}
	}
	if mapped := session.provider.ErrorCodes[fmt.Sprint(code)]; mapped != "" {
		return nil, fmt.Errorf("%s", mapped)
	}
	if !reflect.DeepEqual(code, session.provider.Success.Value) {
		return nil, fmt.Errorf("PROVIDER_ERROR")
	}

	if session.ctx.Err() != nil {
		return nil, fmt.Errorf("SUPERSEDED")
	}
	return result, nil
}
func (s *directoryPluginService) getNode(mountID, nodeID string) (*directorySession, directoryNode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[mountID]
	if session == nil {
		return nil, directoryNode{}, fmt.Errorf("AUTH_REQUIRED")
	}
	node, ok := session.nodes[nodeID]
	if !ok {
		return nil, node, fmt.Errorf("OUTSIDE_MOUNT")
	}
	return session, node, nil
}
func (s *directoryPluginService) page(session *directorySession, nodeID, cursor string, refresh bool) (directoryPage, error) {
	s.mu.Lock()
	if session.seq != s.seq || session.ctx.Err() != nil {
		s.mu.Unlock()
		return directoryPage{}, fmt.Errorf("SUPERSEDED")
	}
	node, ok := session.nodes[nodeID]
	if refresh && cursor == "" && ok && node.Kind == "directory" {
		if session.pageVersions == nil {
			session.pageVersions = map[string]uint64{}
		}
		session.pageVersions[nodeID]++
		for key, cached := range session.cache {
			if cached.page.Directory.ID == nodeID {
				delete(session.cache, key)
			}
		}
		delete(session.cursors, nodeID)
	}
	version := session.pageVersions[nodeID]
	cached, hit := session.cache[directoryCacheKey(nodeID, cursor)]
	allowedCursor := cursor == "" || session.cursors[nodeID][cursor]
	s.mu.Unlock()
	empty := directoryPage{}
	if !ok || !allowedCursor {
		return empty, fmt.Errorf("OUTSIDE_MOUNT")
	}
	if node.Kind != "directory" || (cursor != "" && directoryText(cursor, 2048) == "") {
		return empty, fmt.Errorf("BAD_REQUEST")
	}
	if !refresh && hit && time.Now().Before(cached.until) {
		return cached.page, nil
	}
	result, err := s.request(session, session.provider.List, node, cursor)
	if err != nil {
		return empty, err
	}
	raw, ok := directoryGet(result, session.provider.List.Entries).([]any)
	if !ok || len(raw) > 200 {
		return empty, fmt.Errorf("BAD_RESPONSE")
	}
	entries := []directoryNode{}
	for _, value := range raw {
		n, err := directoryNormalize(value, session.provider, session.provider.List.Fields)
		if err != nil {
			return empty, err
		}
		entries = append(entries, n)
	}
	next := ""
	if spec := session.provider.List.Pagination; spec != nil {
		offset, ok := directoryGet(result, spec.Offset).(float64)
		filter := directoryText(directoryGet(result, spec.Filter), 32)
		if !ok || offset < -1 || offset > 9007199254740991 || offset != float64(int64(offset)) || (offset != -1 && filter != "folder" && filter != "file") {
			return empty, fmt.Errorf("BAD_RESPONSE")
		}
		if offset != -1 {
			encoded, _ := json.Marshal(struct {
				Offset int64  `json:"offset"`
				Filter string `json:"filter"`
			}{int64(offset), filter})
			next = string(encoded)
		}
	} else {
		more, _ := directoryGet(result, session.provider.List.HasMore).(bool)
		if more {
			next = directoryText(directoryGet(result, session.provider.List.Cursor), 2048)
			if next == "" {
				return empty, fmt.Errorf("BAD_RESPONSE")
			}
		}
	}
	if next != "" && next == cursor {
		return empty, fmt.Errorf("BAD_RESPONSE")
	}
	page := directoryPage{Directory: node, Entries: entries, NextCursor: next}
	s.mu.Lock()
	defer s.mu.Unlock()
	if session.seq != s.seq || session.ctx.Err() != nil || version != session.pageVersions[nodeID] {
		return empty, fmt.Errorf("SUPERSEDED")
	}
	if len(session.nodes)+len(entries) > 10000 {
		return empty, fmt.Errorf("LIMIT")
	}
	for _, n := range entries {
		session.nodes[n.ID] = n
	}
	if next != "" {
		if session.cursors[nodeID] == nil {
			session.cursors[nodeID] = map[string]bool{}
		}
		session.cursors[nodeID][next] = true
	}
	cacheKey := directoryCacheKey(nodeID, cursor)
	_, replacing := session.cache[cacheKey]
	if !replacing && len(session.cache) >= 128 {
		for key := range session.cache {
			delete(session.cache, key)
			break
		}
	}
	session.cache[cacheKey] = directoryCache{page, time.Now().Add(directoryCacheTTL)}
	return page, nil
}
