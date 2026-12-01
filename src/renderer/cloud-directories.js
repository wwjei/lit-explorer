/* 云目录：连接表单 + 快速访问入口。目录浏览走 app.js 的统一多列导航。 */
(function () {
  'use strict';
  const esc = PV.highlight.escapeAttr;
  const errors = {
    AUTH_REQUIRED: '金山登录已失效，请重新连接',
    CREDENTIAL_STORAGE: '无法更新本机安全凭据，请检查应用数据目录权限后重试',
    KDOCS_PERSONAL_ONLY: '金山连接仅支持 WPS 个人账号，请在浏览器切换账号',
    KDOCS_LINK_UNSUPPORTED: '只能挂载文件夹或团队文档库，请粘贴文件夹链接而不是文档链接',
    KDOCS_FOLDER_ONLY: '这个链接指向文档，不是文件夹；文档请用网页快捷方式打开',
    AUTH_DENIED: '你已拒绝授权，可重新连接', AUTH_EXPIRED: '授权已过期，请重新开始',
    FORBIDDEN: '没有权限访问这个文件夹', NOT_FOUND: '目录或文档已不存在',
    RATE_LIMITED: '服务请求过于频繁，请稍后重试', NETWORK: '无法连接服务，请检查网络后重试',
    TIMEOUT: '请求超时，请重试', OUTSIDE_MOUNT: '该对象不属于当前云目录',
    UNSAFE_URL: '服务返回了不允许打开的链接', BAD_RESPONSE: '服务返回的数据不符合插件约定',
    BAD_REQUEST: '链接或文件夹 ID 无法识别', PROVIDER_ERROR: '云服务拒绝了请求，请核对权限后重试',
    LINK_UNAVAILABLE: '无法获取此文档的在线访问链接，请检查文档权限',
    LIMIT: '目录数据或挂载数量超过上限', BUSY: '请求处理中，请稍后重试'
  };
  const fail = (code) => Object.assign(new Error(errors[code] || code), { code });

  let project = '', epoch = 0, requestId = 0;
  let pendingAttempt = '', authTimer = null, authWake = null;
  let mounts = [], providers = [], hooks = {};
  let releaseWeb = null, menu = null;
  const dialog = document.createElement('dialog');
  dialog.className = 'cloud-dialog';
  document.body.appendChild(dialog);

  function stopAuthWait() { clearTimeout(authTimer); if (authWake) authWake(); authWake = null; }
  async function call(method, args = {}) {
    const response = await pv.directoryCall(method, args);
    if (response.error) throw fail(response.error);
    return response.value;
  }
  function mountOf(id) { return mounts.find((m) => m.id === id) || null; }

  function closeMenu() {
    if (!menu) return;
    const current = menu;
    menu = null;
    current.el.remove();
    if (current.releaseWeb) current.releaseWeb();
    if (current.focus && current.focus.isConnected) current.focus.focus({ preventScroll: true });
  }
  function closeDialog() {
    closeMenu();
    stopAuthWait();
    if (pendingAttempt) { pv.directoryCall('cancel', { attemptId: pendingAttempt }).catch(() => {}); pendingAttempt = ''; }
    requestId++;
    dialog.close();
    dialog.textContent = '';
    if (releaseWeb) releaseWeb();
    releaseWeb = null;
  }
  function showDialog(html) {
    closeMenu();
    dialog.innerHTML = html;
    if (!dialog.open) dialog.showModal();
    if (!releaseWeb && PV.web) releaseWeb = PV.web.acquireOcclusion();
  }
  function message(text) {
    const box = dialog.querySelector('.cloud-message');
    if (box) { box.textContent = text; box.setAttribute('role', 'status'); }
  }
  async function reloadMounts() {
    const seq = epoch;
    const list = await call('mounts');
    if (seq !== epoch) return;
    mounts = list;
    hooks.changed();
  }
  async function setProject(root) {
    const seq = ++epoch;
    project = root;
    mounts = [];
    closeDialog();
    try {
      const [list, plugins] = await Promise.all([call('mounts'), call('providers')]);
      if (seq !== epoch) return;
      mounts = list; providers = plugins; hooks.changed();
    } catch (err) { if (seq === epoch) hooks.toast(err.message); }
  }

  /* ---- 快速访问里的云目录入口：与本地收藏同一套行样式 ---- */
  function rows() {
    return mounts.map((m) => '<div class="row fav-row cloud-fav" data-cloud-mount="' + esc(m.id) + '" role="button" tabindex="0" title="'
      + esc(m.name) + '">' + PV.icons.icon('cloud', 'c-cloud', 14) + '<span class="nm">' + esc(m.name) + '</span>'
      + '<button class="iconbtn cloud-remove" data-cloud-remove="' + esc(m.id) + '" title="移除此云目录" aria-label="移除此云目录">'
      + PV.icons.icon('close', '', 12) + '</button></div>').join('');
  }
  // 团队文档库根的 ID 都是 "0"，必须连同盘 ID 一起比较，否则会把另一个库的快捷项当成同一个。
  // 旧版本保存的挂载没有盘号：同盘的优先，其次才是没有盘号的旧挂载。
  function pinnedMount(node) {
    if (!node || !node.cloud) return null;
    const same = (m) => m.rootId === node.cloud.nodeId;
    return mounts.find((m) => same(m) && (m.scopeId || '') === (node.cloud.scopeId || ''))
      || mounts.find((m) => same(m) && !m.scopeId) || null;
  }
  function isPinned(node) { return !!pinnedMount(node); }

  /* ---- 连接表单：只有一个来源，不再堆授权方式 ---- */
  function connectForm(mount) {
    if (!project) { hooks.toast('请先打开项目'); return; }
    if (pendingAttempt) pv.directoryCall('cancel', { attemptId: pendingAttempt }).catch(() => {});
    pendingAttempt = ''; stopAuthWait();
    requestId++;
    const name = mount ? mount.name : '';
    const rootId = mount ? mount.rootId : '';
    const title = mount ? '重新连接' : '添加金山云文档';
    showDialog('<form class="cloud-connect">'
      + '<div class="cloud-head"><h3>' + esc(title) + '</h3><button type="button" class="iconbtn" data-cloud-close title="关闭" aria-label="关闭">'
      + PV.icons.icon('close', '', 14) + '</button></div>'
      + '<label class="cloud-field">链接或文件夹 ID<input name="rootId" maxlength="4096" autocomplete="off" spellcheck="false" value="' + esc(rootId)
      + '" placeholder="留空浏览“我的文档”，或粘贴文件夹 / 团队文档库链接"></label>'
      + '<label class="cloud-field">名称<input name="name" maxlength="120" autocomplete="off" value="' + esc(name) + '" placeholder="自动使用文件夹名称"></label>'
      + '<p class="cloud-hint">支持个人文档、文件夹和团队文档库，例如 https://365.kdocs.cn/ent/… 。首次连接会在浏览器打开 WPS 授权页，确认一次后即可保持登录。</p>'
      + '<div class="cloud-message" aria-live="polite"></div>'
      + '<div class="cloud-actions"><button class="btn-primary" type="submit">连接</button>'
      + '<label class="cloud-reauth"><input type="checkbox" name="forceLogin">换一个账号</label>'
      + '<button type="button" class="btn-quiet" data-cloud-logout>退出金山登录</button></div>'
      + '</form>');
    const form = dialog.querySelector('form');
    const submit = async (event) => {
      event.preventDefault();
      const button = form.querySelector('[type=submit]');
      if (button.disabled) return;
      const seq = epoch, req = ++requestId;
      pendingAttempt = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
      const input = {
        attemptId: pendingAttempt, id: mount && mount.id, providerId: 'kdocs-skill',
        name: form.elements.name.value.trim(), rootId: form.elements.rootId.value.trim(), token: ''
      };
      button.disabled = true;
      message(mount ? '正在重新连接…' : '正在检查金山登录状态…');
      try {
        let status = await call('kdocsAuthStart', { attemptId: pendingAttempt, forceLogin: form.elements.forceLogin.checked });
        if (seq !== epoch || req !== requestId) return;
        let opened = '';
        while (seq === epoch && req === requestId && status.phase !== 'ready') {
          if (status.url && status.url !== opened) {
            opened = status.url;
            await pv.openExternalUrl(status.url);
          }
          if (seq !== epoch || req !== requestId) return;
          message('请在浏览器中用 WPS 账号确认登录，完成后会自动继续。');
          const box = dialog.querySelector('.cloud-message');
          if (status.url && !box.querySelector('button')) {
            const again = document.createElement('button');
            again.type = 'button'; again.className = 'btn-quiet'; again.textContent = '重新打开授权页';
            again.addEventListener('click', () => pv.openExternalUrl(status.url).catch((err) => message(err.message)));
            box.appendChild(again);
          }
          await new Promise((resolve) => { authWake = resolve; authTimer = setTimeout(resolve, Math.max(1, status.interval || 1) * 1000); });
          authWake = null;
          if (seq !== epoch || req !== requestId) return;
          status = await call('kdocsAuthPoll', { authId: status.authId });
        }
        if (seq !== epoch || req !== requestId) return;
        if (!status.persistent) hooks.toast('系统无法安全保存授权，这次登录只在本次运行有效');
        message('正在读取目录…');
        const connected = await call('connect', input);
        if (pendingAttempt === input.attemptId) pendingAttempt = '';
        if (seq !== epoch || req !== requestId) return;
        await reloadMounts();
        // 等待期间用户可能已经关闭或换开了表单，旧提交不能关掉或打开新的那个。
        if (seq !== epoch || req !== requestId) return;
        closeDialog();
        hooks.opened(mountOf(connected.id) || connected);
      } catch (err) {
        pv.directoryCall('cancel', { attemptId: input.attemptId }).catch(() => {});
        if (pendingAttempt === input.attemptId) pendingAttempt = '';
        if (seq === epoch && req === requestId) { message(err.message); button.disabled = false; }
      }
    };
    form.addEventListener('submit', submit);
    dialog.querySelector('[data-cloud-logout]').addEventListener('click', async (event) => {
      const seq = epoch, req = requestId;
      event.target.disabled = true;
      try {
        await call('kdocsLogout');
        if (seq === epoch && req === requestId) { await reloadMounts(); message('已退出金山登录，下次连接会重新打开授权页'); }
      } catch (err) { if (seq === epoch && req === requestId) message(err.message); }
      finally { if (event.target.isConnected) event.target.disabled = false; }
    });
    form.elements.rootId.focus();
  }

  /* ---- 目录读写：由 app.js 的多列导航调用 ---- */
  async function ensureMount(mountId) {
    const mount = mountOf(mountId);
    if (!mount) throw fail('NOT_FOUND');
    if (mount.connected) return mount;
    await call('connect', { id: mount.id, providerId: mount.providerId, name: mount.name, rootId: mount.rootId });
    await reloadMounts();
    return mountOf(mountId) || mount;
  }
  function toNode(mountId, entry) {
    const isDir = entry.kind === 'directory';
    return {
      name: entry.name,
      path: 'cloud://' + mountId + '/' + entry.id,
      isDir,
      kind: isDir ? 'folder' : 'file',
      modifiedAt: entry.modifiedAt || '',
      cloud: {
        mountId, nodeId: entry.id, scopeId: entry.scopeId || '',
        type: entry.type || '', linkId: entry.linkId || ''
      },
      cloudMountId: mountId,
      cloudNodeId: entry.id
    };
  }
  /** 只读入一页；下一页由 app.js 在滚动到底时用 nextCursor 继续。 */
  async function listChildren(mountId, nodeId, refresh = false, cursor = '') {
    const mount = await ensureMount(mountId);
    const result = await call('list', { mountId: mount.id, nodeId, cursor: typeof cursor === 'string' ? cursor : '', refresh: refresh === true });
    const seen = new Set();
    const entries = [];
    for (const entry of result.entries) {
      if (seen.has(entry.id)) continue;
      seen.add(entry.id);
      entries.push(toNode(mount.id, entry));
    }
    return { directory: result.directory, entries, nextCursor: result.nextCursor || '' };
  }
  async function resolve(mountId, nodeId) {
    return call('open', { mountId, nodeId });
  }
  async function togglePin(node) {
    if (!node || !node.cloud) return false;
    const existing = pinnedMount(node);
    if (existing) {
      await call('remove', { mountId: existing.id });
      await reloadMounts();
      return false;
    }
    await call('pin', { mountId: node.cloud.mountId, nodeId: node.cloud.nodeId });
    await reloadMounts();
    return true;
  }
  function menuAt(event, entries, focus) {
    closeMenu();
    const el = document.createElement('div');
    el.className = 'cloud-context-menu';
    el.setAttribute('role', 'menu');
    for (const [label, run] of entries) {
      const button = document.createElement('button');
      button.type = 'button'; button.className = 'btn-quiet'; button.setAttribute('role', 'menuitem');
      button.textContent = label;
      button.addEventListener('click', () => { closeMenu(); run().catch((err) => hooks.toast(err.message)); });
      el.appendChild(button);
    }
    (dialog.open ? dialog : document.body).appendChild(el);
    const rect = el.getBoundingClientRect();
    el.style.left = Math.max(8, Math.min(event.clientX, innerWidth - rect.width - 8)) + 'px';
    el.style.top = Math.max(8, Math.min(event.clientY, innerHeight - rect.height - 8)) + 'px';
    menu = { el, focus, releaseWeb: PV.web ? PV.web.acquireOcclusion() : null };
    el.querySelector('button').focus({ preventScroll: true });
  }
  function openRowMenu(node, event) {
    if (!node || !node.cloud) return;
    event.preventDefault();
    event.stopPropagation();
    if (node.isDir) {
      menuAt(event, [
        [isPinned(node) ? '从快速访问移除' : '加入快速访问', () => togglePin(node)],
        ['刷新此文件夹', async () => {
          await call('list', { mountId: node.cloud.mountId, nodeId: node.cloud.nodeId, cursor: '', refresh: true });
          hooks.refreshNode(node);
        }]
      ], event.target);
      return;
    }
    const entries = [['在云文档打开', async () => {
      const link = await resolve(node.cloud.mountId, node.cloud.nodeId);
      const opened = await pv.openExternalUrl(link.url);
      if (!opened || !opened.ok) throw new Error('无法打开这个链接');
    }]];
    if (node.cloud.type === 'shortcut' && node.cloud.linkId) {
      entries.push(['在 Wiki 打开', async () => {
        const link = await resolve(node.cloud.mountId, node.cloud.nodeId);
        if (!link.wikiUrl) throw new Error('这个条目没有 Wiki 地址');
        const opened = await pv.openExternalUrl(link.wikiUrl);
        if (!opened || !opened.ok) throw new Error('无法打开 Wiki 链接');
      }]);
    }
    menuAt(event, entries, event.target);
  }
  function openMountMenu(mount, event) {
    if (!mount) return;
    menuAt(event, [
      ['刷新此目录', async () => {
        await call('list', { mountId: mount.id, nodeId: mount.rootId, cursor: '', refresh: true });
        hooks.refreshMount(mount);
      }],
      ['删除此云目录', async () => {
        await call('remove', { mountId: mount.id });
        hooks.removed(mount.id);
        await reloadMounts();
      }]
    ], event.target);
  }

  document.addEventListener('click', (event) => {
    const target = event.target.closest('[data-cloud-add],[data-cloud-mount],[data-cloud-remove],[data-cloud-close]');
    if (!target) return;
    const run = async () => {
      if (target.hasAttribute('data-cloud-close')) { closeDialog(); return; }
      if (target.hasAttribute('data-cloud-add')) { connectForm(); return; }
      if (target.hasAttribute('data-cloud-remove')) {
        const mountId = target.dataset.cloudRemove;
        await call('remove', { mountId });
        hooks.removed(mountId);
        await reloadMounts();
        return;
      }
      if (target.hasAttribute('data-cloud-mount')) {
        const mount = mountOf(target.dataset.cloudMount);
        if (mount) await hooks.openMount(mount);
      }
    };
    run().catch((err) => hooks.toast(err.message));
  });
  document.addEventListener('keydown', (event) => {
    const row = event.target.closest('[data-cloud-mount]');
    if (row && !event.target.closest('button') && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault(); event.stopImmediatePropagation(); row.click();
    }
  });
  document.addEventListener('contextmenu', (event) => {
    const row = event.target.closest('[data-cloud-mount]');
    if (!row) return;
    event.preventDefault();
    event.stopPropagation();
    openMountMenu(mountOf(row.dataset.cloudMount), event);
  }, true);
  document.addEventListener('pointerdown', (event) => {
    if (menu && !menu.el.contains(event.target)) closeMenu();
  }, true);
  document.addEventListener('keydown', (event) => {
    if (menu && event.key === 'Escape') { event.preventDefault(); event.stopImmediatePropagation(); closeMenu(); }
  }, true);
  document.addEventListener('scroll', closeMenu, true);
  window.addEventListener('resize', closeMenu);

  dialog.addEventListener('cancel', (event) => { event.preventDefault(); closeDialog(); });
  dialog.addEventListener('keydown', (event) => event.stopPropagation());

  PV.cloud = {
    init: (options) => { hooks = options; },
    setProject,
    rows,
    connectForm,
    reconnect: (mountId) => { const mount = mountOf(mountId); if (mount) connectForm(mount); },
    openMount: ensureMount,
    listChildren,
    resolve,
    isPinned,
    togglePin,
    openRowMenu,
    isActive: () => dialog.open,
    close: closeDialog
  };
})();
