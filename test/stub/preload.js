'use strict';

/**
 * Electron 界面测试用的 window.pv。
 *
 * 不再另写一份适配层：这里直接运行产品用的 mygo/bridge.js，只把原生桥
 * window.mygo 换成 ipcRenderer。页面调用 pv.list() 会发出 'App.List'，
 * 事件用 Go 侧同名的 'pv:*'，测试在主进程里用 test/stub/handlers.js 应答。
 * 这样 bridge.js 的参数默认值、readBytes 的 base64 解码等都在被测范围内，
 * 桩与 Go 宿主的接口一致性由 src/shared/bridge-contract.json 和 scripts/check-bridge.mjs 看守。
 */

const fs = require('node:fs');
const path = require('node:path');
const { contextBridge, ipcRenderer } = require('electron');

const mygo = {
  call: (method, ...args) => ipcRenderer.invoke(method, ...args),
  on: (name, fn) => {
    const listener = (_event, payload) => fn(payload);
    ipcRenderer.on(name, listener);
    return () => ipcRenderer.removeListener(name, listener);
  }
};

const source = fs.readFileSync(path.join(__dirname, '..', '..', 'mygo', 'bridge.js'), 'utf8')
  .replace(/__LIT_PLATFORM__/g, process.platform === 'win32' ? 'windows' : process.platform);
const sandbox = { mygo, atob: globalThis.atob, Uint8Array };
new Function('window', 'atob', 'Uint8Array', source)(sandbox, globalThis.atob, Uint8Array);

// 网页窗格只在 Windows 宿主启用；界面测试要覆盖它，所以这里一律打开
sandbox.pv.capabilities = { webPane: true };

contextBridge.exposeInMainWorld('pv', sandbox.pv);
