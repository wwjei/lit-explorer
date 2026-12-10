# 验证

```bash
npm run build
npm test                    # 渲染器纯逻辑 + Electron 测试工具中的真实 DOM
npm run check:docs
npm run check:bridge          # window.pv 契约：Go、bridge.js、渲染层、测试桩
node mygo/stage-frontend.mjs
cd mygo && gofmt -l . && go vet ./... && go test ./... && go build .
```

CI 的「静态检查」任务在 Linux 上跑 `check:docs`、`check:bridge`、`gofmt`、三个平台的 `go vet`；Windows 任务跑其余测试。

没有 Node 宿主：Electron 测试用 `test/stub/` 的内存桩模拟 `window.pv`，路径授权、设置白名单、保存冲突、
云目录与授权等系统边界只由 Go 测试验证（`mygo/host_boundary_test.go`、`statefile_test.go`、`*_parity_test.go`）。
改桥接先改 `src/shared/bridge-contract.json`，再让 `npm run check:bridge` 与 `go test` 指出还差哪里。
Linux 可运行渲染回归与 Go 核心测试，
原生窗口、WebView2、文件名大小写与安装行为须由 Windows CI / 独立实例验证。
TestWithin 按当前平台验证路径边界和大小写规则，所有平台均完整执行。

两套 JS 测试支持 `--only=<id,...>` / `--skip=<id,...>`，只执行选中的准备步骤。
界面用例使用隐藏窗口、独立临时目录及受控 IPC；条件等待，不为成功路径增加固定 sleep。

- 单元 S2/S7/S14/S15：Markdown、界面路径、保存队列与版本检测。
- 界面 S1/C/M/P/E/F/R/D/L：渲染竞态、布局、SVG、查找、刷新、云目录（回放 `test/fixtures/ipc/` 录制）及界面所有权。
- L1–L4：销毁窗格、保存中撤销、导航代次、遮挡和 picker 归属。
- D4（界面右键刷新只请求目标）/ `TestDirectoryFolderCacheRefresh` / `TestDirectoryCacheLifecycleParity` / `TestKdocsFolderCacheRefresh`：单文件夹刷新、分页失效与旧请求隔离。
- `TestKdocsRootParsing` / `TestKdocsReconnectKeepsSavedRoot` / `TestKdocsPinMatchesDriveScope` / `TestKdocsShortcutWikiNeedsResolvedTarget`：链接形态、重连不换根、同为 `0` 号根的团队库按盘区分、快捷方式 Wiki 只指向已解析的目标。
- R3、R4、D1–D3：本地目录收藏在项目根右侧打开；云目录多列导航、快捷方式解析到实际文档、分页滚动、连接授权与重新登录，回放 `d5` / `d6` / `d3` 录制；R4 恢复旧版导航快照（收藏目录曾被当作根）。
- `TestIPCFixtureKdocs*`：`d3`–`d6` 由真实 `App` 生成，平时比对宿主输出是否一致；宿主行为变了用 `LIT_WRITE_IPC=1` 重新写出并审阅差异。
- `TestIPCFixture*`：界面测试回放的录制与真实 `App` 输出同形；`TestBridge*`：契约与 Go 方法 / 事件逐项一致。
- `KDOCS_E2E=1 go test -run TestKdocsLiveLocal`：同时需要 `test/e2e/kdocs.local.json`，才访问真实金山账号；该文件被 gitignore，普通 CI 与全量测试自动跳过。
- 网页视图（WebView2 子视图）与网页读剪贴板的站点询问是原生行为，Electron 测试不覆盖；`desiredWebViews` / `normalizeWebURL` 的地址规则由 Go 测试覆盖，其余靠 Windows / macOS 的原生探针与人工验收。
- TestProductDataMigration / TestProductMigrationFromFormerRuntime / TestProductMigrationDoesNotCopyLinks：
  升级迁移、保留新数据、不恢复退出凭据、不导入不兼容密文、不复制链接或提交半成品。
- scripts/verify-installer.ps1：CI 临时安装目录中验证产品身份、安装、升级及卸载。

Windows 安装器验证不运行产品，不触碰用户实例；其他手工验收也必须使用独立数据目录。
全绿不代表已验收真实云账号授权、WebView2 焦点/DPI、拖动与站点兼容性。
更多入口见 [CODEMAP](../../CODEMAP.md)。

发布流水线（`release.yml`）在 macOS 上执行全部 Go 测试并构建通用 DMG。`scripts/verify-macos.mjs` 挂载真实镜像，核对签名、Apple Silicon / Intel 切片、产品身份，在独立 profile 启动 WKWebView，验证 Markdown、本地链接、越界拒绝和网络添加入口。

- `TestFrontendEntryServesHTMLWithoutRedirect`：原生页面入口返回 200 和 HTML，不依赖自定义协议重定向。
