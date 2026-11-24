'use strict';

const { randomUUID } = require('node:crypto');
const catalog = require('../../src/shared/directory-providers.json');
const DIRECTORY_CACHE_MS = 48 * 60 * 60 * 1000;
const get = (object, path) => String(path || '').split('.').reduce((v, k) => v && v[k], object);
const fail = (code) => Object.assign(new Error(code), { code });
const text = (v, max = 256) => typeof v === 'string' && v.length <= max && !/[\x00-\x1f\x7f]/.test(v) ? v : '';
const remoteID = (v) => text(v) && v !== '.' && v !== '..' && !/[\/\\\s?#]/.test(v) ? v : '';
const id = (v) => /^[A-Za-z0-9_-]{1,256}$/.test(v || '') ? v : '';

// 只从应用自带的清单注册插件；页面不能注册 API 域名或请求模板。
// 当前唯一的读取链路是金山云文档，飞书支持已移除。
function providers(manifest = catalog) {
  if (manifest.apiVersion !== 1 || !Array.isArray(manifest.providers)) throw fail('PLUGIN_VERSION');
  const registry = new Map();
  for (const p of manifest.providers) {
    if (p.transport !== 'kdocs-skill' || p.id !== 'kdocs-skill' || registry.has(p.id) || p.root?.kind !== 'directory'
      || p.list?.operation !== 'list' || p.details?.operation !== 'details' || p.documentLink?.operation !== 'open'
      || (p.library && p.library.operation !== 'library') || !p.documentHosts?.length) throw fail('PLUGIN_MANIFEST');
    registry.set(p.id, p);
  }
  return registry;
}
function safeDocumentUrl(raw, provider) {
  if (!text(raw, 4096)) throw fail('UNSAFE_URL');
  let url;
  try { url = new URL(raw); } catch { throw fail('UNSAFE_URL'); }
  if (url.protocol !== 'https:' || url.username || url.password || (url.port && url.port !== '443')
    || !provider.documentHosts.some((host) => url.hostname === host || url.hostname.endsWith('.' + host))) throw fail('UNSAFE_URL');
  return url.toString();
}
function normalize(raw, provider, fields) {
  const node = {};
  for (const [key, field] of Object.entries(fields)) {
    const value = field.startsWith('=') ? field.slice(1) : get(raw, field);
    node[key] = key === 'modifiedAt' && Number.isFinite(value) ? String(value) : key === 'hasChildren' && typeof value === 'boolean' ? value : text(value, key === 'url' ? 4096 : 256);
  }
  if (!remoteID(node.id) || !remoteID(node.type) || !node.name) throw fail('BAD_RESPONSE');
  for (const key of ['scopeId', 'documentId', 'documentType', 'linkId']) if (node[key] && !remoteID(node[key])) throw fail('BAD_RESPONSE');
  node.kind = node.type === provider.directoryType && node.hasChildren !== false ? 'directory' : 'document';
  // 不把 API 返回的任意链接直接交给网页视图。
  if (node.url) node.url = safeDocumentUrl(node.url, provider);
  return node;
}

function rootConfig(provider, raw) {
  let rootId = raw || provider.root.defaultId, scopeId = '', linkId = '';
  const rootType = provider.root.defaultType;
  if (/^https:/i.test(raw || '')) {
    const url = new URL(safeDocumentUrl(raw, provider));
    const segments = url.pathname.split('/').filter(Boolean).map((part) => {
      try { return decodeURIComponent(part); } catch { throw fail('BAD_REQUEST'); }
    });
    if (segments[0] === 'ent' && segments.length >= 3) {
      // https://365.kdocs.cn/ent/<company>/<drive>[/<folder>]
      scopeId = segments[2];
      rootId = segments[3] || '0';
    } else if (segments[0] === 'l' && segments.length >= 2) {
      // 分享链接：交给 get_file_info 用 link_id 解析实体。
      rootId = linkId = segments[1];
    } else {
      throw fail('KDOCS_LINK_UNSUPPORTED');
    }
  }
  if (!remoteID(rootId) || (scopeId && !remoteID(scopeId)) || !remoteID(rootType)) throw fail('BAD_REQUEST');
  return { rootId, rootType, scopeId, linkId };
}

function createDirectoryPlugins({ store, fetch: fetcher = globalThis.fetch, manifest = catalog, authNow, cacheNow = Date.now, kdocsCredentials, kdocs: injectedPlugin }) {
  const registry = providers(manifest);
  const kdocs = injectedPlugin || require('./kdocs-plugin').createKdocsPlugin({ credentials: kdocsCredentials, fetch: fetcher, now: authNow });
  let project = '';
  let generation = 0;
  let saved = [];
  const sessions = new Map();
  const connecting = new Set();
  let mutations = Promise.resolve();
  const key = (p) => process.platform === 'win32' ? p.toLowerCase() : p;
  function disconnectAll() { kdocs.clear(); for (const s of [...sessions.values(), ...connecting]) s.abort.abort(); sessions.clear(); connecting.clear(); }
  function activate(root) { disconnectAll(); project = root; generation++; saved = []; }
  async function mounts() {
    const root = project, seq = generation;
    const state = await store.load();
    if (seq !== generation) throw fail('SUPERSEDED');
    const list = state.directoryMounts && state.directoryMounts[key(root)];
    saved = (Array.isArray(list) ? list : []).filter((m) => m && id(m.id) && registry.has(m.providerId) && remoteID(m.rootId) && text(m.name)).slice(0, 32);
    return saved.map((m) => ({ ...m, rootKind: registry.get(m.providerId).root.kind, connected: sessions.has(m.id) }));
  }
  async function persist(next) {
    const root = project, seq = generation;
    const state = await store.load();
    if (seq !== generation) throw fail('SUPERSEDED');
    await store.patch({ directoryMounts: { ...(state.directoryMounts || {}), [key(root)]: next } });
    if (seq === generation) saved = next;
  }
  function mutate(fn) { const job = mutations.then(fn); mutations = job.catch(() => {}); return job; }
  function session(mountId) {
    const s = sessions.get(mountId);
    if (!s) throw fail('AUTH_REQUIRED');
    return s;
  }
  function nodeFor(s, nodeId) {
    const node = s.nodes.get(nodeId);
    if (!node) throw fail('OUTSIDE_MOUNT');
    return node;
  }
  async function request(s, op, node, cursor = '') {
    if (s.abort.signal.aborted) throw fail('SUPERSEDED');
    if (s.pending >= 4) throw fail('BUSY');
    s.pending++;
    try { return await kdocs.invoke(op.operation, node, cursor, s.abort.signal, s.kdocsIdentity); }
    catch (err) {
      if (err.code === 'AUTH_REQUIRED') { s.abort.abort(); for (const [key, value] of sessions) if (value === s) sessions.delete(key); }
      throw err;
    } finally { s.pending--; }
  }
  async function page(s, nodeId, cursor = '', refresh = false) {
    const node = nodeFor(s, nodeId);
    if (node.kind !== 'directory' || !text(cursor, 2048)) {
      if (node.kind !== 'directory' || cursor !== '') throw fail('BAD_REQUEST');
    }
    if (cursor && !(s.cursors.get(nodeId) || new Set()).has(cursor)) throw fail('OUTSIDE_MOUNT');
    if (refresh && !cursor) {
      s.pageVersions.set(nodeId, (s.pageVersions.get(nodeId) || 0) + 1);
      for (const [key, cached] of s.cache) if (cached.value.directory.id === nodeId) s.cache.delete(key);
      s.cursors.delete(nodeId);
    }
    const version = s.pageVersions.get(nodeId) || 0;
    const cacheKey = JSON.stringify([nodeId, cursor]);
    const cached = s.cache.get(cacheKey);
    if (!refresh && cached && cached.until > cacheNow()) return cached.value;
    const body = await request(s, s.provider.list, node, cursor);
    if (s.abort.signal.aborted || version !== (s.pageVersions.get(nodeId) || 0)) throw fail('SUPERSEDED');
    const raw = get(body, s.provider.list.entries);
    if (!Array.isArray(raw) || raw.length > 200) throw fail('BAD_RESPONSE');
    const entries = raw.map((entry) => normalize(entry, s.provider, s.provider.list.fields));
    const more = get(body, s.provider.list.hasMore);
    const nextCursor = more ? text(get(body, s.provider.list.cursor), 2048) : '';
    if (more && !nextCursor) throw fail('BAD_RESPONSE');
    if (nextCursor && nextCursor === cursor) throw fail('BAD_RESPONSE');
    if (s.nodes.size + entries.length > 10000) throw fail('LIMIT');
    entries.forEach((entry) => s.nodes.set(entry.id, entry));
    if (nextCursor) { if (!s.cursors.has(nodeId)) s.cursors.set(nodeId, new Set()); s.cursors.get(nodeId).add(nextCursor); }
    const value = { directory: node, entries, nextCursor };
    if (s.cache.size >= 128 && !s.cache.has(cacheKey)) s.cache.delete(s.cache.keys().next().value);
    s.cache.set(cacheKey, { until: cacheNow() + DIRECTORY_CACHE_MS, value });
    return value;
  }
  async function connect(input, expectedGeneration = generation) {
    const seq = generation;
    if (expectedGeneration !== seq) throw fail('SUPERSEDED');
    if (!project) throw fail('NO_WORKSPACE');
    await mounts();
    if (seq !== generation) throw fail('SUPERSEDED');
    const previous = input.id && saved.find((m) => m.id === input.id);
    if (input.id && !previous) throw fail('NOT_FOUND');
    const provider = registry.get(previous ? previous.providerId : input.providerId);
    if (!provider || input.token || input.authId) throw fail('BAD_REQUEST');
    const config = previous || { id: randomUUID(), providerId: input.providerId,
      ...rootConfig(provider, input.rootId), name: text(input.name) || '云文档',
      ...(text(input.scopeId) ? { scopeId: text(input.scopeId) } : {}) };
    if (!previous && saved.length >= 32) throw fail('LIMIT');
    let root = { id: config.rootId, name: config.name, type: config.rootType || provider.root.defaultType, kind: provider.root.kind, scopeId: config.scopeId || '', linkId: config.linkId || '' };
    const s = { provider, attemptId: text(input.attemptId, 128), nodes: new Map([[root.id, root]]), cache: new Map(), pageVersions: new Map(), cursors: new Map(), abort: new AbortController(), pending: 0 };
    // 先验证凭据和根目录，成功才保存挂载；失败不覆盖已有连接。
    connecting.add(s);
    try {
      await kdocs.ensure(s.abort.signal);
      s.kdocsIdentity = await kdocs.identity(s.abort.signal);
      if (root.id === '0') {
        // 团队文档库根：没有文件夹实体，用盘 ID 直接列根目录。
        try {
          const body = await kdocs.invoke('library', root, '', s.abort.signal, s.kdocsIdentity);
          const name = text(get(body, 'data.drive.name'));
          if (name && (!config.name || config.name === '云文档')) { config.name = name; root.name = name; }
        } catch { /* 名称只是展示，失败不阻止挂载 */ }
        s.nodes.set(root.id, root);
      } else if (root.id !== provider.root.defaultId) {
        const body = await request(s, provider.details, root);
        const resolved = normalize(get(body, provider.details.entries)?.[0], provider, provider.details.fields);
        if (resolved.kind !== 'directory') throw fail('KDOCS_FOLDER_ONLY');
        if (!resolved.scopeId) resolved.scopeId = root.scopeId;
        // 链接里的数字 ID 与接口真实 ID 可能不同，采用解析后的实体。
        s.nodes.delete(root.id);
        root = { ...resolved, name: (!config.name || config.name === '云文档') ? resolved.name : config.name };
        if (!config.name || config.name === '云文档') config.name = resolved.name;
        config.rootId = root.id;
        if (root.scopeId) config.scopeId = root.scopeId;
        s.nodes.set(root.id, root);
      }
      await page(s, root.id);
      // 用户没填名称且服务端也没给出目录名时，退回插件显示名。
      if (!previous && config.name === '云文档') config.name = provider.name;
      return await mutate(async () => {
        if (seq !== generation) throw fail('SUPERSEDED');
        if (previous && !saved.some((m) => m.id === previous.id)) throw fail('NOT_FOUND');
        if (!previous && saved.length >= 32) throw fail('LIMIT');
        const next = previous ? saved.slice() : [...saved, config];
        await persist(next);
        if (seq !== generation) throw fail('SUPERSEDED');
        const old = sessions.get(config.id);
        if (old) old.abort.abort();
        sessions.set(config.id, s);
        return { ...config, rootKind: provider.root.kind, connected: true };
      });
    } catch (err) { s.abort.abort(); throw err; }
    finally { connecting.delete(s); }
  }
  async function details(mountId, nodeId) {
    const s = session(mountId), node = nodeFor(s, nodeId);
    if (node.id === s.provider.root.defaultId || node.id === '0') return { ...node };
    const body = await request(s, s.provider.details, node);
    const detail = normalize(get(body, s.provider.details.entries)?.[0], s.provider, s.provider.details.fields);
    if (detail.id !== node.id || detail.kind !== node.kind) throw fail('BAD_RESPONSE');
    return detail;
  }
  async function remove(mountId) {
    const seq = generation;
    return mutate(async () => {
      if (seq !== generation) throw fail('SUPERSEDED');
      await mounts();
      await persist(saved.filter((m) => m.id !== mountId));
      if (seq !== generation) throw fail('SUPERSEDED');
      const s = sessions.get(mountId); if (s) s.abort.abort(); sessions.delete(mountId);
    });
  }
  return {
    activate, mounts, connect, details, remove,
    kdocsAuthStart: (input) => {
      if (!project) throw fail('NO_WORKSPACE');
      if (input.forceLogin) for (const [key,s] of sessions) if (s.provider.transport === 'kdocs-skill') { s.abort.abort(); sessions.delete(key); }
      return kdocs.start(input);
    },
    kdocsAuthPoll: (input) => kdocs.poll(input.authId),
    kdocsLogout: async () => {
      for (const [key,s] of sessions) if (s.provider.transport === 'kdocs-skill') { s.abort.abort(); sessions.delete(key); }
      for (const s of connecting) if (s.provider.transport === 'kdocs-skill') s.abort.abort();
      return kdocs.logout();
    },
    pin: async (mountId, nodeId) => {
      const s = session(mountId), node = nodeFor(s, nodeId);
      if (node.kind !== 'directory') throw fail('BAD_REQUEST');
      const seq = generation;
      await mounts();
      if (seq !== generation || s.abort.signal.aborted) throw fail('SUPERSEDED');
      const previous = saved.find((m) => m.providerId === s.provider.id && m.rootId === node.id);
      return connect({ id: previous?.id, providerId: s.provider.id, rootId: node.id, scopeId: node.scopeId || '', name: node.name }, seq);
    },
    cancel: (attemptId) => { kdocs.cancel(attemptId); for (const s of connecting) if (s.attemptId === attemptId) s.abort.abort(); return true; },
    providers: () => [...registry.values()].map(({ id, name, version, root, inputHint }) => ({ id, name, version, rootKind: root.kind, defaultRootId: root.defaultId || '', kdocsAuth: true, inputHint, apiVersion: 1 })),
    list: (mountId, nodeId, cursor, refresh) => page(session(mountId), nodeId, cursor, refresh),
    open: async (mountId, nodeId) => {
      const s = session(mountId), node = nodeFor(s, nodeId);
      if (node.kind !== 'document' && !node.documentId) throw fail('BAD_REQUEST');
      const op = s.provider.documentLink;
      if (!op) throw fail('LINK_UNAVAILABLE');
      const body = await request(s, op, node);
      const url = get(body, op.url);
      if (!url) throw fail('LINK_UNAVAILABLE');
      const result = { name: text(get(body, op.name)) || node.name, url: safeDocumentUrl(url, s.provider) };
      // 快捷方式优先用实际文档的 link_id；解析失败时才回退到快捷方式自身。
      if (node.type === 'shortcut') {
        const linkId = text(get(body, 'data.link_id')) || node.linkId;
        if (linkId) {
          try { result.wikiUrl = safeDocumentUrl(`https://www.kdocs.cn/wiki/l/0l${linkId}`, s.provider); } catch {}
        }
      }
      return result;
    }
  };
}
// 单一桥接分派口，Electron IPC 与契约测试复用；不暴露通用 HTTP 请求。
async function invokeDirectoryPlugin(service, method, args = {}) {
  try {
    let value;
    if (method === 'providers') value = service.providers();
    else if (method === 'mounts') value = await service.mounts();
    else if (method === 'kdocsAuthStart') value = await service.kdocsAuthStart(args);
    else if (method === 'kdocsAuthPoll') value = await service.kdocsAuthPoll(args);
    else if (method === 'kdocsLogout') value = await service.kdocsLogout();
    else if (method === 'connect') value = await service.connect(args);
    else if (method === 'cancel') value = service.cancel(args.attemptId);
    else if (method === 'list') value = await service.list(args.mountId, args.nodeId, args.cursor || '', args.refresh === true);
    else if (method === 'details') value = await service.details(args.mountId, args.nodeId);
    else if (method === 'open') value = await service.open(args.mountId, args.nodeId);
    else if (method === 'pin') value = await service.pin(args.mountId, args.nodeId);
    else if (method === 'remove') { await service.remove(args.mountId); value = true; }
    else return { error: 'BAD_REQUEST' };
    return { value };
  } catch (err) { return { error: /^[A-Z_]+$/.test(err.code || '') ? err.code : 'BAD_REQUEST' }; }
}
module.exports = { createDirectoryPlugins, invokeDirectoryPlugin, providers, safeDocumentUrl };
