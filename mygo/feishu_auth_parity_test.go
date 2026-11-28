package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type fsAuthCall struct {
	url    string
	form   url.Values
	header http.Header
}

// fsAuthHarness 按队列依次返回 testdata/feishu-auth.json 里的回复，并记录发给认证端点的请求。
type fsAuthHarness struct {
	auth    *feishuAuth
	fixture map[string]json.RawMessage
	queue   []string
	calls   []fsAuthCall
	clock   time.Time
}

func fsNewAuth(t *testing.T) *fsAuthHarness {
	t.Helper()
	raw, err := os.ReadFile("testdata/feishu-auth.json")
	if err != nil {
		t.Fatal(err)
	}
	h := &fsAuthHarness{fixture: map[string]json.RawMessage{}, clock: time.Unix(100, 0)}
	if err := json.Unmarshal(raw, &h.fixture); err != nil {
		t.Fatal(err)
	}
	h.auth = newFeishuAuth(&http.Client{Transport: directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		form, _ := url.ParseQuery(string(body))
		h.calls = append(h.calls, fsAuthCall{req.URL.String(), form, req.Header})
		if len(h.queue) == 0 {
			t.Errorf("unexpected request to %s", req.URL)
			return nil, fmt.Errorf("unexpected request")
		}
		reply := h.queue[0]
		h.queue = h.queue[1:]
		return dpResponse(200, reply), nil
	})})
	h.auth.now = func() time.Time { return h.clock }
	return h
}

func (h *fsAuthHarness) enqueue(keys ...string) {
	for _, key := range keys {
		h.queue = append(h.queue, string(h.fixture[key]))
	}
}

func (h *fsAuthHarness) advance(seconds int) {
	h.clock = h.clock.Add(time.Duration(seconds) * time.Second)
}

func fsCode(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestFeishuAuthFlowParity(t *testing.T) {
	h := fsNewAuth(t)
	auth := h.auth
	h.enqueue("registration", "registered", "device", "pending", "slow", "token")
	started, err := auth.start(map[string]any{"mode": "personal", "attemptId": "attempt"})
	if err != nil {
		t.Fatal(err)
	}
	view := started.(map[string]any)
	if view["phase"] != "registration" {
		t.Fatalf("a personal app must be registered first: %v", view)
	}
	if !strings.HasPrefix(view["url"].(string), "https://open.feishu.cn/page/cli?") {
		t.Fatalf("registration link must point at Feishu only: %v", view["url"])
	}
	value, err := auth.poll("attempt")
	if err != nil || value.(map[string]any)["phase"] != "registration" || len(h.calls) != 1 {
		t.Fatalf("host must enforce the poll interval: %v %v calls=%d", value, err, len(h.calls))
	}
	h.advance(1)
	value, err = auth.poll("attempt")
	if err != nil || value.(map[string]any)["phase"] != "authorization" {
		t.Fatalf("device authorization after app creation: %v %v", value, err)
	}
	if h.calls[2].form.Get("scope") == "" || h.calls[2].form.Get("scope") != auth.config.Scopes {
		t.Fatalf("scope: %q", h.calls[2].form.Get("scope"))
	}
	if !strings.HasPrefix(h.calls[2].header.Get("Authorization"), "Basic ") {
		t.Fatal("application secret must only be sent to the auth endpoint as Basic credentials")
	}
	h.advance(1)
	value, err = auth.poll("attempt")
	if err != nil || value.(map[string]any)["phase"] != "authorization" {
		t.Fatalf("waiting for confirmation: %v %v", value, err)
	}
	h.advance(1)
	value, err = auth.poll("attempt")
	if err != nil || value.(map[string]any)["interval"] != 6 {
		t.Fatalf("slow_down must add 5 seconds: %v %v", value, err)
	}
	h.advance(6)
	value, err = auth.poll("attempt")
	if err != nil || value.(map[string]any)["phase"] != "ready" {
		t.Fatalf("ready: %v %v", value, err)
	}
	encoded, _ := json.Marshal(value)
	if regexp.MustCompile("access-fixture|refresh-fixture|local-app-secret|login-device").Match(encoded) {
		t.Fatalf("credential in renderer response: %s", encoded)
	}
	credential, err := auth.take("attempt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = auth.take("attempt"); fsCode(err) != "AUTH_REQUIRED" {
		t.Fatalf("authorization can be handed to one mount only: %v", err)
	}
	if token, err := auth.token(credential, context.Background()); err != nil || token != "access-fixture" {
		t.Fatalf("host-side bearer token: %q %v", token, err)
	}

	h.advance(100)
	h.enqueue("refreshed")
	before := len(h.calls)
	var wg sync.WaitGroup
	tokens := make([]string, 2)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tokens[i], _ = auth.token(credential, context.Background())
		}()
	}
	wg.Wait()
	if tokens[0] != "access-refreshed" || tokens[1] != "access-refreshed" || len(h.calls) != before+1 {
		t.Fatalf("concurrent reads must share one refresh: %v calls=%d", tokens, len(h.calls)-before)
	}
	refresh := h.calls[len(h.calls)-1].form
	if refresh.Get("grant_type") != "refresh_token" || refresh.Get("refresh_token") != "refresh-fixture" {
		t.Fatalf("refresh must use the current refresh token: %v", refresh)
	}
	before = len(h.calls)
	if _, err = auth.token(credential, context.Background()); err != nil || len(h.calls) != before {
		t.Fatalf("a valid token must not be refreshed again: %v", err)
	}

	h.advance(7200)
	h.enqueue("denied")
	if _, err = auth.token(credential, context.Background()); fsCode(err) != "AUTH_REQUIRED" {
		t.Fatalf("revoked refresh must require re-authorization: %v", err)
	}
	revoked := len(h.calls)
	if _, err = auth.token(credential, context.Background()); fsCode(err) != "AUTH_REQUIRED" || len(h.calls) != revoked {
		t.Fatalf("a dead credential must not be exchanged again: %v calls=%d", err, len(h.calls)-revoked)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = auth.token(credential, cancelled); fsCode(err) != "SUPERSEDED" {
		t.Fatalf("disconnected credential: %v", err)
	}
}

func TestFeishuAuthTerminalStatesParity(t *testing.T) {
	application := map[string]any{"mode": "application", "appId": "cli_fixture", "appSecret": "own-secret"}
	attempt := func(id string) map[string]any {
		input := map[string]any{"attemptId": id}
		for k, v := range application {
			input[k] = v
		}
		return input
	}
	t.Run("denied", func(t *testing.T) {
		h := fsNewAuth(t)
		h.enqueue("device", "denied")
		if _, err := h.auth.start(attempt("denied")); err != nil {
			t.Fatal(err)
		}
		h.advance(1)
		_, err := h.auth.poll("denied")
		if fsCode(err) != "AUTH_DENIED" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("expired", func(t *testing.T) {
		h := fsNewAuth(t)
		h.enqueue("device")
		if _, err := h.auth.start(attempt("expired")); err != nil {
			t.Fatal(err)
		}
		h.advance(241)
		if _, err := h.auth.poll("expired"); fsCode(err) != "AUTH_EXPIRED" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("DPoP is not a bearer token", func(t *testing.T) {
		h := fsNewAuth(t)
		var token map[string]any
		if err := json.Unmarshal(h.fixture["token"], &token); err != nil {
			t.Fatal(err)
		}
		token["token_type"] = "DPoP"
		encoded, _ := json.Marshal(token)
		h.enqueue("device")
		h.queue = append(h.queue, string(encoded))
		if _, err := h.auth.start(attempt("dpop")); err != nil {
			t.Fatal(err)
		}
		h.advance(1)
		if _, err := h.auth.poll("dpop"); fsCode(err) != "AUTH_UNSUPPORTED" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("project switch clears pending", func(t *testing.T) {
		h := fsNewAuth(t)
		h.enqueue("device")
		if _, err := h.auth.start(attempt("cancel")); err != nil {
			t.Fatal(err)
		}
		h.auth.clear()
		if _, err := h.auth.poll("cancel"); fsCode(err) != "AUTH_REQUIRED" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("untrusted verification URLs", func(t *testing.T) {
		for _, raw := range []string{"https://evil.test/auth", "https://accounts.feishu.cn.evil.test", "https://x@accounts.feishu.cn", "http://accounts.feishu.cn"} {
			if _, err := feishuVerification(raw); fsCode(err) != "UNSAFE_URL" {
				t.Fatalf("%s: %v", raw, err)
			}
		}
	})
	t.Run("closing the form aborts begin", func(t *testing.T) {
		reached := make(chan struct{}, 1)
		aborted := make(chan struct{})
		auth := newFeishuAuth(&http.Client{Transport: directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
			reached <- struct{}{}
			<-req.Context().Done()
			close(aborted)
			return nil, req.Context().Err()
		})})
		result := make(chan error, 1)
		go func() {
			_, err := auth.start(map[string]any{"mode": "personal", "attemptId": "blocked"})
			result <- err
		}()
		waitWorkspace(t, reached)
		auth.cancelFlow("blocked")
		if err := waitWorkspace(t, result); fsCode(err) != "SUPERSEDED" {
			t.Fatalf("%v", err)
		}
		waitWorkspace(t, aborted)
	})
}

// 对应页面流程：个人应用注册与设备授权各打开一次官方页面，连接后的目录请求由宿主填入令牌。
func TestDirectoryBrowserAuthorizationFlow(t *testing.T) {
	isolateState(t)
	if result := (&App{}).DirectoryCall("authStart", map[string]any{"mode": "personal", "attemptId": "early"}); result["error"] != "NO_WORKSPACE" {
		t.Fatalf("authorization without a project: %v", result)
	}
	h := fsNewAuth(t)
	fixtures := dpFixtures(t)
	service := newDirectoryPlugins()
	service.auth = h.auth
	app := &App{directoryPlugins: service}
	service.activate("/auth-project")
	var listed int
	service.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "open.feishu.cn" || req.Header.Get("Authorization") != "Bearer access-fixture" {
			t.Errorf("the host must fill in the authorization token: %s %q", req.URL, req.Header.Get("Authorization"))
		}
		listed++
		if strings.HasSuffix(req.URL.Path, "batch_query") {
			return dpResponse(200, string(fixtures["details"])), nil
		}
		return dpResponse(200, string(fixtures["firstPage"])), nil
	})

	h.enqueue("registration", "registered", "device", "token")
	value, code := dpCall(app, "authStart", map[string]any{"mode": "personal", "attemptId": "form"})
	dpExpectCode(t, "authStart", code, "")
	if !strings.HasPrefix(value.(map[string]any)["url"].(string), "https://open.feishu.cn/page/cli?") {
		t.Fatalf("first browser page: %v", value)
	}
	h.advance(1)
	value, code = dpCall(app, "authPoll", map[string]any{"authId": "form"})
	dpExpectCode(t, "authPoll registered", code, "")
	if view := value.(map[string]any); view["phase"] != "authorization" || !strings.HasPrefix(view["url"].(string), "https://accounts.feishu.cn/") {
		t.Fatalf("second browser page: %v", view)
	}
	h.advance(1)
	value, code = dpCall(app, "authPoll", map[string]any{"authId": "form"})
	dpExpectCode(t, "authPoll ready", code, "")
	if value.(map[string]any)["phase"] != "ready" {
		t.Fatalf("%v", value)
	}
	value, code = dpCall(app, "connect", map[string]any{"providerId": "feishu-drive", "rootId": "https://tenant.feishu.cn/drive/folder/root", "name": "浏览器授权目录", "authId": "form"})
	dpExpectCode(t, "connect", code, "")
	id := value.(map[string]any)["id"].(string)
	value, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root"})
	dpExpectCode(t, "list", code, "")
	if len(value.(directoryPage).Entries) != 2 {
		t.Fatalf("%v", value)
	}
	if _, code = dpCall(app, "open", map[string]any{"mountId": id, "nodeId": "docA"}); code != "" {
		t.Fatalf("open: %s", code)
	}
	if listed == 0 {
		t.Fatal("directory transport was not exercised")
	}
	persisted, _ := json.Marshal(loadState())
	if regexp.MustCompile("access-fixture|refresh-fixture|local-app-secret").Match(persisted) {
		t.Fatalf("authorization credentials persisted in settings: %s", persisted)
	}
	_, code = dpCall(app, "connect", map[string]any{"providerId": "feishu-drive", "rootId": "root", "name": "重复领取", "authId": "form"})
	dpExpectCode(t, "authorization is single use", code, "AUTH_REQUIRED")

	h.enqueue("device")
	_, code = dpCall(app, "authStart", map[string]any{"mode": "application", "attemptId": "closing", "appId": "cli_fixture", "appSecret": "own-secret"})
	dpExpectCode(t, "application authStart", code, "")
	_, code = dpCall(app, "cancel", map[string]any{"attemptId": "closing"})
	dpExpectCode(t, "cancel", code, "")
	_, code = dpCall(app, "authPoll", map[string]any{"authId": "closing"})
	dpExpectCode(t, "closing the form cancels the pending authorization", code, "AUTH_REQUIRED")
}
