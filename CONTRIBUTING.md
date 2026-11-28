# 贡献说明

先读 [AGENTS.md](AGENTS.md) 与 [CODEMAP.md](CODEMAP.md)。产品只有 Go 原生宿主，
框架名称只用于技术说明；用户界面、产品元数据、安装与发布均使用 Lit Explorer。

修改系统能力维护 `mygo/` 的实现与 Go 测试；修改渲染器保持 pv 契约：新增或调整 `window.pv`
方法先改 `src/shared/bridge-contract.json`，再同步 `mygo/bridge.js`、Go `App` 方法与 `test/stub/handlers.js`，
`npm run check:bridge` 会指出遗漏。不存在可发布的 Node 备用宿主。

提交前构建、运行相关回归与文档检查；公共模块改动执行全量测试。
新依赖同步 lock / sum 与实际链接许可。生成目录不提交。
安装身份修改须验证升级、数据迁移和安装/卸载，不只改下载文件名。
