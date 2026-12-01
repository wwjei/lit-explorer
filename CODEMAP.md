# CODEMAP

产品：Lit Explorer，Windows x64 / macOS 13+ 通用包，唯一宿主为 Go + 系统 WebView。Electron 只作为界面测试工具。

## 启动、安装与状态

- `mygo/main.go`：应用入口、窗口创建与几何；同包按职责拆分：`workspace.go`（工作区提交）、`files.go`（文件系统调用与预览服务）、`webviews.go`（网页子视图）、`system.go`（系统打开 / 项目图标）、`window_menu.go`（窗口状态、原生菜单）。
- `src/shared/product.json`：产品名称、构建 slug、稳定技术标识。
- `mygo/product_data.go`：首次升级迁移设置与兼容密文；不覆盖新数据或复制不兼容凭据。
- `mygo/statefile.go`：设置白名单、项目、收藏、布局与原子持久化。
- `mygo/fsapi.go`：真实路径授权、文件列表、读取、SVG 版本冲突保存。
- `mygo/bridge.js`：`window.pv` 适配层，原生 RPC 与事件。
- `src/shared/bridge-contract.json`：`window.pv` 的唯一契约（方法、Go 方法名、参数个数、事件）；`mygo/bridge_contract_test.go` 与 `scripts/check-bridge.mjs` 核对 Go、`bridge.js`、渲染层与测试桩。
- `build/installer.nsi` / `build/close-app.ps1`：安装目录、旧安装接管、快捷方式、卸载、文件夹右键菜单；只请求关闭目标应用，不强杀。
- `scripts/build-mygo.mjs`：生成框架配置、staging、原生编译及产品安装器；`scripts/verify-installer.ps1` 在 Windows CI 验证安装/升级/卸载；`scripts/verify-macos.mjs` 验证 DMG、通用架构、临时签名与真实 WKWebView 启动。

## 渲染层

普通 IIFE，加载顺序在 `src/renderer/index.html`：
`contracts → paths → icons → highlight → markdown → pane → preview-body → webview → save-queue → svgedit → find → projects → changes → cloud-directories → app`。

| 模块 | 入口与职责 |
| --- | --- |
| `app.js` | `openRoot/loadColumn/selectNode/restoreNav/rescan`，工作区代次、导航事务、目录列与接线 |
| `pane.js` | `createPane/renderPane/beginTask/destroyPane`，alive/destroyed、reqId、正文身份、固定、分屏、拖动与滚动 |
| `preview-body.js` | `RENDERERS/renderPaneBody/bodyKeyFor`，内容分派、图片、Markdown、文档组件按需加载 |
| `save-queue.js` | `PV.saveQueue.create/submit/dispose/state`，期望/在途/已落盘版本、串行最新写入 |
| `svgedit.js` | 编辑、历史、手势取消回滚、保存队列及资源清理 |
| `webview.js` | 几何同步、`acquireOcclusion/acquireDragHide` 的独立遮挡租约 |
| `find.js` | 查找条、全文命中、迁移及重渲染后重落高亮 |
| `projects.js` | 项目条、布局快照、图标 picker session 和异步结果归属 |
| `changes.js` | stat 基线与变更检测，工作区/任务/保存版本隔离 |
| `cloud-directories.js` | 连接表单、快捷项、云目录节点模型与右键菜单；每栏先读第一页，滚动加载下一页 |
| `highlight.js` / `highlight/worker.js` | Worker 分词、缓存、虚拟列表、降级 |
| `markdown.js` / `docpreview.js` | Markdown / Office DOM 渲染与安全清洗 |
| `paths.js` / `icons.js` / `styles.css` | 路径展示、图标、布局与视觉 |

## 云目录

- `src/shared/directory-providers.json`：版本化清单；生产清单只含 `kdocs-skill`（目录根、字段映射与固定 operation）。通用 HTTP 目录协议只由 `mygo/testdata/fixture-providers.json` 的样例在测试中覆盖。
- `mygo/directory_*.go`：`DirectoryCall`（`directory_bridge.go`）、会话/已发现节点/游标授权（`directory_plugins.go`）、团队链接与分享链接解析（`directory_connect.go`）、快捷方式目标文档与 Wiki 地址（`directory_nodes.go`）；48 小时、128 页缓存；刷新文件夹失效其全部分页，版本检查阻止旧响应回填。
- `mygo/kdocs_plugin.go` / `kdocs_protection_windows.go` / `kdocs_protection_darwin.go` / `src/shared/kdocs-skill.json`：官方浏览器授权、五个读取工具（含团队盘元信息与快捷方式目标解析）、SSE 与 JSON 双格式、DPAPI / 钥匙串保护。
- `mygo/ipc_kdocs_fixtures_test.go`：用真实 `App` 生成并校验云目录界面回放夹具 `test/fixtures/ipc/d3–d6`（`LIT_WRITE_IPC=1` 重新写出）。
- `test/e2e/kdocs.local.json`（被 gitignore）：本机真实团队目录与凭据路径；`go test -run TestKdocsLiveLocal` 按需运行，缺失时跳过。- `mygo/references.go`：原生目录选择授权与项目只读参考根。
- `pv.list(dir, requestId=0)` 的元信息事件带 requestId，只有当前列接受。

## 测试与构建

- `test/unit.test.cjs`：渲染纯逻辑（Markdown、路径、保存队列、版本检测）。
- `test/integration.test.cjs`：真实 DOM + 受控 IPC，S1/C/M/R/D/F/P/E/L 段落。
- `test/stub/`：Electron 测试台的内存宿主桩。`preload.js` 直接运行 `mygo/bridge.js`，`handlers.js` 给出各 `App.*` 通道的默认应答和录制回放。不是第二个宿主：路径授权、保存冲突等规则只在 Go 测试里验证。
- `test/fixtures/ipc/`：从真实交互录制的云目录、参考目录、Markdown 图片应答；`mygo/ipc_fixtures_test.go` 逐项核对真实 `App` 的输出形状。
- `mygo/frontend_test.go`：确认原生入口直接返回 HTML，不产生 WKWebView 自定义协议无法跟随的 index.html 重定向。
- `mygo/*_test.go`：原生授权、安全边界（`host_boundary_test.go`）、设置白名单与网页地址（`statefile_test.go`）、云目录 / 金山（`*_parity_test.go`）、凭据、缓存、工作区提交、数据迁移、窗口状态；`mygo/testdata/` 是云目录测试夹具。
- `mygo/stage-frontend.mjs`：仅复制 renderer/shared/资源/产品文档，生成 Go + npm 第三方许可；不复制测试宿主。
- `scripts/run-native.mjs`：Windows / macOS 开发启动；`scripts/run-probe.mjs`：独立 profile 的原生探针。

规则与验证：[AGENTS.md](AGENTS.md)、[docs/agents/verify.md](docs/agents/verify.md)。
状态契约：[docs/design/renderer-lifecycles.md](docs/design/renderer-lifecycles.md)。
