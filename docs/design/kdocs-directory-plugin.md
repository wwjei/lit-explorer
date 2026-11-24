# 金山云目录：内置 Skill 插件

## 当前方案

`kdocs-skill` 在 Lit 宿主内原生实现浏览器认证、目录列表、对象详情和在线链接四项读取能力。它参考官方公开授权脚本和当前 Skill / CLI 协议，不分发或运行 CLI，不下载组件、不调用子进程、不扫描 PATH，不读取浏览器 Cookie 或其他应用的凭据文件。

Electron 与 MyGo 各有一个独立插件模块，共用固定协议配置和目录清单。单篇文档仍可用普通网页快捷链接；插件只挂载文件夹 / 目录。

旧 `kdocs-personal` 适配的是开放平台 access_token 与应用 open_id；Skill 使用不同凭据与对象标识，因此旧挂载不自动转换或继续加载。

## 已核对的官方依据

- [官方 kdocs-skill](https://github.com/kdocs-app/kdocs-skill)，本次参考版本 `1c5bf75`，Skill / CLI 版本 2.7.1。
- [当前授权说明](https://github.com/kdocs-app/kdocs-skill/blob/1c5bf75/references/auth.md)：官方登录生成 auth_code、打开引导页、轮询领取结果；用户取消后返回 409。当前仅支持 WPS 个人账号，企业受控账号应停止重试。
- [历史公开授权脚本](https://github.com/kdocs-app/kdocs-skill/blob/eb7aea0/get-token.sh)：生成 UUID，POST `https://api.wps.cn/office/v5/ai/skill_hub/wps_auth/exchange`，请求 `{code}`；202 等待、200 返回 token / expires_in，轮询间隔 1 秒、期限 5 分钟。
- [目录与详情参考](https://github.com/kdocs-app/kdocs-skill/blob/1c5bf75/references/drive/read_and_download.md)：list_my_files、list_files、get_file_info 的参数与响应；[在线链接参考](https://github.com/kdocs-app/kdocs-skill/blob/1c5bf75/references/drive/share.md)：get_file_link。

当前公开仓库不包含完整 CLI Go 源码。额外下载并核验了官方 2.7.1 二进制，仅用于开发调研：将四个读取命令指向本机模拟服务，用虚构令牌核对其请求格式，不连接真实用户数据。请求为 POST `/skill_hub/api/v1/tool`，JSON `{tool,args}`，Bearer 身份与 X-Cli-Version。调研二进制不进入源码、安装包或运行时。

用真实 WPS 个人账号核对端点后确认：**工具端点以 SSE 返回，不是普通 JSON**，`Content-Type: text/event-stream`，与 `Accept` 无关。业务结果在 `event:result` 帧的 `data:` 里，随后 `event:finish` 帧只表示结束；授权交换端点仍返回普通 JSON。最初只用模拟服务核对请求格式，因此没暴露响应格式差异，四个读取操作全部解析失败。宿主现在两种报文都接受：普通 JSON 直接解析，SSE 取第一帧非 `finish` 的数据。

按这些协议独立实现，没有复制 / 分发 CLI 的内部实现。使用当前官方引导页而非直接拼接历史登录回调页；引导页由 WPS 生成实际登录地址。

## 用户体验

1. 快速访问标题栏的“网络”入口只有“网页链接 / 金山云文档”两项；“金山云文档”打开单来源表单：可粘贴文件夹 ID、365 团队文档库链接、分享链接，或留空浏览“我的文档”；名称留空时自动采用文件夹名。
2. 点击连接：已有有效的 Lit 授权则直接复用；否则打开系统浏览器中的官方引导页，使用 WPS 个人账号确认。
3. 确认后 Lit 自动连接目录并把它作为快捷访问入口；点击入口后，项目根目录继续留在左栏，云目录作为右侧第一栏展开，和项目内目录一样逐层浏览，不再有独立的弹窗浏览器。每一栏先读第一页，滚动到底或点“加载更多”才继续取下一页。
4. 云目录栏显示“云”标记；面包屑首项改名为“返回项目目录”，点击回到本地项目。子目录可右键加入 / 移出快速访问，当前列可按 F5 或右键单独刷新。
5. 目录里的文档点击后，用 get_file_link 解析实际在线地址并复用网页预览窗格；快捷方式条目（`type=shortcut`）先用 `read_file(link_id)` 解析出目标文档的 `file_id`，再用 `get_file_link(file_id)` 取实际文档链接，不会把快捷方式入口页当成目标。右键另给“在云文档打开 / 在 Wiki 打开”两个系统浏览器入口，两者都指向实际文档，Wiki 用目标文档自己的 link_id 派生为 `https://www.kdocs.cn/wiki/l/0l<link_id>`；解析失败时才退回快捷方式入口。插件没有分享创建 / 修改、上传或删除能力。
6. 登录失效时目录栏显示“云目录需要重新登录”和重新连接按钮；连接表单也可退出 Lit 的金山登录。退出只删除 Lit 自己保存的授权，不影响官方 CLI、浏览器或其他应用。
7. 云目录不参与本地文件变更轮询，刷新按钮不会因云目录或空预览窗格保持红色；内容更新靠当前栏刷新或右键刷新。

API 授权与在线网页自身登录仍各自管理。

## 支持的入口

| 输入 | 解析 |
| --- | --- |
| 留空 | 默认“我的文档”（`@my-documents`） |
| 文件夹 ID | 直接作为 `get_file_info(file_id)` 查询对象 |
| `https://365.kdocs.cn/ent/<company>/<drive>/<folder>` | 记下 `drive_id`，把 `<folder>` 交给 `get_file_info` 解析真实 folder id |
| `https://365.kdocs.cn/ent/<company>/<drive>` | 团队文档库根，用 `parent_id=0` + `drive_id` 列目录，并以 `get_doclib_meta` 的盘名命名 |
| `https://www.kdocs.cn/l/<link_id>`（含 `plus.wps.cn`） | 用 `link_id` 查询真实实体，只接受文件夹 |

URL 里的数字 ID 不保证等于 API 的 file_id：团队链接必须先用 `get_file_info` 得到真实 `id` / `drive_id`，之后列表、详情与快捷访问都用真实 ID。指向文档的分享链接返回 `KDOCS_FOLDER_ONLY`；无法识别的路径返回 `KDOCS_LINK_UNSUPPORTED`，不会猜测对象身份。飞书目录支持已移除，旧飞书挂载不再加载。

## 模块与桥接

| 入口 | 职责 |
| --- | --- |
| `src/shared/kdocs-skill.json` | 固定引导页、交换端点、工具端点和参考协议版本 |
| `test/host/kdocs-plugin.js` | Node 原生授权、到期 / 取消、读取操作、快捷方式目标解析、账号身份绑定 |
| `test/host/protected-credentials.js` | 宿主注入系统加密能力，写受保护的凭据文件 |
| `mygo/kdocs_plugin.go` | Go 同形协议、授权与读取操作 |
| `mygo/kdocs_protection_windows.go` | Windows 当前用户 DPAPI，无外部命令或新增库 |
| `test/host/directory-plugins.js` / `mygo/directory_plugins.go` | 节点 / 分页授权、目录验证、快捷项、缓存和项目切换 |

`kdocsAuthStart` 返回临时授权链接和状态，`kdocsAuthPoll` 轮询，`kdocsLogout` 删除本机授权；原始 token / 服务错误信息不经 IPC 返回。目录入口沿用 connect / list / details / open / pin。

工具端点只允许模块固定选择 list_my_files、list_files、get_file_info、get_file_link、get_doclib_meta，以及解析快捷方式时只读的 read_file；页面不能提交任意工具名、URL 或请求体。发送 X-Cli-Version 仅用于参考协议版本兼容，客户端来源明确标记为 lit-explorer。

## 认证与保护

- 随机 UUID 仅用于本次授权，1 秒节流，5 分钟到期。重开、关闭表单、切项目会中断对应请求；原始授权结果不写日志。
- token 留在宿主；安全保存仅包含 token 与有效期，位于应用自己的 `credentials/kdocs.bin`。它不进入普通 state.json、项目布局或源码。
- Electron 使用 safeStorage；Linux 的 basic_text 不视为安全存储。MyGo Windows 使用 DPAPI，绑定当前 Windows 用户。没有另存可复制的本地解密密钥。
- 系统保护不可用时仅保留当前运行会话，界面提示不能保持登录，不降级到明文。无法更新已有安全凭据时返回存储错误。
- 切项目清空目录授权与在途请求，但保留本机账号凭据；下次连接仍验证目标目录。退出显式清除凭据。收到 Skill token 失效码 400006 / HTTP 401 后移除失效凭据并要求重新授权。
- 当前未发现并验证可用的 refresh_token 协议，不伪造自动续期。token 未过期可复用；到期通过官方页面重新确认。
- 每个连接绑定凭据指纹，旧连接不能悄悄换用新账号；旧请求失败也不能删除新账号刚保存的授权。

Skill 授权本身可能覆盖比某个文件夹更多的能力；Lit 限制读取操作和挂载已发现节点，不宣称 WPS token 被远端限定到单个文件夹。

## 请求与目录约束

- 所有请求仅访问配置中的 HTTPS 固定端点，不跟随重定向；单请求 15 秒，普通工具响应最多 2 MiB，解析快捷方式时读取正文最多 16 MiB，交换响应最多 64 KiB。
- 工具端点是 SSE：只读取 `data:` 行并按帧拼接 JSON，跳过 `finish` 帧；只有结束帧或无法解析时归一化为 BAD_RESPONSE。交换端点按普通 JSON 解析。
- list_my_files 读取默认根；list_files 携带 parent_id、已发现的 drive_id，分页使用 page_token。只接受该目录此前返回的分页标记。
- 团队文档库根没有文件夹实体，用 `parent_id=0` 加 drive_id 列目录；`get_doclib_meta` 只用于取盘名，失败不阻止挂载。
- 手工指定文件夹、团队链接或分享链接时先 get_file_info（分享链接用 link_id），验证返回对象是目录，再读取列表；解析出的真实 ID 与 drive_id 会写回挂载配置，成功才保存。
- 详情归一化为名称 / 标识 / 类型 / drive_id / link_id / 修改时间；不将完整原始响应透传界面。在线地址只接受 HTTPS 和金山文档域名。
- 快捷方式条目保留 `link_id`；打开时先用 `read_file(link_id)` 取目标 `file_id`（该调用只用于定位，不展示正文），再用 `get_file_link(file_id)` 取实际文档地址。Wiki 用返回结果里的目标 `link_id` 派生；目标解析失败时退回快捷方式自身的入口链接与 link_id。普通文件即使带 link_id 也不显示 Wiki 入口。
- 错误码归一化：400006 / 401 / 401001 需要重新登录，403001 企业账号受控，403 无权限，404 与 400100 视为对象不存在，429 限流。目录宿主另外返回 `KDOCS_FOLDER_ONLY`（链接指向文档）与 `KDOCS_LINK_UNSUPPORTED`（不是可挂载的目录路径），界面给出对应文案。
- 移除、切项目与旧响应检查继续由目录宿主管理；云链接不写固定列布局，网页隔离策略不变。

## 验证与实际资源

共享 `test/fixtures/kdocs-skill.json`，Node S12/S13 覆盖原生授权、节流、取消、过期、企业拒绝、账号切换、受保护持久化、读取白名单与失效清理，并用 SSE 报文覆盖结果帧、只有结束帧和错误帧。S17 覆盖团队文件夹 URL、团队文档库根、分享链接、快捷方式目标解析与解析失败回退，以及非文件夹拒绝；S16 覆盖 48 小时缓存、分页失效与在途响应隔离。界面 R3 覆盖本地目录收藏在项目根右侧打开，D1 覆盖多列导航、子目录快捷项、快捷方式解析到实际文档的内嵌预览与 Wiki 右键入口，D2 覆盖第一页加载、滚动分页与云目录下刷新按钮不标红，D3 覆盖连接表单、浏览器跳转桩、切项目复用、退出与登录失效重连，D4 覆盖文件夹 / 快捷项 / 当前栏三种刷新入口。Go `TestKdocsNative*` 覆盖同一协议、SSE 帧解析及取消边界，`TestKdocsTeamFolderMount` / `TestKdocsMountRejectsDocuments` / `TestKdocsFolderCacheRefresh` 覆盖团队入口、快捷方式链接与缓存。

已用真实 WPS 个人账号核对：默认“我的文档”的读取操作返回真实数据；团队文件夹链接经 `get_file_info` 解析后能列出多层目录；团队文档库根能列 8 项并以盘名命名；分享链接能解析到文件夹；含快捷方式的团队文件夹里，条目返回 `type=shortcut` 与 `link_id` / `link_url`，`get_file_info`、`get_file_link` 对快捷方式只返回入口实体，而 `read_file(link_id)` 返回目标文档的 `file_id`，再查询该 `file_id` 得到实际文档链接与目标 `link_id`；真实条目已验证解析结果与目标文档链接一致，Wiki 使用目标 `link_id` 而不是快捷方式 `link_id`；`list_files` 带不带 drive_id 都能读；无效对象标识返回 400100；交换端点在授权码无效时返回普通 JSON 的 202。仍未验收：官方引导页的完整浏览器确认、交换成功后的字段、token 到期 / 撤销、重启恢复与退出，以及 Windows Electron / MyGo 界面的真实浏览器登录。

需要真实账号回归时，把凭据文件路径与团队目录链接写入 `test/e2e/kdocs.local.json`（已被 `.gitignore` 忽略，仓库不保存真实团队目录）：

```json
{
  "credentialFile": "<应用数据目录>/credentials/kdocs.bin",
  "teamFolderUrl": "https://365.kdocs.cn/ent/…",
  "teamLibraryUrl": "https://365.kdocs.cn/ent/…",
  "shareUrl": "https://www.kdocs.cn/l/…",
  "shortcutFolderUrl": "https://365.kdocs.cn/ent/…/<含快捷方式的文件夹>"
}
```

然后运行 `cd mygo && KDOCS_E2E=1 go test -run TestKdocsLiveLocal`；未设置 `KDOCS_E2E=1`、文件不存在或凭据失效时测试自动跳过，普通 CI 与全量测试不会访问真实服务。官方当前 Go 实现未公开，工具协议仍可能变化。无需提供 Cookie，也无需把 token 发到聊天。

## 目录缓存与刷新

与其他云目录插件共用宿主缓存：按文件夹 ID + 分页游标缓存 48 小时，每连接最多 128 页，断开/重建连接或重启后不复用。界面每栏只请求第一页，用户滚动到底或点“加载更多”时才按 nextCursor 取下一页；不会一次性读完 10 页。右键文件夹或快捷访问中的目录根可单独刷新其直接内容；当前目录的面板刷新与应用级刷新也清理其所有分页。其他文件夹缓存保留，目录刷新不递归拉取所有后代。尚未展开的文件夹刷新后只失效服务端缓存，展开时重新读取，不会顺带刷新父栏；云目录不写项目导航快照，也没有后台轮询。
