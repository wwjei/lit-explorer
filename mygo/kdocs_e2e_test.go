package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestKdocsLiveLocal 只在 test/e2e/kdocs.local.json 存在时访问真实金山云文档。
// 该文件被 .gitignore 忽略，仓库里不保存真实团队目录和凭据路径。
func TestKdocsLiveLocal(t *testing.T) {
	if os.Getenv("KDOCS_E2E") != "1" {
		t.Skip("设置 KDOCS_E2E=1 才运行真实云文档联调")
	}
	raw, err := os.ReadFile("../test/e2e/kdocs.local.json")
	if err != nil {
		t.Skip("未配置 test/e2e/kdocs.local.json，跳过真实云文档联调")
	}
	var config struct {
		CredentialFile    string `json:"credentialFile"`
		TeamFolderURL     string `json:"teamFolderUrl"`
		TeamLibraryURL    string `json:"teamLibraryUrl"`
		ShareURL          string `json:"shareUrl"`
		ShortcutFolderURL string `json:"shortcutFolderUrl"`
	}
	if err := json.Unmarshal(raw, &config); err != nil || config.CredentialFile == "" {
		t.Skip("本地云文档配置不完整")
	}
	if _, err := os.Stat(config.CredentialFile); err != nil {
		t.Skip("本机没有金山凭据，先在应用里登录")
	}
	isolateState(t)
	service := newDirectoryPlugins()
	service.activate("live")
	service.kdocs.file = config.CredentialFile
	service.kdocs.loaded = false

	mount := func(url string) map[string]any {
		t.Helper()
		result, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": url})
		if err != nil {
			if err.Error() == "AUTH_REQUIRED" {
				t.Skip("本机金山凭据已失效，请在应用里重新登录")
			}
			t.Fatalf("mount %s: %v", url, err)
		}
		return result.(map[string]any)
	}
	list := func(m map[string]any) directoryPage {
		t.Helper()
		session, _, err := service.getNode(m["id"].(string), m["rootId"].(string))
		if err != nil {
			t.Fatal(err)
		}
		page, err := service.page(session, m["rootId"].(string), "", false)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}

	if config.TeamFolderURL != "" {
		team := mount(config.TeamFolderURL)
		if team["rootId"] == "" || team["scopeId"] == "" || team["name"] == "" {
			t.Fatalf("团队文件夹入口缺少标识: %v", team)
		}
		page := list(team)
		if len(page.Entries) == 0 {
			t.Fatal("团队文件夹为空，无法验证多列导航的数据")
		}
		for _, entry := range page.Entries {
			if entry.Kind == "document" {
				opened, err := service.open(team["id"].(string), entry.ID)
				if err != nil {
					t.Fatalf("打开团队文档: %v", err)
				}
				if !strings.HasPrefix(opened.(map[string]any)["url"].(string), "https://") {
					t.Fatal("团队文档链接不是 HTTPS")
				}
				break
			}
		}
		service.remove(team["id"].(string))
	}
	if config.TeamLibraryURL != "" {
		library := mount(config.TeamLibraryURL)
		if library["rootId"] != "0" || library["name"] == "" || library["name"] == "云文档" {
			t.Fatalf("团队文档库根命名失败: %v", library)
		}
		if len(list(library).Entries) == 0 {
			t.Fatal("团队文档库根为空")
		}
		service.remove(library["id"].(string))
	}
	if config.ShortcutFolderURL != "" {
		shortcuts := mount(config.ShortcutFolderURL)
		found := false
		for _, entry := range list(shortcuts).Entries {
			if entry.Type != "shortcut" || entry.LinkID == "" {
				continue
			}
			found = true
			opened, err := service.open(shortcuts["id"].(string), entry.ID)
			if err != nil {
				t.Fatalf("打开快捷方式: %v", err)
			}
			link := opened.(map[string]any)
			url, _ := link["url"].(string)
			if !strings.HasPrefix(url, "https://") {
				t.Fatal("快捷方式云文档链接不是 HTTPS")
			}
			// 快捷方式必须解析到目标文档，而不是返回快捷方式自身的入口链接。
			if url == "https://www.kdocs.cn/l/"+entry.LinkID {
				t.Fatalf("快捷方式仍返回入口链接: %v", url)
			}
			wiki, _ := link["wikiUrl"].(string)
			if wiki == "https://www.kdocs.cn/wiki/l/0l"+entry.LinkID || !strings.HasPrefix(wiki, "https://www.kdocs.cn/wiki/l/0l") {
				t.Fatalf("快捷方式 Wiki 没有指向实际文档: %v", wiki)
			}
			if name, _ := link["name"].(string); name == entry.Name {
				t.Fatalf("快捷方式没有换成目标文档名: %v", name)
			}
			break
		}
		if !found {
			t.Log("快捷方式文件夹里没有 shortcut 条目，跳过 Wiki 断言")
		}
		service.remove(shortcuts["id"].(string))
	}
	if config.ShareURL != "" {
		result, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": config.ShareURL})
		if err != nil {
			if err.Error() == "KDOCS_FOLDER_ONLY" {
				t.Log("分享链接指向单篇文档，跳过目录挂载断言")
			} else {
				t.Fatalf("分享链接: %v", err)
			}
		} else {
			shared := result.(map[string]any)
			if shared["rootId"] == "" {
				t.Fatal("分享链接未解析成实体")
			}
			service.remove(shared["id"].(string))
		}
	}
	if len(service.mounts()) != 0 {
		t.Fatalf("联调结束后仍残留挂载: %v", service.mounts())
	}
}
