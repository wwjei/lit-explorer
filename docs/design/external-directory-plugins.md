# 外部目录插件体系

## 用户行为

本地参考目录与云目录按项目加入快捷访问。当前唯一的云目录来源是金山（个人文档、文件夹、团队文档库与文件夹分享链接）；通用 HTTP 目录协议保留给后续服务，目前只由测试样例覆盖。飞书目录和单文档插件已移除，旧飞书挂载不再加载。单篇文档通过现有网页快捷链接添加。
云目录不再使用独立弹窗浏览，而是复用主窗口的多列导航：项目根目录始终留在左栏，云目录作为右侧第一栏展开，根栏显示“云”标记，子目录逐层展开，面包屑首项为“返回项目目录”。每栏先读第一页，滚动到底或点“加载更多”才继续取下一页。子目录可右键加入或移出快速访问；当前列、文件夹行与快捷项根各有独立的刷新入口。目录里的文档点击后解析实际在线链接，交给现有网页预览；快捷方式条目先解析出目标文档，再按普通文档打开，右键另给“在云文档打开 / 在 Wiki 打开”两个系统浏览器入口，两者都指向实际文档。在线链接不写导航或固定列布局，云预览只在当前会话保留。云目录不参与本地变更轮询，刷新按钮不会因云目录或空窗格保持红色。

稳定的 providerId、挂载 id、根对象 id/type、scopeId 和名称按项目保存。手动令牌只留在宿主会话；金山内置模块可在系统保护可用时安全保存授权，切项目 / 重启重新连接时复用。解析出的在线链接不写导航 / 固定列布局，云预览只在当前会话保留。移除来源只关闭该来源预览，保留其他来源内容。

## 共享清单与契约

`src/shared/directory-providers.json` 是随应用构建并审查的 V1 声明式清单。Go `mygo/directory_*.go` 是唯一宿主实现；`src/renderer/cloud-directories.js` 只处理标准化对象，目录浏览由 `app.js` 的统一多列导航驱动。页面不能注册域名、清单、请求模板或任意代码。
| 概念 | 字段与约束 |
| --- | --- |
| Catalog | apiVersion=1、providers |
| Provider | id、name、version、transport=kdocs-skill、documentHosts、root、inputHint、list、details、documentLink、可选 library |
| Root | kind 固定为 directory、defaultType、defaultId |
| Mount | id、providerId、rootId、rootType?、scopeId?、name；connected 为运行时信息 |
| Node | id、name、type、kind、url?、modifiedAt?、scopeId?、linkId?、hasChildren? |
| Page | directory、entries、nextCursor |

节点 kind 区分目录与文档。id 为不含分隔符、空白和查询字符的稳定远程标识，不交给 fs IPC。scopeId 是服务命名空间（金山的 drive_id）；linkId 用于分享链接解析，也保留在快捷方式条目上，打开时先解析目标文档，再用目标 linkId 派生 Wiki 地址。目录宿主只接受固定 operation（list / details / open / library），不提供可配置进程、动态工具、外部命令或可执行表达式。

桥接 `directoryCall` 仅分派 providers / mounts / connect / list / details / open / pin / remove / cancel / kdocsAuthStart / kdocsAuthPoll / kdocsLogout，不暴露任意 HTTP 或原始令牌。pin 只能把已发现的目录加入快捷访问，重复来源复用已有项；连接验证与项目序号检查继续生效。

清单校验失败返回 `PLUGIN_MANIFEST`，版本不支持返回 `PLUGIN_VERSION`。

## 入口解析与归一化

金山的入口可能是文件夹 ID、团队文档库链接或分享链接：

- 留空进入默认“我的文档”。
- `https://365.kdocs.cn/ent/<company>/<drive>[/<folder>]`：根路径（无 folder）表示团队文档库根，用 `parent_id=0` + drive_id 列目录，并通过 `get_doclib_meta` 取盘名；带 folder 时先用 `get_file_info` 把 URL 里的数字 ID 解析成真实 file_id。
- `https://www.kdocs.cn/l/<link_id>`（含 `plus.wps.cn`）：用 `link_id` 解析实体，只接受文件夹。
- 其他路径返回 `KDOCS_LINK_UNSUPPORTED`；指向文档的实体返回 `KDOCS_FOLDER_ONLY`。非 HTTPS、带账号密码或非白名单域名返回 `UNSAFE_URL`。

解析出的真实 id 与 drive_id 会回写挂载配置；之后的分页、详情、快捷项和在线链接都使用真实 ID。在线链接在交付渲染层前校验 HTTPS、主机、端口与账号密码。`get_file_link` 只读，不调用分享创建或修改；`type=shortcut` 的节点先用 `read_file(link_id)` 取得目标 `file_id`，再查询目标文档的链接与 `link_id`，Wiki 用目标 `link_id` 派生；解析失败才退回快捷方式入口。普通文档不提供 Wiki 入口。

- 默认认证为 Bearer；authentication.type=query / parameter=access_token 允许按服务官方要求由宿主注入令牌。
- success.field/value 定义业务成功标志；authCodes 断开无效凭据，errorCodes 映射稳定业务错误。原始响应错误信息不返回页面。
- 普通 list 使用 cursor / hasMore；offset-filter 分页将服务返回的两个字段封装成一个 cursor。宿主只接受该目录已发出的分页标记。
- details 查询最新文档元数据；没有 details 时使用列表元数据。documentLink 可单独声明实际链接查询（url/name 响应路径），用于金山的已有分享接口。
- 文档域名与 API origin 分开，打开前验证 HTTPS、主机、端口、控制字符与账号密码。

桥接 `directoryCall` 仅分派 providers / mounts / connect / list / details / open / pin / remove / cancel / kdocsAuthStart / kdocsAuthPoll / kdocsLogout，不暴露任意 HTTP 或原始令牌。pin 只能将已发现的目录加入快捷访问，重复来源复用已有项；连接验证及项目序号检查继续生效。

## 通用 HTTP 目录协议

仓库不再内置 HTTP 目录提供方（飞书已移除）。协议的列表 / 详情 / 分页 / 缓存语义由 `mygo/testdata/fixture-providers.json` 的样例提供方覆盖，新增服务时参照该样例声明接口映射。

## 金山内置插件

`kdocs-skill` 内置原生 Skill 协议模块，浏览器授权后调用 list_my_files / list_files / get_file_info / get_file_link（团队盘另用 get_doclib_meta，快捷方式目标另用只读的 read_file），支持默认“我的文档”、page_token 分页和子目录独立快捷项。不运行 CLI、不复用旧开放平台令牌，不把 WPS 365 企业账号混入个人文档。

普通网页目录链接不能替代应用相关 ID，可先从“我的文档”浏览目标目录。在线链接通过 get_file_link 获取，不调用分享修改工具。接口证据、差异、鉴权边界与真实测试准备见 [金山插件设计](kdocs-directory-plugin.md)。

## 其他插件接入

1. 核对官方认证、文件夹标识、层级列表、分页、详情 / 实际链接与错误码，保存脱敏响应夹具。
2. 若符合静态 HTTPS JSON、GET/POST、Bearer / 查询参数 token 和现有分页能力，在共享清单加入目录 provider；无需添加单文档入口。
3. 映射 URL 前缀、默认根、可选初始化、scopeId、对象字段和文档链接；缺乏官方链接时不拼接猜测页面地址。
4. 请求签名、不同的交互授权或其他分页形式需先扩展 Go 宿主；清单中不放可执行表达式，不分发共享应用密钥。
5. Go（`mygo/directory_*.go`）是唯一宿主实现：在 Go 测试中运行同一组夹具，覆盖分页、重名、权限、限流、令牌隔离、错误域名、未知节点、删除及项目切换，传输与原生契约也在 Go 里验证。
6. 界面走公共桥接，用 `test/fixtures/ipc/` 的录制回放测试；录制由 Go 测试用真实 `App` 生成，不在渲染层另写一份宿主。
7. 真实账户联调后确认权限与服务可用性，检查网页登录和无法内嵌时的系统浏览器退路。自动测试通过不代表第三方平台已接受该应用配置。

## 权限、缓存与验证

请求固定 origin，不跟随重定向；普通工具响应 2 MiB（解析快捷方式时读取正文最多 16 MiB）、超时 15 秒、连接最多 4 并发、每页 200 节点、会话最多发现 10000 节点。目录列表按文件夹 ID 与分页游标缓存 **48 小时**，每连接最多 **128 页**，只保留在本次连接内存中。界面每栏只取第一页，滚动到底再按 nextCursor 取下一页，不预先读完整个文件夹。刷新第一页会清除该文件夹全部分页及旧游标，其他文件夹不受影响；每文件夹递增刷新版本，刷新前发出的在途响应不能回填新缓存。没有自动限流重试，也没有云端上传、删除或分享修改。

移除、切项目中断对应请求；关闭连接表单取消授权。云插件不增加本地路径权限。在线网页不能取得本地 pv 桥接，API 身份与网页登录身份分别管理。

Go 通用协议测试（`mygo/testdata/fixture-providers.json` 的样例提供方）覆盖分页、缓存与取消；界面 R3、D1–D4 回放 `test/fixtures/ipc/` 的 d5 / d6 / d3 / d4 录制（由 `mygo/ipc_kdocs_fixtures_test.go` 用真实 `App` 生成），覆盖多列导航、快捷方式、分页、授权与刷新；Go 金山测试使用 `mygo/testdata/kdocs-skill.json` 覆盖原生授权、系统保护、账号切换、默认根、团队入口、快捷方式目标解析、分页与在线链接。

| 范围 | 用例 |
| --- | --- |
| Go 目录契约 | `TestKdocsNative*`（授权与读取）、`TestKdocsRootParsing`、`TestKdocsTeamFolderMount`、`TestKdocsMountRejectsDocuments`、`TestKdocsFolderCacheRefresh`、`TestDirectory*`（通用协议、缓存）、`TestIPCFixture*` |
| 界面 | R3 本地目录在项目根右侧打开，D1 多列导航 / 快捷方式解析到实际文档的预览与 Wiki 入口，D2 第一页与滚动分页，D3 连接表单 / 切项目复用 / 重新登录，D4 三种刷新入口 |
| 真实账号 | `TestKdocsLiveLocal`，仅在本机 `test/e2e/kdocs.local.json` 存在时运行 |

本机真实联调配置被 `.gitignore` 忽略，仓库里只保留合成 ID 的夹具。配置格式与运行方式见 [金山插件设计](kdocs-directory-plugin.md)。

## 后续接入其他服务

1. 先确认官方认证、文件夹标识、层级列表、分页、详情与错误码，保存脱敏响应夹具。
2. 需要新的认证或请求形态时，先在两端宿主增加明确的 transport 实现，再扩展共享清单；不在清单里放脚本、模板或共享密钥。
3. 两端用同一组夹具覆盖分页、重名、权限、限流、令牌隔离、错误域名、未知节点、删除与项目切换，并补界面多列导航与刷新用例。
4. 真实账户联调后确认权限、网页登录和无法内嵌时的系统浏览器退路。自动测试通过不代表第三方平台已接受该应用配置。
