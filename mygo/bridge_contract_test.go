package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"testing"
)

// bridgeCalls 返回 bridge.js 里每个 call('App.X', ...) 的方法名与传给它的参数个数。
func bridgeCalls(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, m := range regexp.MustCompile(`call\('App\.(\w+)'`).FindAllStringSubmatchIndex(bridgeJS, -1) {
		name := bridgeJS[m[2]:m[3]]
		depth, args := 1, 0
		for _, r := range bridgeJS[m[1]:] {
			switch r {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				depth--
			case ',':
				if depth == 1 {
					args++
				}
			}
			if depth == 0 {
				break
			}
		}
		if _, dup := out[name]; dup {
			t.Errorf("bridge.js calls App.%s twice", name)
		}
		out[name] = args
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mygo.BindAs 会把 App 的全部导出方法暴露给页面，所以导出方法必须与 bridge.js 一一对应：
// 多一个就是意外暴露的原生能力，少一个就是界面会调到不存在的方法。
func TestBridgeCallsMatchExportedAppMethods(t *testing.T) {
	calls := bridgeCalls(t)
	typ := reflect.TypeOf(&App{})
	exported := map[string]int{}
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		exported[m.Name] = m.Type.NumIn() - 1
	}
	for _, name := range sortedKeys(calls) {
		got, ok := exported[name]
		if !ok {
			t.Errorf("bridge.js calls App.%s, which App does not export", name)
			continue
		}
		if got != calls[name] {
			t.Errorf("App.%s takes %d arguments, bridge.js passes %d", name, got, calls[name])
		}
	}
	for _, name := range sortedKeys(exported) {
		if _, ok := calls[name]; !ok {
			t.Errorf("App.%s is exported to the page but bridge.js never exposes it", name)
		}
	}
}

func TestBridgeEventsMatchNativeEvents(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	native := map[string]bool{}
	for _, m := range regexp.MustCompile(`mygo\.NewEvent\[.*?\]\("(pv:[a-z-]+)"\)`).FindAllStringSubmatch(string(src), -1) {
		native[m[1]] = true
	}
	bridge := map[string]bool{}
	for _, m := range regexp.MustCompile(`on\('(pv:[a-z-]+)'`).FindAllStringSubmatch(bridgeJS, -1) {
		bridge[m[1]] = true
	}
	if len(native) == 0 || len(bridge) == 0 {
		t.Fatalf("no events found: native=%d bridge=%d", len(native), len(bridge))
	}
	for name := range bridge {
		if !native[name] {
			t.Errorf("bridge.js listens to %s, which main.go never declares", name)
		}
	}
	for name := range native {
		if !bridge[name] {
			t.Errorf("main.go emits %s, which bridge.js never exposes", name)
		}
	}
}

// src/shared/bridge-contract.json 是 window.pv 的唯一契约：Electron 测试桩由它生成，
// 所以原生宿主必须与它逐项一致。bridge.js 一侧由 scripts/check-bridge.mjs 核对。
func TestBridgeContractMatchesHost(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "src", "shared", "bridge-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Methods map[string]struct {
			Go   string `json:"go"`
			Args int    `json:"args"`
		} `json:"methods"`
		Events map[string]string `json:"events"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	calls := bridgeCalls(t)
	if len(contract.Methods) != len(calls) {
		t.Errorf("contract lists %d methods, bridge.js calls %d", len(contract.Methods), len(calls))
	}
	typ := reflect.TypeOf(&App{})
	for name, spec := range contract.Methods {
		m, ok := typ.MethodByName(spec.Go)
		if !ok {
			t.Errorf("contract %s -> App.%s does not exist", name, spec.Go)
			continue
		}
		if got := m.Type.NumIn() - 1; got != spec.Args {
			t.Errorf("contract %s declares %d args, App.%s takes %d", name, spec.Args, spec.Go, got)
		}
		if calls[spec.Go] != spec.Args {
			t.Errorf("contract %s -> App.%s disagrees with bridge.js", name, spec.Go)
		}
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	native := map[string]bool{}
	for _, m := range regexp.MustCompile(`mygo\.NewEvent\[.*?\]\("(pv:[a-z-]+)"\)`).FindAllStringSubmatch(string(src), -1) {
		native[m[1]] = true
	}
	for name, event := range contract.Events {
		if !native[event] {
			t.Errorf("contract event %s -> %s is never emitted by main.go", name, event)
		}
	}
	if len(contract.Events) != len(native) {
		t.Errorf("contract lists %d events, main.go declares %d", len(contract.Events), len(native))
	}
}
