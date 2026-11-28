'use strict';

/**
 * Electron 界面测试里 window.pv 背后的内存应答。
 *
 * 通道名就是 Go 宿主的 App 方法名（'App.List'），方法与参数个数以
 * src/shared/bridge-contract.json 为准。应答形状必须与 Go 宿主一致：
 * mygo/ipc_fixtures_test.go 用 test/fixtures/ipc/*.json 逐项核对真实 App 的输出。
 * 路径授权、版本冲突、保存边界等宿主规则只在 Go 测试里验证，这里不模拟。
 */

const path = require('node:path');
const contract = require(path.join(__dirname, '..', '..', 'src', 'shared', 'bridge-contract.json'));

const READ_ONLY = new Set(['mounts', 'providers', 'list', 'details', 'open']);

/** 每个契约方法的默认应答，键是 pv 方法名 */
const defaults = {
  pickFolder: () => ({ canceled: true }),
  openRoot: () => ({ error: 'NOT_OFFERED' }),
  getSampleRoot: () => '',
  pickProjectIcon: () => ({ canceled: true }),
  list: () => ({ entries: [] }),
  directoryCall: (_event, method) => ({ value: method === 'mounts' || method === 'providers' ? [] : true }),
  referenceDirs: () => [],
  addReferenceDir: () => ({ canceled: true }),
  removeReferenceDir: () => ({ dirs: [] }),
  read: () => ({ error: 'ENOENT' }),
  readBytes: () => ({ error: 'ENOENT' }),
  // 预览变更监测每 5 s 会 stat 一次当前预览；默认总是同一版本
  stat: () => ({ size: 0, mtime: 0 }),
  previewUrl: () => ({ error: 'ENOENT' }),
  resolveImages: () => ({ items: [] }),
  writeSvg: () => ({ ok: true, size: 0, mtime: 0 }),
  openPath: () => ({ ok: true }),
  reveal: () => ({ ok: true }),
  copyText: () => ({ ok: true }),
  openContextMenu: () => ({ ok: true }),
  openAppMenu: () => ({ ok: true }),
  webSync: () => ({ ok: true }),
  webReload: () => ({ ok: true }),
  openExternalUrl: () => ({ ok: true }),
  minimize: () => undefined,
  toggleMaximize: () => undefined,
  closeWindow: () => undefined,
  isMaximized: () => false,
  getState: () => ({}),
  setState: () => ({})
};

/** pv 方法名对应的 IPC 通道 */
function channel(name) {
  const spec = contract.methods[name];
  if (!spec) throw new Error('契约里没有 pv.' + name);
  return 'App.' + spec.go;
}

/** 注册（或还原）默认应答；names 缺省时注册全部 */
function install(ipcMain, names) {
  for (const name of names || Object.keys(defaults)) {
    ipcMain.removeHandler(channel(name));
    ipcMain.handle(channel(name), (_event, ...args) => defaults[name](_event, ...args));
  }
}

/** 换掉一个方法的应答：handle(ipcMain, 'list', fn) */
function handle(ipcMain, name, fn) {
  ipcMain.removeHandler(channel(name));
  ipcMain.handle(channel(name), fn);
}

function sameValue(a, b) {
  return JSON.stringify(a) === JSON.stringify(b);
}

function substitute(value, subst) {
  if (typeof value === 'string') {
    let out = value;
    for (const [from, to] of Object.entries(subst)) out = out.split(from).join(to);
    return out;
  }
  if (Array.isArray(value)) return value.map((v) => substitute(v, subst));
  if (value && typeof value === 'object') {
    return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, substitute(v, subst)]));
  }
  return value;
}

/**
 * 按录制好的宿主交互（test/fixtures/ipc/*.json）应答，让云目录等流程不依赖任何宿主实现。
 *
 * 录制里改变状态的调用（connect、authStart、remove、AddReferenceDir……）与 marker 是「事件」，
 * 每个事件把宿主状态推进一版；只读调用（mounts、providers、list、details、open、ReferenceDirs）
 * 取当前版本里最近一次同参数的录制结果。事件按顺序消费，超出录制次数时重复最后一次
 * （轮询次数不固定）。对不上任何录制的调用返回 STUB_UNMATCHED 并记入 calls。
 */
function replay(ipcMain, steps, options) {
  const subst = Object.assign({ $attempt: 'attempt-1' }, (options && options.subst) || {});
  const recorded = steps.map((s) => substitute(s, subst));
  const isReadOnly = (step) => !step.marker && step.call === 'App.ReferenceDirs'
    || (step.call === 'App.DirectoryCall' && READ_ONLY.has(step.method));
  // marker 是录制时测试直接对宿主做的、不经过 IPC 的动作；回放时由测试用 mark() 触发
  // version[i]：录制到第 i 步时宿主已经历的事件数
  const version = [];
  const ordinal = [];
  let events = 0;
  recorded.forEach((step, i) => {
    version[i] = events;
    if (!isReadOnly(step)) { ordinal[i] = events; events++; }
  });
  const calls = [];
  const consumed = new Set();
  let current = 0;

  const matches = (step, call, method, args) => {
    if (step.call !== call || (step.method || '') !== (method || '')) return false;
    if (Array.isArray(step.args)) return sameValue(step.args, args);
    const want = step.args || {};
    return Object.keys(want).every((k) => sameValue(want[k], args && args[k]));
  };

  function answer(call, method, args) {
    const probe = { call, method };
    let index = -1;
    if (isReadOnly(probe)) {
      for (let i = recorded.length - 1; i >= 0; i--) {
        if (version[i] <= current && isReadOnly(recorded[i]) && matches(recorded[i], call, method, args)
          && (index < 0 || version[i] > version[index])) index = i;
      }
      for (let i = 0; i < recorded.length && index < 0; i++) {
        if (isReadOnly(recorded[i]) && matches(recorded[i], call, method, args)) index = i;
      }
    } else {
      for (let i = 0; i < recorded.length && index < 0; i++) {
        if (!consumed.has(i) && !isReadOnly(recorded[i]) && matches(recorded[i], call, method, args)) index = i;
      }
      if (index < 0) {
        for (let i = recorded.length - 1; i >= 0 && index < 0; i--) {
          if (consumed.has(i) && matches(recorded[i], call, method, args)) index = i;
        }
      }
      if (index >= 0) {
        consumed.add(index);
        current = Math.max(current, ordinal[index] + 1);
      }
    }
    calls.push({ call, method, args, matched: index >= 0 });
    if (process.env.STUB_TRACE) console.log('    stub', call, method || '', JSON.stringify(args), '->', index);
    if (index < 0) return { error: 'STUB_UNMATCHED', message: call + ' ' + (method || '') + ' ' + JSON.stringify(args) };
    return JSON.parse(JSON.stringify(recorded[index].res));
  }

  function mark(name) {
    const index = recorded.findIndex((s) => s.marker === name);
    if (index < 0) throw new Error('录制里没有标记 ' + name);
    consumed.add(index);
    current = Math.max(current, ordinal[index] + 1);
  }

  const names = new Set(recorded.filter((s) => s.call).map((s) => s.call));
  for (const call of names) {
    ipcMain.removeHandler(call);
    ipcMain.handle(call, (_event, ...args) => {
      if (call === 'App.DirectoryCall') return answer(call, args[0], args[1] || {});
      return answer(call, '', args);
    });
  }
  return {
    calls,
    mark,
    unmatched: () => calls.filter((c) => !c.matched),
    names: [...names]
  };
}

module.exports = { defaults, channel, install, handle, replay };
