package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

type directoryOperation struct {
	Operation  string `json:"operation"`
	URL        string `json:"url"`
	Name       string `json:"name"`
	Pagination *struct {
		Type   string `json:"type"`
		Offset string `json:"offset"`
		Filter string `json:"filter"`
	} `json:"pagination"`
	Node    string            `json:"node"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   map[string]any    `json:"query"`
	Body    any               `json:"body"`
	Entries string            `json:"entries"`
	Cursor  string            `json:"cursor"`
	HasMore string            `json:"hasMore"`
	Fields  map[string]string `json:"fields"`
}
type directoryProvider struct {
	Transport      string `json:"transport"`
	Authentication *struct {
		Type      string `json:"type"`
		Parameter string `json:"parameter"`
	} `json:"authentication"`
	ErrorCodes   map[string]string   `json:"errorCodes"`
	DocumentLink *directoryOperation `json:"documentLink"`
	InputHint    string              `json:"inputHint"`
	Library      *directoryOperation `json:"library"`
	Root         struct {
		Kind          string            `json:"kind"`
		DefaultID     string            `json:"defaultId"`
		OmitDefaultID bool              `json:"omitDefaultId"`
		DefaultType   string            `json:"defaultType"`
		URLTypes      map[string]string `json:"urlTypes"`
	} `json:"root"`
	Initialize *directoryOperation `json:"initialize"`
	Success    struct {
		Field string `json:"field"`
		Value any    `json:"value"`
	} `json:"success"`
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Version       string             `json:"version"`
	APIOrigin     string             `json:"apiOrigin"`
	DocumentHosts []string           `json:"documentHosts"`
	DirectoryType string             `json:"directoryType"`
	AuthCodes     []int              `json:"authCodes"`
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
	scopeID       string
	attemptID     string
	cursors       map[string]map[string]bool
	mount         directoryMount
	provider      directoryProvider
	token         string
	seq           int
	ctx           context.Context
	cancel        context.CancelFunc
	nodes         map[string]directoryNode
	pageVersions  map[string]uint64
	cache         map[string]directoryCache
	pending       int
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
var directoryPath = regexp.MustCompile(`^/[a-zA-Z0-9_/$:.-]+$`)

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
func directorySubstitute(v any, vars map[string]string) any {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "$") {
			return vars[strings.TrimPrefix(x, "$")]
		}
		return x
	case []any:
		out := []any{}
		for _, el := range x {
			out = append(out, directorySubstitute(el, vars))
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, el := range x {
			out[k] = directorySubstitute(el, vars)
		}
		return out
	default:
		return v
	}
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
