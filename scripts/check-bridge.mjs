/**
 * 检查 window.pv 的各份实现有没有与契约脱节。
 *
 * 契约是 src/shared/bridge-contract.json。下面三处必须与它一致：
 *   1. mygo/bridge.js：原生宿主真正暴露给页面的方法与事件。
 *      Go 侧（App 导出方法、pv:* 事件）由 mygo/bridge_contract_test.go 核对。
 *   2. src/renderer/*.js 里出现的 pv.xxx：界面不能调用契约之外的东西。
 *   3. test/stub/：Electron 界面测试用的桩，预加载脚本直接运行 mygo/bridge.js，
 *      默认处理函数必须与契约的方法一一对应。
 *
 * 用法：npm run check:bridge
 */

import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const read = (name) => fs.readFileSync(path.join(root, name), 'utf8');
const contract = JSON.parse(read('src/shared/bridge-contract.json'));
const errors = [];

const methods = contract.methods;
const events = contract.events;
const values = new Set(contract.values);
const known = new Set([...Object.keys(methods), ...Object.keys(events), ...values]);

/* ---- 1. bridge.js ---- */
const bridge = read('mygo/bridge.js');
const bridgeMethods = {};
const bridgeEvents = {};
const MEMBER_RE = /(\w+): function \(([^)]*)\) \{\s*return (call|on)\('(?:App\.)?([\w:-]+)'/g;
for (const m of bridge.matchAll(MEMBER_RE)) {
  const [, name, params, kind, target] = m;
  if (kind === 'call') {
    bridgeMethods[name] = { go: target, args: params.split(',').filter((s) => s.trim()).length };
  } else {
    bridgeEvents[name] = target;
  }
}
for (const name of values) {
  if (!new RegExp('\\b' + name + ':').test(bridge)) errors.push('bridge.js 缺少值 ' + name);
}
for (const [name, spec] of Object.entries(methods)) {
  const got = bridgeMethods[name];
  if (!got) errors.push('bridge.js 缺少方法 ' + name);
  else if (got.go !== spec.go || got.args !== spec.args) {
    errors.push('bridge.js 的 ' + name + ' 是 App.' + got.go + '/' + got.args + ' 个参数，契约是 App.' + spec.go + '/' + spec.args);
  }
}
for (const name of Object.keys(bridgeMethods)) {
  if (!methods[name]) errors.push('bridge.js 多出契约里没有的方法 ' + name);
}
for (const [name, event] of Object.entries(events)) {
  if (bridgeEvents[name] !== event) errors.push('bridge.js 的事件 ' + name + ' 应为 ' + event + '，实际 ' + bridgeEvents[name]);
}
for (const name of Object.keys(bridgeEvents)) {
  if (!events[name]) errors.push('bridge.js 多出契约里没有的事件 ' + name);
}

/* ---- 2. 渲染层的用法 ---- */
function walkJs(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name === 'vendor') continue;
    const abs = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walkJs(abs));
    else if (entry.isFile() && entry.name.endsWith('.js')) out.push(abs);
  }
  return out;
}
const used = new Set();
for (const abs of walkJs(path.join(root, 'src/renderer'))) {
  const text = fs.readFileSync(abs, 'utf8');
  for (const m of text.matchAll(/(?<![\w.])(?:window\.)?pv\.(\w+)/g)) {
    used.add(m[1]);
    if (!known.has(m[1])) errors.push(path.relative(root, abs).replace(/\\/g, '/') + ' 使用了契约里没有的 pv.' + m[1]);
  }
}
for (const name of [...Object.keys(methods), ...Object.keys(events)]) {
  if (!used.has(name)) errors.push('契约里的 ' + name + ' 没有任何界面代码使用，应从契约、bridge.js 与 Go App 一起删除');
}

/* ---- 3. 测试桩 ---- */
const stubPreload = read('test/stub/preload.js');
if (!stubPreload.includes("'bridge.js'")) errors.push('test/stub/preload.js 必须直接运行 mygo/bridge.js，而不是另写一份 window.pv');
const require = createRequire(import.meta.url);
const handlers = require(path.join(root, 'test/stub/handlers.js'));
for (const name of Object.keys(handlers.defaults)) {
  if (!methods[name]) errors.push('test/stub/handlers.js 的默认处理函数 ' + name + ' 不在契约里');
}
for (const name of Object.keys(methods)) {
  if (!handlers.defaults[name]) errors.push('test/stub/handlers.js 缺少 ' + name + ' 的默认处理函数');
}

if (errors.length) {
  console.error('桥接契约检查失败：');
  for (const e of errors) console.error('  - ' + e);
  process.exit(1);
}
console.log('桥接契约检查通过：' + Object.keys(methods).length + ' 个方法，' + Object.keys(events).length + ' 个事件。');
