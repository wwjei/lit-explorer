package main

// 云目录宿主：目前只有金山云文档（Skill 协议）。目录浏览由渲染层的统一多列导航驱动。
import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

type directoryOperation struct {
	Operation string            `json:"operation"`
	URL       string            `json:"url"`
	Name      string            `json:"name"`
	Entries   string            `json:"entries"`
	HasMore   string            `json:"hasMore"`
	Cursor    string            `json:"cursor"`
	Fields    map[string]string `json:"fields"`
}
type directoryProvider struct {
	Transport    string              `json:"transport"`
	DocumentLink *directoryOperation `json:"documentLink"`
	InputHint    string              `json:"inputHint"`
	Library      *directoryOperation `json:"library"`
	Root         struct {
		Kind        string `json:"kind"`
		DefaultID   string `json:"defaultId"`
		DefaultType string `json:"defaultType"`
	} `json:"root"`
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Version       string             `json:"version"`
	DocumentHosts []string           `json:"documentHosts"`
	DirectoryType string             `json:"directoryType"`
	List          directoryOperation `json:"list"`
	Details       directoryOperation `json:"details"`
}
type directoryMount struct {
	RootType   string `json:"rootType,omitempty"`
	ID         string `json:"id"`
	ProviderID string `json:"providerId"`
	RootID     string `json:"rootId"`
	ScopeID    string `json:"scopeId,omitempty"`
	Name       string `json:"name"`
}
type directoryNode struct {
	HasChildren  *bool  `json:"hasChildren,omitempty"`
	DocumentID   string `json:"documentId,omitempty"`
	DocumentType string `json:"documentType,omitempty"`
	ScopeID      string `json:"scopeId,omitempty"`
	LinkID       string `json:"linkId,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	Kind         string `json:"kind"`
	URL          string `json:"url,omitempty"`
	ModifiedAt   string `json:"modifiedAt,omitempty"`
}
type directoryPage struct {
	Directory  directoryNode   `json:"directory"`
	Entries    []directoryNode `json:"entries"`
	NextCursor string          `json:"nextCursor"`
}

const directoryCacheTTL = 48 * time.Hour

func directoryCacheKey(nodeID, cursor string) string {
	key, _ := json.Marshal([2]string{nodeID, cursor})
	return string(key)
}

type directoryCache struct {
	page  directoryPage
	until time.Time
}
type directorySession struct {
	kdocsIdentity string
	attemptID     string
	cursors       map[string]map[string]bool
	mount         directoryMount
	provider      directoryProvider
	seq           int
	ctx           context.Context
	cancel        context.CancelFunc
	nodes         map[string]directoryNode
	pageVersions  map[string]uint64
	cache         map[string]directoryCache
}
type directoryPluginService struct {
	kdocs         *kdocsPlugin
	providerOrder []string
	connecting    map[*directorySession]bool
	mu            sync.Mutex
	root          string
	seq           int
	providers     map[string]directoryProvider
	sessions      map[string]*directorySession
	client        *http.Client
}

var directoryID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func directoryText(v any, max int) string {
	s, ok := v.(string)
	if !ok || utf8.RuneCountInString(s) > max {
		return ""
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return ""
		}
	}
	return s
}
func directoryRemoteID(value string) bool {
	for _, r := range value {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return directoryText(value, 256) != "" && value != "." && value != ".." && !strings.ContainsAny(value, "/\\ \t\r\n?#")
}
func directoryGet(v any, path string) any {
	for _, key := range strings.Split(path, ".") {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[key]
	}
	return v
}
func directoryURL(raw string, p directoryProvider) (string, error) {
	if directoryText(raw, 4096) == "" {
		return "", fmt.Errorf("UNSAFE_URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return "", fmt.Errorf("UNSAFE_URL")
	}
	host := strings.ToLower(u.Hostname())
	for _, allowed := range p.DocumentHosts {
		if host == allowed || strings.HasSuffix(host, "."+allowed) {
			return u.String(), nil
		}
	}
	return "", fmt.Errorf("UNSAFE_URL")
}
func directoryNormalize(raw any, p directoryProvider, fields map[string]string) (directoryNode, error) {
	value := func(k string, max int) string {
		field := fields[k]
		if strings.HasPrefix(field, "=") {
			return strings.TrimPrefix(field, "=")
		}
		if number, ok := directoryGet(raw, field).(float64); ok && k == "modifiedAt" {
			return fmt.Sprintf("%.0f", number)
		}
		return directoryText(directoryGet(raw, field), max)
	}
	n := directoryNode{DocumentID: value("documentId", 256), DocumentType: value("documentType", 256), ScopeID: value("scopeId", 256), LinkID: value("linkId", 256), ID: value("id", 256), Name: value("name", 256), Type: value("type", 256), URL: value("url", 4096), ModifiedAt: value("modifiedAt", 256), Kind: "document"}
	if !directoryRemoteID(n.ID) || n.Name == "" || !directoryRemoteID(n.Type) || (n.LinkID != "" && !directoryRemoteID(n.LinkID)) {
		return n, fmt.Errorf("BAD_RESPONSE")
	}
	if field, ok := fields["hasChildren"]; ok {
		if value, ok := directoryGet(raw, field).(bool); ok {
			n.HasChildren = &value
		}
	}
	if n.Type == p.DirectoryType && (n.HasChildren == nil || *n.HasChildren) {
		n.Kind = "directory"
	}
	if n.URL != "" {
		var err error
		n.URL, err = directoryURL(n.URL, p)
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
func newDirectoryPlugins() *directoryPluginService {
	s := &directoryPluginService{connecting: map[*directorySession]bool{}, providers: map[string]directoryProvider{}, sessions: map[string]*directorySession{}, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("REDIRECT_DENIED") }}}
	dir, _ := appPathUserData()
	file := ""
	if dir != "" {
		file = filepath.Join(dir, "credentials", "kdocs.bin")
	}
	s.kdocs = newKdocsPlugin(file, s.client)
	raw, err := frontendFS.ReadFile("frontend/src/shared/directory-providers.json")
	if err != nil {
		return s
	}
	var catalog struct {
		APIVersion int                 `json:"apiVersion"`
		Providers  []directoryProvider `json:"providers"`
	}
	if json.Unmarshal(raw, &catalog) != nil || catalog.APIVersion != 1 {
		return s
	}
	for _, p := range catalog.Providers {
		if p.Transport != "kdocs-skill" || p.ID != "kdocs-skill" || p.Root.Kind != "directory" || p.List.Operation != "list" || p.Details.Operation != "details" || p.DocumentLink == nil || p.DocumentLink.Operation != "open" || (p.Library != nil && p.Library.Operation != "library") || len(p.DocumentHosts) == 0 {
			continue
		}
		s.providers[p.ID] = p
		s.providerOrder = append(s.providerOrder, p.ID)
	}
	return s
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
func (s *directoryPluginService) request(session *directorySession, op directoryOperation, node directoryNode, cursor string) (map[string]any, error) {
	s.mu.Lock()
	stale := session.seq != s.seq || session.ctx.Err() != nil
	s.mu.Unlock()
	if stale {
		return nil, fmt.Errorf("SUPERSEDED")
	}
	body, err := s.kdocs.invoke(session.ctx, op.Operation, node, cursor, session.kdocsIdentity)
	if err != nil && err.Error() == "AUTH_REQUIRED" {
		s.mu.Lock()
		if s.sessions[session.mount.ID] == session {
			session.cancel()
			delete(s.sessions, session.mount.ID)
		}
		s.mu.Unlock()
	}
	return body, err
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
	more, _ := directoryGet(result, session.provider.List.HasMore).(bool)
	if more {
		next = directoryText(directoryGet(result, session.provider.List.Cursor), 2048)
		if next == "" {
			return empty, fmt.Errorf("BAD_RESPONSE")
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
		if len(segments) >= 3 && segments[0] == "ent" {
			drive, folder := segments[2], "0"
			if len(segments) >= 4 {
				folder = segments[3]
			}
			if !directoryRemoteID(drive) || !directoryRemoteID(folder) {
				return kdocsRootRef{}, fmt.Errorf("BAD_REQUEST")
			}
			return kdocsRootRef{FileID: folder, ScopeID: drive}, nil
		}
		// https://www.kdocs.cn/l/<link_id>：分享链接，交给 get_file_info 解析实体。
		if len(segments) >= 2 && segments[0] == "l" {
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
			}
		}
		if m.ID == "" {
			s.mu.Unlock()
			return nil, fmt.Errorf("NOT_FOUND")
		}
	}
	p, exists := s.providers[m.ProviderID]
	s.mu.Unlock()
	if !exists {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	rootLink := ""
	if mountID == "" {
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
	}
	if !directoryRemoteID(m.RootID) {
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
	session := &directorySession{attemptID: directoryText(input["attemptId"], 128), cursors: map[string]map[string]bool{}, mount: m, provider: p, seq: seq, ctx: ctx, cancel: cancel, nodes: map[string]directoryNode{root.ID: root}, cache: map[string]directoryCache{}}
	s.mu.Lock()
	s.connecting[session] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.connecting, session); s.mu.Unlock() }()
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
	if _, err := s.page(session, root.ID, "", false); err != nil {
		cancel()
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if seq != s.seq {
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
	return map[string]any{"id": m.ID, "providerId": m.ProviderID, "rootId": m.RootID, "scopeId": m.ScopeID, "name": m.Name, "rootKind": p.Root.Kind, "connected": true}, nil
}
func (s *directoryPluginService) details(mountID, nodeID string) (directoryNode, error) {
	session, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return node, err
	}
	if node.ID == session.provider.Root.DefaultID || node.ID == "0" {
		return node, nil
	}
	body, err := s.request(session, session.provider.Details, node, "")
	if err != nil {
		return node, err
	}
	items, ok := directoryGet(body, session.provider.Details.Entries).([]any)
	if !ok || len(items) != 1 {
		return node, fmt.Errorf("BAD_RESPONSE")
	}
	detail, err := directoryNormalize(items[0], session.provider, session.provider.Details.Fields)
	if err != nil {
		return node, err
	}
	if detail.ID != node.ID || detail.Kind != node.Kind {
		return node, fmt.Errorf("BAD_RESPONSE")
	}
	return detail, nil
}
func (s *directoryPluginService) open(mountID, nodeID string) (any, error) {
	session, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return nil, err
	}
	if node.Kind != "document" && node.DocumentID == "" {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	op := session.provider.DocumentLink
	if op == nil {
		return nil, fmt.Errorf("LINK_UNAVAILABLE")
	}
	body, err := s.request(session, *op, node, "")
	if err != nil {
		return nil, err
	}
	raw := directoryText(directoryGet(body, op.URL), 4096)
	if raw == "" {
		return nil, fmt.Errorf("LINK_UNAVAILABLE")
	}
	target, err := directoryURL(raw, session.provider)
	if err != nil {
		return nil, err
	}
	name := directoryText(directoryGet(body, op.Name), 256)
	if name == "" {
		name = node.Name
	}
	result := map[string]any{"name": name, "url": target}
	// 快捷方式的 Wiki 用实际文档的 link_id；解析失败时才用快捷方式自身的。
	if node.Type == "shortcut" {
		linkID := directoryText(directoryGet(body, "data.link_id"), 256)
		if linkID == "" {
			linkID = node.LinkID
		}
		if linkID != "" {
			if wiki, err := directoryURL("https://www.kdocs.cn/wiki/l/0l"+linkID, session.provider); err == nil {
				result["wikiUrl"] = wiki
			}
		}
	}
	return result, nil
}
func (s *directoryPluginService) pin(mountID, nodeID string) (any, error) {
	source, node, err := s.getNode(mountID, nodeID)
	if err != nil {
		return nil, err
	}
	if node.Kind != "directory" {
		return nil, fmt.Errorf("BAD_REQUEST")
	}
	s.mu.Lock()
	seq := s.seq
	if source.seq != seq || source.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("SUPERSEDED")
	}
	input := map[string]any{"providerId": source.provider.ID, "rootId": node.ID, "scopeId": node.ScopeID, "name": node.Name}
	for _, m := range s.savedLocked() {
		if m.ProviderID == source.provider.ID && m.RootID == node.ID {
			input["id"] = m.ID
		}
	}
	s.mu.Unlock()
	return s.connectWithSeq(input, &seq)
}
func (s *directoryPluginService) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := []directoryMount{}
	for _, m := range s.savedLocked() {
		if m.ID != id {
			next = append(next, m)
		}
	}
	s.persistLocked(next)
	if session := s.sessions[id]; session != nil {
		session.cancel()
	}
	delete(s.sessions, id)
}
func (a *App) directoryService() *directoryPluginService {
	a.directoryMu.Lock()
	defer a.directoryMu.Unlock()
	if a.directoryPlugins == nil {
		a.directoryPlugins = newDirectoryPlugins()
	}
	return a.directoryPlugins
}
func (a *App) DirectoryCall(method string, args map[string]any) map[string]any {
	s := a.directoryService()
	var value any
	var err error
	mountID, nodeID := directoryText(args["mountId"], 256), directoryText(args["nodeId"], 256)
	switch method {
	case "providers":
		list := []map[string]any{}
		for _, providerID := range s.providerOrder {
			p := s.providers[providerID]
			list = append(list, map[string]any{"id": p.ID, "name": p.Name, "version": p.Version, "rootKind": p.Root.Kind, "defaultRootId": p.Root.DefaultID, "kdocsAuth": true, "inputHint": p.InputHint, "apiVersion": 1})
		}
		value = list
	case "mounts":
		value = s.mounts()
	case "cancel":
		s.kdocs.cancel(directoryText(args["attemptId"], 128))
		s.mu.Lock()
		for session := range s.connecting {
			if session.attemptID == directoryText(args["attemptId"], 128) {
				session.cancel()
			}
		}
		s.mu.Unlock()
		value = true
	case "kdocsAuthStart":
		s.mu.Lock()
		hasRoot, seq := s.root != "", s.seq
		force, _ := args["forceLogin"].(bool)
		if force {
			for id, session := range s.sessions {
				if session.provider.Transport == "kdocs-skill" {
					session.cancel()
					delete(s.sessions, id)
				}
			}
		}
		s.mu.Unlock()
		if !hasRoot {
			err = fmt.Errorf("NO_WORKSPACE")
		} else {
			value, err = s.kdocs.start(args)
			s.mu.Lock()
			stale := seq != s.seq
			s.mu.Unlock()
			if stale {
				s.kdocs.cancel(directoryText(args["attemptId"], 128))
				err = fmt.Errorf("SUPERSEDED")
				value = nil
			}
		}
	case "kdocsAuthPoll":
		value, err = s.kdocs.poll(directoryText(args["authId"], 128))
	case "kdocsLogout":
		s.mu.Lock()
		for id, session := range s.sessions {
			if session.provider.Transport == "kdocs-skill" {
				session.cancel()
				delete(s.sessions, id)
			}
		}
		for session := range s.connecting {
			if session.provider.Transport == "kdocs-skill" {
				session.cancel()
			}
		}
		s.mu.Unlock()
		value, err = s.kdocs.logout()
	case "connect":
		value, err = s.connect(args)
	case "list":
		var session *directorySession
		session, _, err = s.getNode(mountID, nodeID)
		if err == nil {
			refresh, _ := args["refresh"].(bool)
			value, err = s.page(session, nodeID, directoryText(args["cursor"], 2048), refresh)
		}
	case "details":
		value, err = s.details(mountID, nodeID)
	case "open":
		value, err = s.open(mountID, nodeID)
	case "pin":
		value, err = s.pin(mountID, nodeID)
	case "remove":
		s.remove(mountID)
		value = true
	default:
		err = fmt.Errorf("BAD_REQUEST")
	}
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"value": value}
}
