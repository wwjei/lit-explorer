'use strict';

/**
 * 需要 Electron 的界面用例。Electron 只是一个 DOM 测试台：宿主是 test/stub 里的
 * 内存桩，window.pv 由产品用的 mygo/bridge.js 生成，通道名就是 Go 宿主的 App 方法名。
 * 路径授权、pv:// 边界、SVG 保存冲突、工作区切换、云目录鉴权与缓存等宿主规则
 * 由 mygo/*_test.go 验证，这里只验证界面拿到这些结果后的行为。
 * 段内等待一律等界面真的进入预期状态，不用固定 sleep 凑时间；
 * 迭代时用 --only 挑相关的那一段跑，别整跑。
 *
 *   S1     不可信 docx 不执行脚本（altChunk / 超链接）
 *   C1     加载完成前固定，固定列不能停在加载态
 *   C2     旧文档解析失败不覆盖新文件的预览
 *   C3     高亮 Worker 并发初始化不丢语言
 *   C4     重新读取时晚到的旧响应不能覆盖新内容
 *   M1     Markdown 图片：宿主解析出的地址渲染，越界与缺失落成占位
 *   M2     Markdown 元数据、正文铺满列宽与本地链接导航
 *   M3     Markdown 图片点击弹出浮层大图预览、缩放、切换与关闭
 *   R2     外部参考目录快捷访问、预览与移除（回放 r2 录制）
 *   R3     快速访问目录在项目根右侧打开，home 回项目根
 *   D1–D4  云目录：多列导航与快捷方式、分页、连接授权、右键刷新（回放 d5/d6/d3/d4 录制）
 *   R1     全局刷新只重读变化的预览
 *   F1     预览内查找（命中、切到不支持查找的列时自动关、固定时跟过去）
 *   F2     代码块异步高亮后查找命中不丢
 *   P1     图片列（连续预览列出同目录图片、缩放档位、切到非图片时退出）
 *   P2     晚到的旧图片请求不污染缩放状态
 *   P3     拖动抓手换位置；临时列拖到右侧自动固定
 *   P4     拖到列的下 1/3 分屏；取消分屏里的一格恢复单格；临时列也能直接分屏
 *   P5     切到别的项目再回来：固定列、列宽、分屏比例与模式都按项目恢复
 *   P6     关掉的临时预览列不会因为切项目被重新打开
 *   E1     SVG 编辑：改字、拖动、矩形缩放、删除（连框内文字）、撤销与自动保存
 *   E3     含脚本 / 事件属性 / javascript: 链接的 SVG 只读显示，不执行也不保存
 *   E4     真实鼠标双击文字能打开输入框（指针捕获不能吞掉 dblclick）
 *   L1–L4  窗格终态、SVG 保存与取消、导航代次、遮挡及图标选择归属
 *
 * 不在这里测的：网页视图（WebView2 子视图）、剪贴板读取询问等原生行为，
 * 只能由 Windows / macOS 上的原生探针验证，见 docs/agents/verify.md。
 *
 * 跑法：npm run test:integration                        全跑
 *       npm run test:integration -- --only=C4           只跑一段
 *       npm run test:integration -- --list              列出段落 id
 *
 * 窗口是隐藏的，userData 指向 .tmp/test/user-data，不会碰用户正在用的实例。
 * 复现手法：IPC 用可控的桩替换（延迟、乱序、失败），断言用户最终看到的东西，
 * 而不是内部状态。
 */

const electron = require('electron');
const { app, BrowserWindow, ipcMain } = electron;
const fs = require('node:fs');
const path = require('node:path');
const JSZip = require('jszip');
const { ROOT, TMP, run, ok, eq, eqJson, done, freshDir } = require('./helpers.cjs');
const stub = require('./stub/handlers.js');

app.setPath('userData', path.join(TMP, 'user-data'));

/** 各用例里人为注入的延迟，集中在这里便于调整；它们是竞态用例的机制，不要为提速随意缩短 */
const DELAY = { read: 500, parse: 500, fast: 20 };

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/**
 * 主进程侧的条件等待：界面到位就返回，超时才失败。替代固定 sleep——
 * 机器慢时自动多等，机器快时立刻继续。
 */
async function waitPage(runPage, expr, timeout) {
  const end = Date.now() + (timeout || 8000);
  for (;;) {
    const value = await runPage(expr);
    if (value) return value;
    if (Date.now() > end) throw new Error('waitPage timeout: ' + expr);
    await sleep(10);
  }
}

/** 等这次 stubList 给的条目真的渲染出来，而不是上一段留下的行 */
async function waitStubbedRows(runPage) {
  const want = JSON.stringify(stubbedEntries.slice().sort());
  await waitPage(runPage, `JSON.stringify([...document.querySelectorAll('.col[data-col="0"] .row .nm')]
    .map(e=>e.textContent.trim()).sort()) === ${JSON.stringify(want)}`);
}

/**
 * 这些段落共用 prepare() 建出来的工作区：固定列会作为项目布局存下来，
 * 下一段重开同一根时会恢复上一段的 pin。段末清掉，避免夹具互相污染。
 */
async function clearPinnedColumns(runPage) {
  await runPage('(()=>{PV.pane.clearPins(); PV.pane.renderPreview(); return true;})()');
}

/** 页内条件等待：所有 executeJavaScript 片段共用这一个全局函数 */
const PAGE_WAIT_FOR = `window.waitFor = async (fn, timeout) => {
  const end = Date.now() + (timeout || 8000);
  for (;;) {
    let value;
    try { value = fn(); } catch (err) { value = null; }
    if (value) return value;
    if (Date.now() > end) throw new Error('waitFor timeout');
    await new Promise((r) => setTimeout(r, 10));
  }
};
void 0;`;

/** 条件等待：fn 返回真值就继续，超时才失败 */
async function waitUntil(fn, label, timeout) {
  const end = Date.now() + (timeout || 8000);
  while (!fn()) {
    if (Date.now() > end) throw new Error('waitUntil timeout: ' + label);
    await sleep(10);
  }
}

/** test/fixtures/ipc 里录制的宿主交互；mygo/ipc_fixtures_test.go 保证它们与真实 App 的输出同形 */
function ipcFixture(name) {
  return JSON.parse(fs.readFileSync(path.join(ROOT, 'test', 'fixtures', 'ipc', name), 'utf8')).steps;
}

/* ---------------- 按需准备：只跑一段时不为别的段落白付开销 ---------------- */

/** 工作区夹具，被选中的段落第一次用到时才做 */
let prepPromise = null;
function prepare() {
  if (!prepPromise) {
    prepPromise = (async () => {
      const ws = freshDir('ws');
      const outside = freshDir('outside');
      fs.writeFileSync(path.join(outside, 'marker.txt'), 'OUTSIDE');
      fs.writeFileSync(path.join(ws, 'inside.txt'), 'INSIDE');
      return { ws: ws, outside: outside };
    })();
  }
  return prepPromise;
}

/** 隐藏窗口 + 渲染进程，同样是按需创建 */
let winPromise = null;
let createdWin = null;
function renderer() {
  if (!winPromise) {
    winPromise = (async () => {
      stub.install(ipcMain);
      createdWin = new BrowserWindow({
        show: false,
        webPreferences: {
          preload: path.join(ROOT, 'test/stub/preload.js'),
          sandbox: false, contextIsolation: true, nodeIntegration: false
        }
      });
      await createdWin.loadFile(path.join(ROOT, 'src/renderer/index.html'));
      await createdWin.webContents.executeJavaScript(PAGE_WAIT_FOR);
      return (js) => createdWin.webContents.executeJavaScript(js);
    })();
  }
  return winPromise;
}

/** 让文件列表里出现给定条目（渲染进程只认主进程推过来的列表） */
let stubbedEntries = [];
function stubList(ws, entries) {
  stubbedEntries = entries.slice();
  stub.handle(ipcMain, 'list', () => ({ entries: entries.map((e) => ({
    name: e, path: path.join(ws, e), isDir: false, kind: e.slice(e.lastIndexOf('.') + 1)
  })) }));
}

function stubRead(fn) {
  stub.handle(ipcMain, 'read', fn);
}

/** 让页面知道工作区已打开（对应 Go 宿主的 pv:open-root 事件） */
function openWorkspace(dir) {
  createdWin.webContents.send('pv:open-root', dir);
}

/** 一份带 HTML altChunk、javascript: 与「java<TAB>script:」超链接的 docx */
async function maliciousDocx() {
  const zip = new JSZip();
  zip.file('[Content_Types].xml', '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="html" ContentType="text/html"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>');
  zip.file('_rels/.rels', '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>');
  zip.file('word/document.xml', '<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body><w:p><w:r><w:t>BODY_TEXT</w:t></w:r></w:p><w:hyperlink r:id="rIdLink"><w:r><w:t>LINK</w:t></w:r></w:hyperlink><w:hyperlink r:id="rIdLinkTab"><w:r><w:t>TABLINK</w:t></w:r></w:hyperlink><w:altChunk r:id="rIdChunk"/><w:sectPr/></w:body></w:document>');
  // &#9; 是 XML 字符引用：解析后属性值里是真正的制表符，浏览器会忽略它再识别协议
  zip.file('word/_rels/document.xml.rels', '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rIdChunk" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/aFChunk" Target="chunk.html"/><Relationship Id="rIdLink" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="javascript:window.__auditHref=1" TargetMode="External"/><Relationship Id="rIdLinkTab" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="java&#9;script:window.__auditTab=1" TargetMode="External"/></Relationships>');
  zip.file('word/chunk.html', '<script>parent.__auditDocx=typeof(parent.pv.openRoot)</script>');
  return zip.generateAsync({ type: 'nodebuffer' });
}

async function main() {

  await run('S1', '不可信 docx 不执行脚本', async () => {
    await prepare();
    const runPage = await renderer();
    const bytes = await maliciousDocx();
    const s1 = await runPage(`(async()=>{
      await PV.body.loadDocPreview();
      const host=document.createElement('div'); document.body.append(host);
      let err=null;
      try { await PV.docpreview.renderDocx(new Uint8Array(${JSON.stringify([...bytes])}), host); }
      catch(e){ err=String(e&&e.message||e); }
      await new Promise(r=>setTimeout(r,${DELAY.parse}));
      const links=[...host.querySelectorAll('a')];
      const link=links[0]||null;
      const tab=links.find(a=>/TABLINK/.test(a.textContent))||null;
      if(link) link.click();
      if(tab) tab.click();
      return {
        err: err,
        executed: typeof window.__auditDocx,
        hrefExecuted: typeof window.__auditHref,
        tabExecuted: typeof window.__auditTab,
        iframes: host.querySelectorAll('iframe').length,
        srcdoc: host.querySelector('iframe') ? host.querySelector('iframe').getAttribute('srcdoc') : null,
        bodyText: /BODY_TEXT/.test(host.textContent),
        linkHref: link ? String(link.getAttribute('href') || '') : '',
        tabHref: tab ? String(tab.getAttribute('href') || '') : null
      };
    })()`);
    eq('渲染不报错', s1.err, null);
    eq('altChunk 的脚本没有执行', s1.executed, 'undefined');
    eq('页面里没有 iframe', s1.iframes, 0);
    eq('没有 srcdoc 承载的文档', s1.srcdoc, null);
    ok('正常正文照常渲染', s1.bodyText);
    ok('超链接没有危险协议', !/^javascript:/i.test(s1.linkHref), s1.linkHref);
    eq('超链接的脚本没有执行', s1.hrefExecuted, 'undefined');
    ok('制表符混淆的协议同样被清掉',
      !s1.tabHref || !/^java\tscript:/i.test(s1.tabHref), s1.tabHref);
    eq('制表符混淆的脚本没有执行', s1.tabExecuted, 'undefined');
  });

  await run('C1', '加载完成前固定，固定列不能停在加载态', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['slow.md']);
    stubRead(async () => { await sleep(DELAY.read); return { text: 'LOADED_MARKER', size: 13 }; });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const c1 = await runPage(`(async()=>{
      document.querySelector('.row').click();
      await new Promise(r=>setTimeout(r,50));
      document.querySelector('button[data-act="pin"]').click();
      await waitFor(()=>[...document.querySelectorAll('.pane.is-pinned .pv-body')]
        .some(e=>e.textContent.indexOf('LOADED_MARKER')>=0), 5000);
      return [...document.querySelectorAll('.pane.is-pinned .pv-body')].map(e=>e.textContent);
    })()`);
    ok('固定列显示正文而不是「读取中…」',
      c1.length === 1 && c1[0].indexOf('LOADED_MARKER') >= 0, c1);
    await clearPinnedColumns(runPage);
  });

  await run('C2', '旧文档解析失败不覆盖新文件的预览', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['bad.docx', 'good.md']);
    stubRead(() => ({ text: 'NEW_PREVIEW', size: 11 }));
    stub.handle(ipcMain, 'readBytes', () => ({ data: Buffer.from([1, 2, 3]).toString('base64') }));
    // docx 解析器现在按需加载；先把它取进来，下面的桩才装在真正的模块上
    await runPage('(async()=>{ await PV.body.loadDocPreview(); })()');
    await runPage(`void(PV.docpreview.renderDocx=async()=>{await new Promise(r=>setTimeout(r,${DELAY.parse}));window.__oldDocFailed=1; throw new Error('OLD_DOC_FAILURE')})`);
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const c2 = await runPage(`(async()=>{
      const rows=[...document.querySelectorAll('.row')];
      rows.find(e=>e.textContent.includes('bad.docx')).click();
      await new Promise(r=>setTimeout(r,50));
      rows.find(e=>e.textContent.includes('good.md')).click();
      await new Promise(r=>setTimeout(r,100));
      const before=document.querySelector('.pane:not(.is-pinned) .pv-body').textContent;
      await waitFor(()=>window.__oldDocFailed, 5000);
      await new Promise(r=>setTimeout(r,50));
      return {before, after:document.querySelector('.pane:not(.is-pinned) .pv-body').textContent};
    })()`);
    ok('切换后显示新文件内容', c2.before.indexOf('NEW_PREVIEW') >= 0, c2.before);
    ok('旧文档失败后仍是新文件内容', c2.after.indexOf('NEW_PREVIEW') >= 0, c2.after);
    ok('旧文档的失败卡片没有出现', c2.after.indexOf('OLD_DOC_FAILURE') < 0, c2.after);
  });

  await run('C3', '高亮 Worker 并发初始化不丢语言', async () => {
    const runPage = await renderer();
    const c3 = await runPage(`(async()=>{
      const w=new Worker('vendor/highlight-worker.js',{type:'module'});
      const jobs=new Map();
      w.onmessage=e=>{const f=jobs.get(e.data.jobId); if(f){f(e.data); jobs.delete(e.data.jobId);}};
      let n=0;
      const send=lang=>new Promise(resolve=>{const jobId=++n; jobs.set(jobId,resolve); w.postMessage({jobId,lang,code:'x = 1'})});
      const first=await Promise.all([send('css'),send('python')]);
      const again=await Promise.all([send('css'),send('python')]);
      const more=await Promise.all([send('go'),send('rust'),send('go')]);
      w.terminate();
      const brief=a=>a.map(({ok,error})=>ok?'ok':String(error||'fail'));
      return {first:brief(first), again:brief(again), more:brief(more)};
    })()`);
    eqJson('首次并发请求都成功', c3.first, ['ok', 'ok']);
    eqJson('再次请求同一批语言都成功（曾经第二次 python 会报 not found）', c3.again, ['ok', 'ok']);
    eqJson('继续并发请求其他语言也成功', c3.more, ['ok', 'ok', 'ok']);
  });

  await run('C4', '重新读取时晚到的旧响应不能覆盖新内容', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['good.md']);
    let readNo = 0;
    stubRead(async () => {
      const mine = ++readNo;
      await sleep(mine === 1 ? DELAY.read : DELAY.fast);
      return { text: mine === 1 ? 'OLD_CONTENT' : 'LATEST_CONTENT', size: 13 };
    });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const c4 = await runPage(`(async()=>{
      const t0=Date.now();
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('good.md')).click();
      await new Promise(r=>setTimeout(r,50));
      PV.pane.renderPane(PV.find.targetPane(), true);
      await new Promise(r=>setTimeout(r,100));
      const before=document.querySelector('.pane:not(.is-pinned) .pv-body').textContent;
      // 第一次读取的晚到响应在点击后 DELAY.read 落地；再留 100ms 给 IPC 派发
      await new Promise(r=>setTimeout(r,Math.max(0, ${DELAY.read + 100} - (Date.now() - t0))));
      return {before, after:document.querySelector('.pane:not(.is-pinned) .pv-body').textContent};
    })()`);
    ok('重新读取后显示新内容', c4.before.indexOf('LATEST_CONTENT') >= 0, c4.before);
    ok('旧响应晚到时仍是新内容', c4.after.indexOf('LATEST_CONTENT') >= 0, c4.after);
  });

  await run('M1', 'Markdown 图片：宿主解析出的地址渲染，越界与缺失落成占位', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const png = Buffer.from(
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
      'base64');
    const pngUrl = 'data:image/png;base64,' + png.toString('base64');
    const [step] = ipcFixture('m1-resolve-images.json');
    const asked = [];

    stubList(f.ws, ['doc.md']);
    stubRead(() => ({
      text: [
        '![本地](figures/ok.png)',
        '![越界](../outside/secret.png)',
        '![缺失](figures/nope.png)'
      ].join('\n\n'),
      size: 64
    }));
    // 应答取自与真实 App.ResolveImages 对照过的录制：本地一张给地址，越界与缺失给错误码
    stub.handle(ipcMain, 'resolveImages', (_e, mdPath, srcs) => {
      asked.push(srcs);
      return JSON.parse(JSON.stringify(step.res).split('$url').join(pngUrl));
    });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);

    const m1 = await runPage(`(async()=>{
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('doc.md')).click();
      await waitFor(()=>pane().querySelector('.prose'));
      await waitFor(()=>{
        const imgs=[...pane().querySelectorAll('.prose img')];
        const missing=pane().querySelectorAll('.md-img-missing').length;
        return (imgs.length && imgs.every(i=>i.complete)) || missing===3;
      });
      const imgs=[...pane().querySelectorAll('.prose img')];
      return {
        imgs: imgs.map(i=>[i.getAttribute('src'), i.naturalWidth]),
        missing: [...pane().querySelectorAll('.md-img-missing')].map(e=>e.textContent)
      };
    })()`);
    eqJson('页面把正文里的三个相对地址交给宿主解析', asked[0], step.args[1]);
    eq('三张里只有宿主给了地址的那张生成 <img>', m1.imgs.length, 1);
    ok('本地图片用宿主给的地址并真的解码出来',
      m1.imgs[0] && m1.imgs[0][0] === pngUrl && m1.imgs[0][1] > 0, m1.imgs);
    eq('越界与缺失各落成一个占位', m1.missing.length, 2);
    ok('占位写明原因（不在工作区内 / 文件不存在）',
      /不在工作区内/.test(m1.missing.join('|')) && /文件不存在/.test(m1.missing.join('|')),
      m1.missing);
    stub.install(ipcMain, ['resolveImages']);
  });

  await run('M2', 'Markdown 元数据、正文铺满列宽与本地链接导航', async () => {
    const f = await prepare();
    const runPage = await renderer();
    createdWin.setContentSize(1280, 900);
    stubList(f.ws, ['link.md', 'target.md']);
    stubRead((_e, p) => ({ text: String(p).endsWith('link.md')
      ? '---\nname: sample\nversion: 2.7.5\n---\n[打开](./target.md)' : '# TARGET_LOCAL', size: 80 }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const result = await runPage(`(async()=>{
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('link.md')).click();
      await waitFor(()=>document.querySelector('.md-frontmatter'));
      const metadata=document.querySelector('.md-frontmatter').textContent;
      document.querySelector('.prose a').click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('TARGET_LOCAL'));
      await new Promise(requestAnimationFrame);
      const head=document.querySelector('.pane:not(.is-pinned) .pv-head');
      const list=document.querySelector('.cols').getBoundingClientRect();
      const col=document.querySelector('.col').getBoundingClientRect();
      // 把预览列拖宽到超过原先 700px 的版心，正文仍应占满列宽而不是居中留白
      const pane=document.querySelector('.pane:not(.is-pinned)');
      const colEl=pane.closest('.pane-col');
      const grip=colEl.querySelector('.pane-resize');
      const gr=grip.getBoundingClientRect();
      const panes=document.querySelector('#panes');
      const ev=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:31,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const x=Math.round(gr.left+2), y=Math.round(gr.top+gr.height/2);
      ev('pointerdown',grip,x,y);
      ev('pointermove',panes,x-360,y);
      ev('pointerup',panes,x-360,y);
      await new Promise(requestAnimationFrame);
      const wrap=pane.querySelector('.prose-wrap');
      const prose=pane.querySelector('.prose');
      const wr=wrap.getBoundingClientRect(), pr=prose.getBoundingClientRect();
      return {
        metadata, height:head.getBoundingClientRect().height,
        visible:col.right>list.left && col.left<list.right,
        colWidth:Math.round(colEl.getBoundingClientRect().width),
        wrapWidth:wrap.clientWidth, proseWidth:Math.round(pr.width),
        proseLeft:Math.round(pr.left-wr.left)
      };
    })()`);
    ok('YAML 元数据完整展示', result.metadata.includes('name: sample') && result.metadata.includes('version: 2.7.5'), result);
    ok('列头保持单行高度，来源列表可见', result.height <= 50 && result.visible, result);
    ok('预览列拉宽后 Markdown 正文铺满列宽，不留居中白边',
      result.wrapWidth > 700 && result.proseWidth === result.wrapWidth && result.proseLeft === 0, result);
    ok('本地相对链接在应用中打开目标预览', true);
  });

  await run('M3', 'Markdown 图片点击弹出浮层大图预览、缩放、切换与关闭', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const png1 = 'data:image/png;base64,' + Buffer.from(
      'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
      'base64').toString('base64');
    const png2 = 'data:image/png;base64,' + Buffer.from(
      'iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAADklEQVR42mNk+M9QzwAEjAGBC0R3vAAAAABJRU5ErkJggg==',
      'base64').toString('base64');

    stubList(f.ws, ['gallery.md', 'linked.md']);
    stubRead((_e, p) => {
      if (String(p).endsWith('linked.md')) return { text: '# LINKED_TARGET', size: 15 };
      return {
        text: [
          '![第一张图](figures/one.png "图一说明")',
          '![第二张图](figures/two.png)',
          '[![带链接的图](figures/badge.png)](./linked.md)'
        ].join('\n\n'),
        size: 120
      };
    });
    stub.handle(ipcMain, 'resolveImages', () => ({
      items: [
        { src: 'figures/one.png', url: png1 },
        { src: 'figures/two.png', url: png2 },
        { src: 'figures/badge.png', url: png1 }
      ]
    }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);

    const m3 = await runPage(`(async()=>{
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('gallery.md')).click();
      await waitFor(()=>pane().querySelectorAll('.prose img').length===3);
      await waitFor(()=>[...pane().querySelectorAll('.prose img')].every(i=>i.complete && i.naturalWidth>0));

      const imgs=[...pane().querySelectorAll('.prose img')];
      imgs[0].click();
      await waitFor(()=>document.querySelector('.md-lightbox'));
      const openInfo={
        title:document.querySelector('.md-lightbox-title').textContent,
        dim:document.querySelector('.md-lightbox-dim').textContent,
        count:document.querySelector('.md-lightbox-count').textContent,
        src:document.querySelector('.md-lightbox-img').getAttribute('src'),
        zoom:document.querySelector('[data-lb="zoom-reset"]').textContent
      };

      document.querySelector('[data-lb="zoom-in"]').click();
      const zoomedIn={
        label:document.querySelector('[data-lb="zoom-reset"]').textContent,
        isZoom:document.querySelector('.md-lightbox-stage').classList.contains('is-zoom'),
        width:document.querySelector('.md-lightbox-img').style.width
      };
      document.dispatchEvent(new KeyboardEvent('keydown',{key:'0',bubbles:true,cancelable:true}));
      const zoomReset=document.querySelector('[data-lb="zoom-reset"]').textContent;

      document.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowRight',bubbles:true,cancelable:true}));
      await waitFor(()=>document.querySelector('.md-lightbox-title').textContent==='第二张图');
      const nextInfo={
        title:document.querySelector('.md-lightbox-title').textContent,
        count:document.querySelector('.md-lightbox-count').textContent,
        src:document.querySelector('.md-lightbox-img').getAttribute('src')
      };

      // 点击浮层里的图片本身不关闭浮层
      document.querySelector('.md-lightbox-img').click();
      const staysOnImgClick=!!document.querySelector('.md-lightbox');

      // Esc 只关闭浮层，不清空当前文件的选中态与预览
      document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}));
      await waitFor(()=>!document.querySelector('.md-lightbox'));
      const afterEsc={
        selected:document.querySelector('.row.is-sel .nm')?.textContent,
        proseStill:!!pane().querySelector('.prose')
      };

      // 点空白背景也可以关闭浮层
      imgs[1].click();
      await waitFor(()=>document.querySelector('.md-lightbox'));
      document.querySelector('.md-lightbox-stage').click();
      await waitFor(()=>!document.querySelector('.md-lightbox'));

      // 被链接包裹的图片走链接导航，不弹出浮层
      imgs[2].click();
      await waitFor(()=>pane().querySelector('.prose')?.textContent.includes('LINKED_TARGET'));
      const linkedLightbox=!!document.querySelector('.md-lightbox');

      return { openInfo, zoomedIn, zoomReset, nextInfo, staysOnImgClick, afterEsc, linkedLightbox };
    })()`);

    eq('浮层标题显示图片 alt', m3.openInfo.title, '第一张图');
    eq('浮层显示图片原始尺寸', m3.openInfo.dim, '1 × 1');
    eq('多图计数排除链接内图片（仅 2 张）', m3.openInfo.count, '1 / 2');
    eq('浮层展示点击的图片地址', m3.openInfo.src, png1);
    eq('默认缩放为适应窗口', m3.openInfo.zoom, '适应');
    eq('放大一档显示 100%', m3.zoomedIn.label, '100%');
    ok('放大后应用像素宽度样式', m3.zoomedIn.isZoom && m3.zoomedIn.width.endsWith('px'), m3.zoomedIn);
    eq('按 0 恢复适应窗口', m3.zoomReset, '适应');
    eq('方向键切换到下一张图', m3.nextInfo.title, '第二张图');
    eq('切换到第二张图后计数更新', m3.nextInfo.count, '2 / 2');
    eq('第二张图地址正确', m3.nextInfo.src, png2);
    ok('点击大图本身不会误关浮层', m3.staysOnImgClick);
    eq('Esc 关闭浮层后仍保持原文件选中', m3.afterEsc.selected, 'gallery.md');
    ok('Esc 关闭浮层后正文仍在', m3.afterEsc.proseStill);
    ok('被链接包裹的图片走链接跳转而不是开浮层', !m3.linkedLightbox);

    // 验证浮层开启期间独立遮挡网页视图，关闭后释放
    const occ = await runPage(`(async()=>{
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('gallery.md')).click();
      await waitFor(()=>pane().querySelector('.prose img'));
      const temp=PV.pane.allPanes()[0];
      const fakeWeb={node:{kind:'web',url:'https://example.test/',path:'https://example.test/',name:'web'},
        el:{hidden:false},body:{getBoundingClientRect:()=>({left:0,top:0,width:100,height:100})}};
      const origAll=PV.pane.allPanes;
      PV.pane.allPanes=()=>[temp, fakeWeb];
      PV.web.sync();
      const before=document.body.classList.contains('has-web');
      pane().querySelector('.prose img').click();
      await waitFor(()=>document.querySelector('.md-lightbox'));
      PV.web.sync();
      const during=document.body.classList.contains('has-web');
      document.querySelector('[data-lb="close"]').click();
      await waitFor(()=>!document.querySelector('.md-lightbox'));
      PV.web.sync();
      const after=document.body.classList.contains('has-web');
      PV.pane.allPanes=origAll;
      PV.web.sync();
      return { before, during, after };
    })()`);
    ok('打开浮层时遮挡原生网页视图，关闭后恢复', occ.before && !occ.during && occ.after, occ);
    stub.install(ipcMain, ['resolveImages']);
  });

  await run('R2', '外部参考目录快捷访问、预览与移除', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const external = freshDir('external-reference');
    fs.mkdirSync(path.join(external, 'docs'));
    fs.writeFileSync(path.join(external, 'docs', 'ref.md'), '# EXTERNAL_REFERENCE\n[Sibling](../target.md)');
    fs.writeFileSync(path.join(external, 'target.md'), '# SIBLING_REFERENCE');
    // 添加 / 列出 / 移除按录制回放；浏览目录的内容由这里读真实磁盘提供（授权规则在 Go 测试里验证）
    const replay = stub.replay(ipcMain, ipcFixture('r2-reference-dirs.json'), { subst: { $external: external } });
    stub.handle(ipcMain, 'list', (_e, dir) => ({
      entries: fs.readdirSync(dir, { withFileTypes: true }).map((d) => ({
        name: d.name, path: path.join(dir, d.name), isDir: d.isDirectory(),
        kind: d.isDirectory() ? 'folder' : (d.name.endsWith('.md') ? 'md' : 'txt')
      }))
    }));
    stub.handle(ipcMain, 'read', (_e, p) => {
      const text = fs.readFileSync(p, 'utf8');
      return { text, size: text.length };
    });
    openWorkspace(f.ws);
    const result = await runPage(`(async()=>{
      const row=(name)=>[...document.querySelectorAll('.row:not(.fav-row)')].find(e=>e.textContent.includes(name));
      await waitFor(()=>row('inside.txt'));
      document.querySelector('[data-network-add]').click();
      document.querySelector('.network-add-menu [data-web-add]').click();
      const linkForm=!!document.querySelector('.web-url') && !document.querySelector('.network-add-menu');
      document.querySelector('[data-web-cancel]').click();
      document.querySelector('[data-reference-add]').click();
      await waitFor(()=>[...document.querySelectorAll('.fav-row')].some(e=>e.dataset.favKey===${JSON.stringify(external)}));
      [...document.querySelectorAll('.fav-row')].find(e=>e.dataset.favKey===${JSON.stringify(external)}).click();
      await waitFor(()=>row('docs'));
      row('docs').click();
      await waitFor(()=>row('ref.md'));
      row('ref.md').click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('EXTERNAL_REFERENCE'));
      const project=document.querySelector('#root-name').textContent;
      document.querySelector('.prose a').click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('SIBLING_REFERENCE'));
      document.querySelector('[data-crumb="-1"]').click();
      await waitFor(()=>row('inside.txt'));
      return {project, returned:!!row('inside.txt'), linkForm};
    })()`);
    ok('网络入口打开链接表单并关闭选择菜单', result.linkForm);
    eq('浏览参考目录时保留项目身份', result.project, path.basename(f.ws));
    ok('可返回项目目录继续浏览', result.returned);
    await runPage(`(async()=>{
      [...document.querySelectorAll('.fav-row')].find(e=>e.dataset.favKey===${JSON.stringify(external)}).click();
      await waitFor(()=>[...document.querySelectorAll('.row:not(.fav-row)')].some(e=>e.textContent.includes('target.md')));
      [...document.querySelectorAll('.row:not(.fav-row)')].find(e=>e.textContent.includes('target.md')).click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('SIBLING_REFERENCE'));
    })()`);
    openWorkspace(f.ws);
    await runPage(`waitFor(()=>document.querySelector('.prose')?.textContent.includes('SIBLING_REFERENCE') && document.querySelector('[data-crumb="-1"]'))`);
    ok('重新打开项目恢复外部目录及选中文件', true);
    createdWin.webContents.send('pv:toggle-favorite', {path: external, isDir: true});
    await runPage(`waitFor(()=>![...document.querySelectorAll('.fav-row')].some(e=>e.dataset.favKey===${JSON.stringify(external)}))`);
    await waitUntil(() => replay.calls.some((c) => c.call === 'App.RemoveReferenceDir'), 'RemoveReferenceDir');
    eqJson('移除外部目录时只请求宿主移除这一个目录',
      replay.calls.filter((c) => c.call === 'App.RemoveReferenceDir').map((c) => c.args), [[external]]);
    eqJson('页面发出的调用都对得上宿主录制', replay.unmatched(), []);
    stub.install(ipcMain, ['referenceDirs', 'addReferenceDir', 'removeReferenceDir', 'list', 'read']);
  });

  await run('R3', '快速访问目录在项目根右侧打开，home 回项目根', async () => {
    const runPage = await renderer(), ws = freshDir('quick-access-ws');
    const second = path.join(ws, '二级'), third = path.join(second, '三级');
    fs.mkdirSync(third, { recursive: true });
    fs.writeFileSync(path.join(third, '三级.md'), '# THIRD');
    fs.writeFileSync(path.join(second, '二级.md'), '# SECOND');
    fs.writeFileSync(path.join(ws, '一级.md'), '# FIRST');
    // 目录内容由真实磁盘提供；授权规则在 Go 测试里验证
    stub.handle(ipcMain, 'list', (_e, dir) => ({
      entries: fs.readdirSync(dir, { withFileTypes: true }).map((d) => ({
        name: d.name, path: path.join(dir, d.name), isDir: d.isDirectory(),
        kind: d.isDirectory() ? 'folder' : 'md'
      }))
    }));
    stub.handle(ipcMain, 'read', (_e, p) => { const text = fs.readFileSync(p, 'utf8'); return { text, size: text.length }; });
    openWorkspace(ws);
    const result = await runPage(`(async()=>{
      const rows=(col)=>[...document.querySelectorAll('#cols .col[data-col="'+col+'"] .row:not(.fav-row)')];
      const named=(col,name)=>rows(col).find(e=>e.textContent.includes(name));
      await waitFor(()=>named(0,'二级'));
      named(0,'二级').querySelector('.row-fav').click();
      await waitFor(()=>document.querySelector('.fav-row'));
      document.querySelector('.fav-row').click();
      await waitFor(()=>named(1,'三级'));
      const direct=!!named(1,'三级')&&!rows(1).some(e=>e.querySelector('.nm')?.textContent.trim()==='一级')&&!rows(1).some(e=>e.querySelector('.nm')?.textContent.trim()==='二级');
      const count=document.querySelectorAll('#cols .col').length;
      const rootHead=document.querySelector('#cols .col[data-col="0"] .col-head b').textContent;
      const favHead=document.querySelector('#cols .col[data-col="1"] .col-head b').textContent;
      const rootStays=!!named(0,'一级')&&!!named(0,'二级');
      document.querySelector('[data-crumb="-1"]').click();
      await waitFor(()=>document.querySelectorAll('#cols .col').length===1&&named(0,'一级'));
      return {direct,count,rootHead,favHead,rootStays,home:!!named(0,'一级')&&!document.querySelector('#cols .col[data-col="1"]')};
    })()`);
    ok('目录收藏在项目根右侧直接展开它的子项', result.direct && result.count === 2 && result.favHead === '二级', result);
    ok('左栏始终保留项目根目录', result.rootStays && result.rootHead === path.basename(ws), result);
    ok('home 回到项目根目录', result.home, result);
    stub.install(ipcMain, ['list', 'read']);
  });

  await run('R4', '旧导航快照迁移后继续恢复更深层目录与选中文件', async () => {
    const runPage = await renderer(), ws = freshDir('legacy-nav-ws');
    const second = path.join(ws, '二级'), third = path.join(second, '三级');
    fs.mkdirSync(third, { recursive: true });
    fs.writeFileSync(path.join(third, '三级.md'), '# THIRD');
    stub.handle(ipcMain, 'list', (_e, dir) => ({
      entries: fs.readdirSync(dir, { withFileTypes: true }).map((d) => ({
        name: d.name, path: path.join(dir, d.name), isDir: d.isDirectory(),
        kind: d.isDirectory() ? 'folder' : 'md'
      }))
    }));
    stub.handle(ipcMain, 'read', (_e, p) => { const text = fs.readFileSync(p, 'utf8'); return { text, size: text.length }; });
    // 旧版本把收藏目录当作根保存：path[0] 是「二级」，不是项目根。
    await runPage(`PV.projects.load([{path:${JSON.stringify(ws)},name:'W',nav:{path:[${JSON.stringify(second)},${JSON.stringify(third)}],sel:${JSON.stringify(path.join(third, '三级.md'))}}}]); true`);
    openWorkspace(ws);
    const result = await runPage(`(async()=>{
      await waitFor(()=>document.querySelectorAll('#cols .col').length===3 && PV.pane.allPanes()[0]?.node?.name==='三级.md');
      const heads=[...document.querySelectorAll('#cols .col .col-head b')].map(e=>e.textContent);
      return {heads,count:document.querySelectorAll('#cols .col').length,sel:PV.pane.allPanes()[0].node.name};
    })()`);
    eqJson('快照迁移后依次恢复项目根、收藏目录与更深一级', result.heads, [path.basename(ws), '二级', '三级']);
    eq('恢复后仍选中保存的文件', result.sel, '三级.md');
    stub.install(ipcMain, ['list', 'read']);
  });

  await run('D1', '云目录多列导航：团队文件夹、子目录与文档', async () => {
    const f = await prepare(), runPage = await renderer();
    const replay = stub.replay(ipcMain, ipcFixture('d5-kdocs-columns.json'));
    const opened = [];
    stub.handle(ipcMain, 'openExternalUrl', (_e, url) => { opened.push(url); return { ok: true }; });
    stubList(f.ws, ['local.md']); stubRead(() => ({ text: '# LOCAL', size: 7 }));
    openWorkspace(f.ws);
    const result = await runPage(`(async()=>{
      await waitFor(()=>document.querySelector('.cloud-fav'));
      document.querySelector('.cloud-fav').click();
      await waitFor(()=>document.querySelectorAll('#cols .col[data-col="1"] .col-list .row').length===3);
      const rowAt=(col,name)=>[...document.querySelectorAll('#cols .col[data-col="'+col+'"] .col-list .row')].find(e=>e.textContent.includes(name));
      const badge=document.querySelector('#cols .col[data-col="1"] .col-badge')?.textContent.trim()==='云';
      const title=document.querySelector('#root-name').textContent;
      const rootStays=[...document.querySelectorAll('#cols .col[data-col="0"] .col-list .row')].some(e=>e.textContent.includes('local.md'));
      const shortcut=rowAt(1,'Wiki 索引');
      shortcut.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:120,clientY:160}));
      await waitFor(()=>document.querySelector('.cloud-context-menu'));
      const labels=[...document.querySelectorAll('.cloud-context-menu button')].map(e=>e.textContent.trim());
      [...document.querySelectorAll('.cloud-context-menu button')].find(e=>e.textContent.includes('Wiki')).click();
      await waitFor(()=>!document.querySelector('.cloud-context-menu'));
      const menuClosed=!document.querySelector('.cloud-context-menu');
      rowAt(1,'Wiki 索引').click();
      await waitFor(()=>PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/teamTargetLink'));
      const shortcutWeb=PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/teamTargetLink');
      rowAt(1,'子目录').click();
      await waitFor(()=>document.querySelectorAll('#cols .col[data-col="2"] .col-list .row').length===2);
      const two=document.querySelectorAll('#cols .col').length===3;
      rowAt(2,'深层目录').click();
      await waitFor(()=>document.querySelectorAll('#cols .col').length===4);
      await waitFor(()=>document.querySelector('#cols .col[data-col="3"] .col-note')?.textContent.includes('空目录'));
      const three=document.querySelectorAll('#cols .col').length===4;
      rowAt(2,'子目录文档').click();
      await waitFor(()=>PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/fixtureDoc'));
      const web=PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/fixtureDoc');
      const collapsed=document.querySelectorAll('#cols .col').length===3;
      rowAt(1,'子目录').querySelector('.row-fav').click();
      await waitFor(()=>document.querySelectorAll('.cloud-fav').length===2);
      const pinned=[...document.querySelectorAll('.cloud-fav')].some(e=>e.textContent.includes('子目录'));
      [...document.querySelectorAll('.cloud-fav')].find(e=>e.textContent.includes('子目录')).querySelector('.cloud-remove').click();
      await waitFor(()=>document.querySelectorAll('.cloud-fav').length===1);
      document.querySelector('[data-crumb="-1"]').click();
      const onlyRoot=()=>document.querySelectorAll('#cols .col').length===1
        && [...document.querySelectorAll('#cols .col[data-col="0"] .col-list .row')].some(e=>e.textContent.includes('local.md'));
      await waitFor(onlyRoot);
      const local=onlyRoot();
      return {badge,title,two,three,web,collapsed,pinned,local,labels,menuClosed,shortcutWeb,rootStays};
    })()`);
    ok('云目录作为项目根右侧第一栏并带云标记', result.badge && result.title.startsWith('云文档 ·'), result);
    ok('打开云目录时左栏仍保留项目根', result.rootStays, result);
    ok('快捷方式右键提供云文档与 Wiki 两个入口', result.labels.join('|') === '在云文档打开|在 Wiki 打开' && result.menuClosed, result);
    ok('快捷方式左键打开实际文档而非入口页', result.shortcutWeb, result);
    await waitUntil(() => opened.includes('https://www.kdocs.cn/wiki/l/0lteamTargetLink'), 'Wiki 入口');
    ok('Wiki 入口交给系统浏览器，指向实际文档', opened.length === 1, opened);
    ok('子目录与更深一级共用多列导航', result.two && result.three, result);
    ok('点击云文件打开在线预览并收起更深一栏', result.web && result.collapsed, result);
    ok('子目录可加入并移出快速访问', result.pinned, result);
    ok('返回项目目录继续浏览本地文件', result.local, result);
    eq('移出后只剩根挂载', (await runPage("pv.directoryCall('mounts',{})")).value.length, 1);
    eqJson('页面发出的调用都对得上宿主录制', replay.unmatched(), []);
    stub.install(ipcMain, ['directoryCall', 'openExternalUrl']);
    await runPage('PV.cloud.setProject(' + JSON.stringify(f.ws) + ')'); await clearPinnedColumns(runPage);
    openWorkspace(f.ws); await waitStubbedRows(runPage);
  });

  await run('D8', '云目录首页全是隐藏文件时仍能加载下一页', async () => {
    const f = await prepare(), runPage = await renderer();
    const dir = { id: 'dotsRoot', kind: 'directory', modifiedAt: '1700000100', name: '点文件目录', scopeId: '9000000001', type: 'folder' };
    const mount = { connected: true, id: 'mount-dots', name: '点文件目录', providerId: 'kdocs-skill', rootId: 'dotsRoot', rootKind: 'directory', scopeId: '9000000001' };
    const item = (id, name) => ({ id, kind: 'document', modifiedAt: '1700000200', name, scopeId: '9000000001', type: 'file' });
    const pages = {
      '': { directory: dir, entries: [item('dot1', '.env'), item('dot2', '.gitignore')], nextCursor: 'page-two', hasMore: true },
      'page-two': { directory: dir, entries: [item('visible', '可见文档.docx')], nextCursor: '', hasMore: false }
    };
    stub.handle(ipcMain, 'directoryCall', (_e, method, args = {}) => {
      if (method === 'mounts') return { value: [mount] };
      if (method === 'providers') return { value: [] };
      if (method === 'list') return { value: pages[args.cursor || ''] || { directory: dir, entries: [], nextCursor: '', hasMore: false } };
      return { value: true };
    });
    stubList(f.ws, ['local.md']); stubRead(() => ({ text: '# LOCAL', size: 7 }));
    openWorkspace(f.ws);
    const result = await runPage(`(async()=>{
      await waitFor(()=>document.querySelector('[data-toggle-dot]'));
      document.querySelector('[data-toggle-dot]').click();
      await waitFor(()=>document.querySelector('.cloud-fav'));
      document.querySelector('.cloud-fav').click();
      await waitFor(()=>document.querySelector('#cols .col[data-col="1"] [data-cloud-more]'));
      const note=document.querySelector('#cols .col[data-col="1"] .col-note')?.textContent||'';
      document.querySelector('#cols .col[data-col="1"] [data-cloud-more]').click();
      await waitFor(()=>[...document.querySelectorAll('#cols .col[data-col="1"] .row')].some(e=>e.textContent.includes('可见文档.docx')));
      document.querySelector('[data-toggle-dot]').click();
      return {note, loaded: true};
    })()`);
    ok('全是隐藏文件的首页仍给出加载下一页入口', result.note.includes('本页没有可见条目'), result);
    ok('点击加载后下一页的可见文档出现', result.loaded === true, result);
    stub.install(ipcMain, ['directoryCall', 'openExternalUrl']);
    await runPage('PV.cloud.setProject(' + JSON.stringify(f.ws) + ')'); await clearPinnedColumns(runPage);
    openWorkspace(f.ws); await waitStubbedRows(runPage);
  });

  await run('D2', '云目录先读第一页，滚动到底再取下一页', async () => {
    const f = await prepare(), runPage = await renderer();
    const replay = stub.replay(ipcMain, ipcFixture('d6-kdocs-paging.json'));
    const pageTwo = () => replay.calls.filter((c) => c.method === 'list' && c.args.cursor === 'page-two').length;
    stubList(f.ws, ['local.md']); stubRead(() => ({ text: '# LOCAL', size: 7 }));
    openWorkspace(f.ws);
    const firstPage = await runPage(`(async()=>{
      await waitFor(()=>document.querySelector('.cloud-fav'));
      await waitFor(()=>[...document.querySelectorAll('.row:not(.fav-row)')].some(e=>e.textContent.includes('local.md')));
      [...document.querySelectorAll('.row:not(.fav-row)')].find(e=>e.textContent.includes('local.md')).click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('LOCAL'));
      document.querySelector('#btn-refresh').classList.add('is-changed');
      document.querySelector('.cloud-fav').click();
      await waitFor(()=>document.querySelectorAll('#cols .col[data-col="1"] .col-list .row').length===40);
      const rows=()=>document.querySelectorAll('#cols .col[data-col="1"] .col-list .row');
      return {before:rows().length,
        footer:document.querySelector('#cols .col[data-col="1"] .cloud-more')?.textContent,
        red:document.querySelector('#btn-refresh').classList.contains('is-changed'),
        emptyReset:PV.pane.allPanes().every(p=>p.node||!p.changed)};
    })()`);
    eq('首屏只渲染第一页', firstPage.before, 40);
    ok('有下一页时显示加载入口', /加载更多/.test(firstPage.footer || ''), firstPage);
    eq('第一页不预取下一页', pageTwo(), 0);
    ok('进入云目录后刷新按钮不再保持红色', firstPage.red === false && firstPage.emptyReset, firstPage);
    const result = await runPage(`(async()=>{
      const rows=()=>document.querySelectorAll('#cols .col[data-col="1"] .col-list .row');
      const list=document.querySelector('#cols .col[data-col="1"] .col-list');
      list.scrollTop=list.scrollHeight;
      list.dispatchEvent(new Event('scroll'));
      await waitFor(()=>rows().length===41);
      return {after:rows().length,tail:[...rows()].some(e=>e.textContent.includes('末尾文档'))};
    })()`);
    ok('滚动到底后追加下一页', result.after === 41 && result.tail && pageTwo() === 1, { result, pages: pageTwo() });
    eqJson('页面发出的调用都对得上宿主录制', replay.unmatched(), []);
    stub.install(ipcMain, ['directoryCall']);
    await runPage('PV.cloud.setProject(' + JSON.stringify(f.ws) + ')');
    openWorkspace(f.ws); await waitStubbedRows(runPage);
  });

  await run('D3', '金山连接表单、浏览器授权与重新登录', async () => {
    const f = await prepare(), runPage = await renderer();
    const replay = stub.replay(ipcMain, ipcFixture('d3-kdocs.json'));
    const opened = [], settings = [];
    stub.handle(ipcMain, 'openExternalUrl', (_e, url) => { opened.push(url); return { ok: true }; });
    stub.handle(ipcMain, 'setState', (_e, changes) => { settings.push(changes); return {}; });
    stubList(f.ws, ['kdocs-placeholder.md']); stubRead(() => ({ text: '# Kdocs', size: 7 }));
    openWorkspace(f.ws);
    const result = await runPage(`(async()=>{
      await waitFor(()=>[...document.querySelectorAll('.row:not(.fav-row)')].some(e=>e.textContent.includes('kdocs-placeholder.md')));
      document.querySelector('[data-network-add]').click();document.querySelector('[data-cloud-add]').click();
      await waitFor(()=>document.querySelector('.cloud-connect'));
      const singleSource=!document.querySelector('.cloud-connect select')&&!document.querySelector('.cloud-connect [name=token]');
      const form=document.querySelector('.cloud-connect');
      form.elements.rootId.value='';form.elements.name.value='我的金山文档';form.requestSubmit();
      await waitFor(()=>document.querySelectorAll('.cloud-fav').length===1);
      await waitFor(()=>document.querySelector('#cols .col[data-col="1"] .col-list .row')?.textContent.includes('参考资料'));
      [...document.querySelectorAll('#cols .col[data-col="1"] .col-list .row')].find(e=>e.textContent.includes('参考资料')).click();
      await waitFor(()=>document.querySelector('#cols .col[data-col="2"] .col-list .row')?.textContent.includes('接口说明'));
      [...document.querySelectorAll('#cols .col[data-col="2"] .col-list .row')].find(e=>e.textContent.includes('接口说明')).click();
      await waitFor(()=>PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/fixtureDoc'));
      return {singleSource,preview:PV.pane.allPanes().some(p=>p.node?.url==='https://www.kdocs.cn/l/fixtureDoc'),noToken:!document.body.textContent.includes('skill-fixture-secret')};
    })()`);
    ok('连接表单只有一个来源，没有令牌输入', result.singleSource, result);
    ok('浏览器只打开官方授权引导页', opened.length === 1 && opened[0].startsWith('https://mcp-center.wps.cn/kdocs-auth/auth-guide?auth_code='), opened);
    ok('授权后直接进入多列云目录并打开文档', result.preview, result);
    ok('界面和普通设置均不含凭据', result.noToken && !JSON.stringify(settings).includes('skill-fixture-secret'), result);
    replay.mark('project-reopened');
    await runPage('PV.cloud.setProject(' + JSON.stringify(f.ws) + ')');
    await runPage(`(async()=>{await waitFor(()=>document.querySelector('.cloud-fav'));document.querySelector('.cloud-fav').click();await waitFor(()=>document.querySelector('#cols .col[data-col="1"] .col-list .row')?.textContent.includes('参考资料'));})()`);
    eq('切项目后复用本机授权，不重复打开浏览器', opened.length, 1);
    await runPage(`(async()=>{document.querySelector('[data-network-add]').click();document.querySelector('[data-cloud-add]').click();await waitFor(()=>document.querySelector('[data-cloud-logout]'));document.querySelector('[data-cloud-logout]').click();await waitFor(()=>document.querySelector('.cloud-message')?.textContent.includes('已退出'));document.querySelector('[data-cloud-close]').click();})()`);
    await waitUntil(() => replay.calls.some((c) => c.method === 'kdocsLogout'), 'kdocsLogout');
    ok('界面退出请求宿主清除安全存储', true);
    await runPage(`(async()=>{document.querySelector('.cloud-fav').click();await waitFor(()=>document.querySelector('[data-cloud-reconnect]'));})()`);
    ok('登录失效时提供重新连接入口', await runPage('!!document.querySelector(".col-note.is-error")&&!!document.querySelector("[data-cloud-reconnect]")'));
    await runPage(`document.querySelector('[data-cloud-reconnect]').click();true`);
    await waitPage(runPage, '!!document.querySelector(".cloud-connect")');
    await runPage('document.querySelector("[data-cloud-close]").click();true');
    eqJson('页面发出的调用都对得上宿主录制', replay.unmatched(), []);
    stub.install(ipcMain, ['openExternalUrl', 'setState', 'directoryCall']);
    await runPage('PV.cloud.setProject(' + JSON.stringify(f.ws) + ')'); await clearPinnedColumns(runPage);
    openWorkspace(f.ws); await waitStubbedRows(runPage);
  });
  await run('R1', '全局刷新只重读变化的预览', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['refresh.md']);
    let version = 1;
    let reads = 0;
    stubRead(() => { reads++; return { text: '# VERSION_' + version, size: version, mtime: version }; });
    stub.handle(ipcMain, 'stat', () => ({ size: version, mtime: version }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    await runPage(`(async()=>{
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('refresh.md')).click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('VERSION_1'));
      document.querySelector('#btn-refresh').click();
      await waitFor(()=>!document.querySelector('#btn-refresh').disabled);
    })()`);
    eq('无变化时不重新读取正文', reads, 1);
    version = 2;
    await runPage(`(async()=>{
      document.querySelector('#btn-refresh').click();
      await waitFor(()=>document.querySelector('.prose')?.textContent.includes('VERSION_2'));
      await waitFor(()=>!document.querySelector('#btn-refresh').disabled);
    })()`);
    eq('变化后重新读取一次', reads, 2);
    stub.handle(ipcMain, 'stat', () => ({ size: 0, mtime: 0 }));
  });

  await run('F1', '预览内查找：命中、切走自动关、固定时跟过去', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['doc.md', 'code.js']);
    // ipcMain.handle 的监听器第一个参数是 event，路径在第二个
    stubRead((_e, p) => ({
      text: /\.md$/.test(String(p)) ? 'ZEBRA one\n\nZEBRA two\n' : 'const a = 1;\n'.repeat(3000) + 'const ZEBRA = 1;\n',
      size: 24
    }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const f1 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      const openFindBar=()=>document.querySelector('.find-bar:not([hidden])');
      const clickRow=(n)=>[...document.querySelectorAll('.row')].find(e=>e.textContent.includes(n)).click();
      const ctrlF=()=>document.dispatchEvent(new KeyboardEvent('keydown',
        {key:'f',ctrlKey:true,bubbles:true,cancelable:true}));
      const search=(q)=>{const i=openFindBar().querySelector('.find-input');
        i.value=q; i.dispatchEvent(new Event('input',{bubbles:true}));};

      clickRow('doc.md');
      await waitFor(()=>pane().querySelector('.prose') && /ZEBRA/.test(pane().textContent));
      ctrlF();
      await waitFor(()=>openFindBar());
      const opened=!!openFindBar();
      search('ZEBRA');
      await waitFor(()=>pane().querySelectorAll('mark.find-hit').length===2);
      const hits=pane().querySelectorAll('mark.find-hit').length;
      const count=openFindBar().querySelector('.find-count').textContent;
      openFindBar().querySelector('[data-find="next"]').click();
      await waitFor(()=>openFindBar().querySelector('.find-count').textContent==='2/2');
      const afterNext=openFindBar().querySelector('.find-count').textContent;

      // 查找覆盖虚拟滚动之外的源码行，并保留当前查询词。
      clickRow('code.js');
      await waitFor(()=>pane().querySelector('.codeview mark.is-current'));
      const closedOnCode=!!openFindBar() && openFindBar().querySelector('.find-count').textContent==='1/1';
      const codeView=!!pane().querySelector('.codeview');

      // 回到 Markdown 再查一次，这次固定住：正文与查找条一起搬到新列
      clickRow('doc.md');
      await waitFor(()=>pane().querySelector('.prose') && /ZEBRA/.test(pane().textContent));
      ctrlF();
      await waitFor(()=>openFindBar());
      search('ZEBRA');
      await waitFor(()=>pane().querySelectorAll('mark.find-hit').length===2);
      pane().querySelector('button[data-act="pin"]').click();
      await waitFor(()=>{const p=document.querySelector('.pane.is-pinned');
        return p && p.querySelectorAll('mark.find-hit').length===2;});
      const pin=document.querySelector('.pane.is-pinned');
      const pbar=pin.querySelector('.find-bar');
      const carried=!!pbar && !pbar.hidden && pbar.querySelector('.find-input').value==='ZEBRA';
      const pinHits=pin.querySelectorAll('mark.find-hit').length;
      return {opened, hits, count, afterNext, closedOnCode, codeView, carried, pinHits};
    })()`);
    ok('Ctrl+F 打开查找条', f1.opened, f1);
    eq('命中数正确', f1.hits, 2);
    eq('计数显示 1/2', f1.count, '1/2');
    eq('下一个匹配后计数变 2/2', f1.afterNext, '2/2');
    ok('源码查找定位到第 3001 行的匹配', f1.closedOnCode && f1.codeView, f1);
    ok('固定时查询词跟到新列', f1.carried, f1);
    eq('固定列里的命中重新落上', f1.pinHits, 2);
    await clearPinnedColumns(runPage);
  });

  await run('F2', '代码块异步高亮不吞掉查找命中', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['fence.md']);
    // 用一个本套件还没加载过的语言 + 较长的代码块，让分词晚于查找落点
    const filler = Array.from({ length: 5000 }, (_, i) => 'local v' + i + ' = f(' + i + ') + ' + i).join('\n');
    const doc = 'ZEBRA outside\n\n```lua\n-- ZEBRA inside\n' + filler + '\n```\n';
    stubRead(() => ({ text: doc, size: doc.length }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const f2 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      const bar=()=>document.querySelector('.find-bar:not([hidden])');
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('fence.md')).click();
      await wait(50);
      document.dispatchEvent(new KeyboardEvent('keydown',
        {key:'f',ctrlKey:true,bubbles:true,cancelable:true}));
      await wait(40);
      const input=bar().querySelector('.find-input');
      input.value='ZEBRA'; input.dispatchEvent(new Event('input',{bubbles:true}));
      await wait(40);
      const before=pane().querySelectorAll('mark.find-hit').length;
      const fenceSpansBefore=!!pane().querySelector('.md-code span');
      await waitFor(()=>pane().querySelector('.md-code span')
        && pane().querySelectorAll('.md-code mark.find-hit').length>=1, 10000);
      return {
        before: before,
        fenceSpansBefore: fenceSpansBefore,
        after: pane().querySelectorAll('mark.find-hit').length,
        inFence: pane().querySelectorAll('.md-code mark.find-hit').length,
        count: bar().querySelector('.find-count').textContent,
        highlighted: !!pane().querySelector('.md-code span')
      };
    })()`);
    ok('查找先于高亮落点', f2.before >= 1 && !f2.fenceSpansBefore, f2);
    ok('代码块最终被高亮', f2.highlighted, f2);
    eq('高亮替换后命中没有丢', f2.after, f2.before);
    ok('代码块里的命中还在', f2.inFence >= 1, f2);
    eq('计数与命中一致', f2.count, '1/' + f2.after);
  });

  await run('P1', '图片列：连续预览、缩放、切走自动退出', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['a.svg', 'b.svg', 'c.svg', 'note.md']);
    stubRead(() => ({ text: 'NOTE_BODY\n', size: 10 }));
    const svg = 'data:image/svg+xml,' + encodeURIComponent(
      '<svg xmlns="http://www.w3.org/2000/svg" width="80" height="60"><rect width="80" height="60" fill="#369"/></svg>');
    stub.handle(ipcMain, 'previewUrl', () => ({ url: svg }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const p1 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      const clickRow=(n)=>[...document.querySelectorAll('.row')].find(e=>e.textContent.includes(n)).click();

      clickRow('a.svg');
      await waitFor(()=>pane().querySelector('.img-wrap'));
      const single=!!pane().querySelector('.img-wrap');

      pane().querySelector('button[data-act="seq"]').click();
      await waitFor(()=>pane().querySelectorAll('.imgseq-item').length===3);
      const items=pane().querySelectorAll('.imgseq-item').length;
      const current=pane().querySelectorAll('.imgseq-item.is-current').length;

      pane().querySelector('button[data-act="zoom-in"]').click();
      await waitFor(()=>pane().querySelector('[data-act="zoom-reset"]').textContent==='100%');
      const zoom=pane().querySelector('[data-act="zoom-reset"]').textContent;

      // 切到非图片：连续预览自动退出
      clickRow('note.md');
      await waitFor(()=>pane().querySelector('.prose') && !pane().querySelector('.imgseq'));
      return {
        single, items, current, zoom,
        seqExited: pane().querySelector('.imgseq') === null,
        switchedToText: !!pane().querySelector('.prose')
      };
    })()`);
    ok('单张图片渲染成 .img-wrap', p1.single, p1);
    eq('连续预览列出同目录三张图', p1.items, 3);
    eq('连续预览只标出当前那一张', p1.current, 1);
    eq('放大一档显示 100%', p1.zoom, '100%');
    ok('切到非图片时退出连续预览', p1.seqExited && p1.switchedToText, p1);
  });

  await run('P2', '晚到的旧图片请求不污染缩放状态', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['x.svg', 'y.svg']);
    const svg = (w, h, fill) => 'data:image/svg+xml,' + encodeURIComponent(
      '<svg xmlns="http://www.w3.org/2000/svg" width="' + w + '" height="' + h + '">'
      + '<rect width="' + w + '" height="' + h + '" fill="' + fill + '"/></svg>');
    const urlX = svg(40, 30, '#369');
    const urlY = svg(80, 60, '#c33');
    stub.handle(ipcMain, 'previewUrl', async (_e, p) => {
      const name = path.basename(String(p));
      if (name === 'x.svg') await sleep(600);
      return { url: name === 'x.svg' ? urlX : urlY };
    });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const p2 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      const clickRow=(n)=>[...document.querySelectorAll('.row')].find(e=>e.textContent.includes(n)).click();
      const t0=Date.now();
      clickRow('x.svg');
      await wait(50);
      clickRow('y.svg');
      await waitFor(()=>pane().querySelector('.img-wrap img'));
      const left=650-(Date.now()-t0);
      if(left>0) await wait(left);
      pane().querySelector('[data-act="zoom-reset"]').click();
      await wait(80);
      pane().querySelector('button[data-act="zoom-in"]').click();
      await wait(200);
      const img=pane().querySelector('.img-wrap img');
      return {
        alt: img ? img.alt : null,
        width: img ? img.style.width : null,
        imgs: pane().querySelectorAll('.img-wrap img').length
      };
    })()`);
    eq('正文显示的是后选中的图片', p2.alt, 'y.svg');
    eq('只保留一张图片元素', p2.imgs, 1);
    eq('缩放作用在可见图片上（80px 宽）', p2.width, '80px');
  });

  await run('E1', 'SVG 编辑：改字、拖动、缩放、删除与撤销都写回', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const svgPath = path.join(f.ws, 'fig.svg');
    const source = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200" viewBox="0 0 400 200">'
      + '<rect id="bg" width="400" height="200" fill="#fff"/>'
      + '<rect id="box" x="40" y="40" width="120" height="60" fill="#eef"/>'
      + '<text x="100" y="70" text-anchor="middle" font-size="16" fill="#111">Alpha</text>'
      + '<rect id="gone" x="240" y="40" width="80" height="60" fill="#fee"/>'
      + '<text x="280" y="70" text-anchor="middle" font-size="16" fill="#111">Beta</text>'
      + '</svg>';
    stubList(f.ws, ['fig.svg']);
    stubRead(() => ({ text: source, size: source.length, mtime: 1 }));
    stub.handle(ipcMain, 'previewUrl', () => ({ url: 'data:image/svg+xml,%3Csvg%2F%3E' }));
    const writes = [];
    stub.handle(ipcMain, 'writeSvg', (_e, p, content, expected) => {
      writes.push({ path: p, content: content, expected: expected });
      return { ok: true, size: content.length, mtime: 1000 + writes.length };
    });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const e1 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pe=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:9,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const click=async(el)=>{const r=el.getBoundingClientRect();
        const x=r.left+r.width/2,y=r.top+r.height/2;
        pe('pointerdown',el,x,y); pe('pointerup',window,x,y); await wait(60);};
      const key=async(el,k,extra)=>{el.dispatchEvent(new KeyboardEvent('keydown',
        Object.assign({key:k,bubbles:true,cancelable:true},extra||{}))); await wait(60);};
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      const root=()=>pane().querySelector('.svg-stage svg');

      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('fig.svg')).click();
      await waitFor(()=>pane().querySelector('[data-act="svg-edit"]'));
      pane().querySelector('[data-act="svg-edit"]').click();
      await waitFor(()=>root());
      const mounted=!!root();

      // 双击改字
      const alpha=[...root().querySelectorAll('text')].find(t=>t.textContent==='Alpha');
      alpha.dispatchEvent(new MouseEvent('dblclick',{bubbles:true,cancelable:true}));
      await waitFor(()=>pane().querySelector('.svg-textinput'));
      const input=pane().querySelector('.svg-textinput');
      const inputShown=!!input;
      if(input){ input.value='Alpha2';
        input.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true})); }
      await waitFor(()=>[...root().querySelectorAll('text')].some(t=>t.textContent==='Alpha2')
        && pane().querySelector('.svg-status').textContent==='已保存');

      // 拖动矩形：框里的文字跟着走
      let box=root().querySelector('#box');
      await click(box);
      let br=box.getBoundingClientRect();
      pe('pointerdown',box,br.left+br.width/2,br.top+br.height/2);
      pe('pointermove',window,br.left+br.width/2+30,br.top+br.height/2+20);
      pe('pointerup',window,br.left+br.width/2+30,br.top+br.height/2+20);
      await waitFor(()=>{const b=root().querySelector('#box');
        const t=[...root().querySelectorAll('text')].find(t=>t.textContent==='Alpha2');
        return (b.getAttribute('transform')||'').indexOf('translate')>=0
          && (t.getAttribute('transform')||'').indexOf('translate')>=0;});
      const movedBox=(box.getAttribute('transform')||'').indexOf('translate')>=0;
      const movedText=([...root().querySelectorAll('text')]
        .find(t=>t.textContent==='Alpha2').getAttribute('transform')||'').indexOf('translate')>=0;

      // 缩放矩形：拖右下角
      box=root().querySelector('#box');
      await click(box);
      const w0=Number(box.getAttribute('width'));
      const grip=pane().querySelector('.svg-grip[data-h="se"]');
      const g=grip.getBoundingClientRect();
      pe('pointerdown',grip,g.left+g.width/2,g.top+g.height/2);
      pe('pointermove',window,g.left+g.width/2+50,g.top+g.height/2+30);
      pe('pointerup',window,g.left+g.width/2+50,g.top+g.height/2+30);
      await waitFor(()=>Number(root().querySelector('#box').getAttribute('width'))>w0);
      const w1=Number(root().querySelector('#box').getAttribute('width'));

      // 删除矩形：框里的文字一起删；Ctrl+Z 一起回来
      await click(root().querySelector('#gone'));
      await key(pane().querySelector('.svg-edit'),'Delete');
      await waitFor(()=>!root().querySelector('#gone')
        && ![...root().querySelectorAll('text')].some(t=>t.textContent==='Beta'));
      const afterDelete={
        rect:!!root().querySelector('#gone'),
        beta:!![...root().querySelectorAll('text')].find(t=>t.textContent==='Beta')
      };
      await key(pane().querySelector('.svg-edit'),'z',{ctrlKey:true});
      await waitFor(()=>root().querySelector('#gone')
        && [...root().querySelectorAll('text')].some(t=>t.textContent==='Beta'));
      const afterUndo={
        rect:!!root().querySelector('#gone'),
        beta:!![...root().querySelectorAll('text')].find(t=>t.textContent==='Beta')
      };

      return {mounted,inputShown,labels:[...root().querySelectorAll('text')].map(t=>t.textContent),
        movedBox,movedText,w0,w1,afterDelete,afterUndo,
        status:pane().querySelector('.svg-status').textContent};
    })()`);
    ok('SVG 以可编辑 DOM 挂载', e1.mounted, e1);
    ok('双击文字出现输入框', e1.inputShown, e1);
    ok('文字改完落在 DOM 里', e1.labels.indexOf('Alpha2') >= 0, e1.labels);
    ok('拖矩形时框里的文字一起移动', e1.movedBox && e1.movedText, e1);
    ok('拖右下角能放大矩形', e1.w1 > e1.w0, { w0: e1.w0, w1: e1.w1 });
    ok('删除矩形时框里的文字一起删掉',
      !e1.afterDelete.rect && !e1.afterDelete.beta, e1.afterDelete);
    ok('撤销后矩形与文字一起回来',
      e1.afterUndo.rect && e1.afterUndo.beta, e1.afterUndo);
    eq('最后一次保存成功', e1.status, '已保存');
    ok('改动确实走了保存通道', writes.length >= 4, writes.length);
    ok('只写当前这个 SVG', writes.every((w) => w.path === svgPath), writes.map((w) => w.path));
    ok('第一次保存带上读取时的版本',
      writes[0] && writes[0].expected && writes[0].expected.mtime === 1,
      writes[0] && writes[0].expected);
    const last = writes[writes.length - 1] || { content: '' };
    ok('写回的内容包含改后的文字', last.content.indexOf('Alpha2') >= 0, last.content.slice(0, 120));
    ok('撤销后的内容包含被恢复的矩形与文字',
      last.content.indexOf('id="gone"') >= 0 && last.content.indexOf('Beta') >= 0,
      last.content.slice(0, 160));
  });

  await run('E3', '含脚本的 SVG 只读显示，不执行也不保存', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const source = '<svg xmlns="http://www.w3.org/2000/svg" width="200" height="100"'
      + ' onload="window.__svgEditPwned=1">'
      + '<script>window.__svgEditPwned=2</script>'
      + '<style>@import url(file:///C:/secret.css);</style>'
      + '<a href="javascript:window.__svgEditPwned=3">'
      + '<rect id="r" x="10" y="10" width="40" height="30" fill="url(file:///C:/secret.svg#p)"/></a>'
      + '<image href="relative.png" width="5" height="5"/>'
      + '</svg>';
    stubList(f.ws, ['risky.svg']);
    stubRead(() => ({ text: source, size: source.length, mtime: 1 }));
    stub.handle(ipcMain, 'previewUrl', () => ({ url: 'data:image/svg+xml,%3Csvg%2F%3E' }));
    const writes = [];
    stub.handle(ipcMain, 'writeSvg', (_e, p, content) => {
      writes.push({ path: p, content: content });
      return { ok: true, size: content.length, mtime: 2 };
    });
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const e3 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const pane=()=>document.querySelector('.pane:not(.is-pinned)');
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('risky.svg')).click();
      await waitFor(()=>pane().querySelector('[data-act="svg-edit"]'));
      pane().querySelector('[data-act="svg-edit"]').click();
      await waitFor(()=>pane().querySelector('.svg-stage svg'));
      const root=pane().querySelector('.svg-stage svg');
      const rect=root && root.querySelector('#r');
      const r=rect && rect.getBoundingClientRect();
      if (rect) {
        rect.dispatchEvent(new PointerEvent('pointerdown',{bubbles:true,cancelable:true,
          pointerId:3,button:0,buttons:1,clientX:r.left+5,clientY:r.top+5}));
        rect.dispatchEvent(new PointerEvent('pointerup',{bubbles:true,cancelable:true,
          pointerId:3,button:0,buttons:0,clientX:r.left+5,clientY:r.top+5}));
      }
      pane().querySelector('.svg-edit').dispatchEvent(new KeyboardEvent('keydown',
        {key:'Delete',bubbles:true,cancelable:true}));
      await wait(50);
      return {
        mounted: !!root,
        risky: !!pane().querySelector('.svg-edit.is-risky'),
        status: pane().querySelector('.svg-status').textContent,
        script: !!(root && root.querySelector('script')),
        onload: root ? root.getAttribute('onload') : 'NO_ROOT',
        href: root && root.querySelector('a') ? root.querySelector('a').getAttribute('href') : null,
        fill: root && root.querySelector('#r') ? root.querySelector('#r').getAttribute('fill') : 'NO_RECT',
        imgHref: root && root.querySelector('image') ? root.querySelector('image').getAttribute('href') : 'NO_IMAGE',
        style: !!(root && root.querySelector('style')),
        rectStill: !!(root && root.querySelector('#r')),
        pwned: window.__svgEditPwned
      };
    })()`);
    ok('编辑器仍然挂载（只读显示）', e3.mounted, e3);
    ok('标成只读模式', e3.risky && e3.status === '只读', e3);
    ok('脚本元素已被摘掉', !e3.script, e3);
    eq('事件属性已被摘掉', e3.onload, null);
    eq('javascript: 链接已被摘掉', e3.href, null);
    eq('表现属性里的外部 url() 被摘掉', e3.fill, null);
    eq('相对资源引用被摘掉', e3.imgHref, null);
    ok('@import 的 <style> 整块被摘掉', !e3.style, e3);
    ok('只读模式下 Delete 不删形状', e3.rectStill, e3);
    ok('脚本没有执行', e3.pwned === undefined || e3.pwned === null, e3.pwned);
    eq('只读模式不会写文件', writes.length, 0);
  });

  await run('E4', '真实鼠标双击文字能打开输入框', async () => {
    const f = await prepare();
    const runPage = await renderer();
    const source = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200" viewBox="0 0 400 200">'
      + '<rect width="400" height="200" fill="#fff"/>'
      + '<text x="200" y="100" text-anchor="middle" font-size="20" fill="#111">Alpha</text>'
      + '</svg>';
    stubList(f.ws, ['dbl.svg']);
    stubRead(() => ({ text: source, size: source.length, mtime: 1 }));
    stub.handle(ipcMain, 'previewUrl', () => ({ url: 'data:image/svg+xml,%3Csvg%2F%3E' }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const pt = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      [...document.querySelectorAll('.row')].find(e=>e.textContent.includes('dbl.svg')).click();
      await waitFor(()=>document.querySelector('.pane:not(.is-pinned) [data-act="svg-edit"]'));
      document.querySelector('.pane:not(.is-pinned) [data-act="svg-edit"]').click();
      await waitFor(()=>document.querySelectorAll('.svg-stage svg text').length>0);
      const text=[...document.querySelectorAll('.svg-stage svg text')].find(t=>t.textContent==='Alpha');
      if (!text) return { error: 'NO_TEXT' };
      const r=text.getBoundingClientRect();
      return { x:r.left+r.width/2, y:r.top+r.height/2, w:r.width, h:r.height };
    })()`);
    ok('找到可双击的文字', pt && !pt.error && pt.w > 0 && pt.h > 0, pt);
    const x = Math.round(pt.x);
    const y = Math.round(pt.y);
    const ev = (type, clickCount) => createdWin.webContents.sendInputEvent({
      type: type, x: x, y: y, button: 'left', clickCount: clickCount
    });
    ev('mouseDown', 1); ev('mouseUp', 1);
    await sleep(50);
    ev('mouseDown', 2); ev('mouseUp', 2);
    await waitPage(runPage, "!!document.querySelector('.svg-textinput')");
    const dbl = await runPage(`(() => {
      const i=document.querySelector('.svg-textinput');
      return { input:!!i, value:i?i.value:null,
        active:document.activeElement?document.activeElement.className:null };
    })()`);
    ok('真实双击打开输入框', dbl.input, dbl);
    eq('输入框带着原文', dbl.value, 'Alpha');
    eq('焦点在输入框上', dbl.active, 'svg-textinput');
  });

  await run('P3', '拖动抓手换位置；临时列拖到右侧自动固定', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['alpha.md', 'beta.md', 'gamma.md']);
    stubRead((_e, p) => ({ text: path.basename(String(p)).toUpperCase(), size: 10 }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const p3 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const clickRow=(n)=>[...document.querySelectorAll('.row')].find(e=>e.textContent.includes(n)).click();
      const pin=()=>document.querySelector('.pane:not(.is-pinned) button[data-act="pin"]').click();
      // DOM 顺序是创建顺序，视觉顺序看 flex 排出来的 left
      const pinnedNames=()=>[...document.querySelectorAll('.pane.is-pinned')]
        .sort((a,b)=>a.getBoundingClientRect().left-b.getBoundingClientRect().left)
        .map(e=>e.querySelector('.pv-nm').textContent.trim());
      const headOf=(name)=>[...document.querySelectorAll('.pane.is-pinned .pv-head')]
        .find(h=>h.querySelector('.pv-nm').textContent.trim()===name);
      const gripOf=(name)=>headOf(name).querySelector('.pv-grip');
      const ev=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:7,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const drag=(from,to,fx)=>{
        const g=gripOf(from).getBoundingClientRect(), b=headOf(to).getBoundingClientRect();
        const sy=g.top+g.height/2, ty=b.top+8, x2=b.left+b.width*fx;
        const panes=document.querySelector('#panes');
        ev('pointerdown',gripOf(from),g.left+g.width/2,sy);
        ev('pointermove',panes,g.left+g.width/2+10,sy);   // 越过 4px 阈值，进入拖动
        ev('pointermove',panes,x2,ty);                    // 移过目标列的中点
        ev('pointerup',panes,x2,ty);
        return wait(150);
      };

      clickRow('alpha.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='alpha.md';});
      pin();
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length>=1);
      clickRow('beta.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='beta.md';});
      pin();
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length>=2);
      const before=pinnedNames();                         // 新固定的在左边
      await drag('beta.md','alpha.md',0.9);
      const after=pinnedNames();

      // 临时列的抓手拖到右侧：这一次落点会把它固定成最后一列
      clickRow('gamma.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='gamma.md';});
      const tg=document.querySelector('.pane:not(.is-pinned) .pv-grip');
      const tr=tg.getBoundingClientRect();
      const bh=headOf('beta.md').getBoundingClientRect();
      const panes=document.querySelector('#panes');
      ev('pointerdown',tg,tr.left+tr.width/2,tr.top+tr.height/2);
      ev('pointermove',panes,tr.left+tr.width/2+10,tr.top+tr.height/2);
      ev('pointermove',panes,bh.left+bh.width*0.9,bh.top+8);
      ev('pointerup',panes,bh.left+bh.width*0.9,bh.top+8);
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length>=3
        && !!document.querySelector('.pane:not(.is-pinned)')
        && document.querySelector('.pane:not(.is-pinned)').hidden);
      const temp=document.querySelector('.pane:not(.is-pinned)');
      return {before, after, final:pinnedNames(), tempHidden:!!temp && temp.hidden,
        toastText:document.querySelector('#toast').textContent};
    })()`);
    eqJson('新固定的列排在左边', p3.before, ['beta.md', 'alpha.md']);
    eqJson('把左列拖到右列之后，顺序互换', p3.after, ['alpha.md', 'beta.md']);
    eqJson('临时列拖到右侧后固定成最后一列', p3.final, ['alpha.md', 'beta.md', 'gamma.md']);
    ok('自动固定后临时列收起', p3.tempHidden, p3);
    ok('提示已固定临时列', p3.toastText.indexOf('已固定：gamma.md') >= 0, p3.toastText);
    await clearPinnedColumns(runPage);
  });

  await run('P4', '拖到列的下 1/3 分屏；取消一格后恢复单格；临时列也能分屏', async () => {
    const f = await prepare();
    const runPage = await renderer();
    stubList(f.ws, ['alpha.md', 'beta.md', 'gamma.md']);
    stubRead((_e, p) => ({ text: path.basename(String(p)).toUpperCase(), size: 10 }));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    const p4 = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const clickRow=(n)=>[...document.querySelectorAll('.row')].find(e=>e.textContent.includes(n)).click();
      const pin=()=>document.querySelector('.pane:not(.is-pinned) button[data-act="pin"]').click();
      const paneOf=(name)=>[...document.querySelectorAll('.pane.is-pinned')]
        .find(p=>p.querySelector('.pv-nm').textContent.trim()===name);
      const ev=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:9,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const dragGripTo=(grip,x,y)=>{
        const r=grip.getBoundingClientRect(), panes=document.querySelector('#panes');
        ev('pointerdown',grip,r.left+r.width/2,r.top+r.height/2);
        ev('pointermove',panes,r.left+r.width/2+8,r.top+r.height/2);
        ev('pointermove',panes,x,y);
        ev('pointerup',panes,x,y);
      };
      const splitPanes=()=>{
        const col=document.querySelector('.pane-col.is-split');
        if(!col) return [];
        return [...col.querySelectorAll('.pane')].map(p=>({
          name:p.querySelector('.pv-nm').textContent.trim(),
          top:p.getBoundingClientRect().top,
          w:p.getBoundingClientRect().width
        })).sort((a,b)=>a.top-b.top);
      };

      clickRow('alpha.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='alpha.md';});
      pin();
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length>=1);
      clickRow('beta.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='beta.md';});
      pin();
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length>=2);
      const ar=paneOf('alpha.md').getBoundingClientRect();
      dragGripTo(paneOf('beta.md').querySelector('.pv-grip'),
        ar.left+ar.width/2, ar.top+ar.height*0.85);
      await waitFor(()=>document.querySelector('.pane-col.is-split'));
      const split=!!document.querySelector('.pane-col.is-split');
      const panes=splitPanes();
      const visibleCols=[...document.querySelectorAll('.pane-col')].filter(c=>!c.hidden).length;

      // 分屏里取消下面那一格：列还在，恢复成一格
      paneOf('beta.md').querySelector('button[data-act="pin"]').click();
      await waitFor(()=>!document.querySelector('.pane-col.is-split'));
      const afterUnpin={
        split:document.querySelectorAll('.pane-col.is-split').length,
        pinned:[...document.querySelectorAll('.pane.is-pinned')]
          .map(p=>p.querySelector('.pv-nm').textContent.trim())
      };

      // 临时列：拖到 alpha 那一列的下 1/3，直接固定并分屏
      clickRow('gamma.md');
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='gamma.md';});
      const tempGrip=document.querySelector('.pane:not(.is-pinned) .pv-grip');
      const ar2=paneOf('alpha.md').getBoundingClientRect();
      dragGripTo(tempGrip, ar2.left+ar2.width/2, ar2.top+ar2.height*0.85);
      await waitFor(()=>!!document.querySelector('.pane-col.is-split')
        && !!document.querySelector('.pane:not(.is-pinned)')
        && document.querySelector('.pane:not(.is-pinned)').hidden);
      const tempSplit=splitPanes();
      const temp=document.querySelector('.pane:not(.is-pinned)');
      return {
        split:split, panes:panes, visibleCols:visibleCols,
        afterUnpin:afterUnpin,
        tempSplit:tempSplit, tempHidden:!!temp && temp.hidden,
        toastText:document.querySelector('#toast').textContent
      };
    })()`);
    ok('下 1/3 落点形成分屏', p4.split, p4);
    eqJson('一列里上 alpha 下 beta', p4.panes.map((p) => p.name), ['alpha.md', 'beta.md']);
    ok('分屏两格同宽', p4.panes.length === 2 && Math.abs(p4.panes[0].w - p4.panes[1].w) < 2, p4.panes);
    eq('分屏不增加列数', p4.visibleCols, 1);
    eq('取消分屏里的一格后列还在', p4.afterUnpin.split, 0);
    eqJson('只留下 alpha', p4.afterUnpin.pinned, ['alpha.md']);
    eqJson('临时列拖到 alpha 下 1/3 后上下分屏', p4.tempSplit.map((p) => p.name), ['alpha.md', 'gamma.md']);
    ok('临时列分屏后收起', p4.tempHidden, p4);
    ok('提示已分屏', p4.toastText.indexOf('已分屏：gamma.md') >= 0, p4.toastText);
    await clearPinnedColumns(runPage);
  });

  await run('P5', '切项目再回来：固定列、宽度、分屏比例与模式都恢复', async () => {
    const a = freshDir('layout-a');
    const b = freshDir('layout-b');
    const runPage = await renderer();
    // 同一个窗口里切换两个工作区；列表按目录返回不同文件，读内容用桩
    stub.handle(ipcMain, 'list', (_e, dir) => {
      const isA = path.basename(String(dir)).toLowerCase() === 'layout-a';
      const files = isA ? ['alpha.md', 'beta.md'] : ['other.md'];
      return { entries: files.map((name) => ({
        name: name, path: path.join(dir, name), isDir: false, kind: 'md'
      })) };
    });
    stubRead((_e, p) => ({ text: path.basename(String(p)).toUpperCase(), size: 10 }));
    createdWin.setSize(1200, 820);
    await sleep(80);

    const openRoot = async (dir, row) => {
      openWorkspace(dir);
      await waitPage(runPage, `[...document.querySelectorAll('.col[data-col="0"] .row .nm')]
        .some(e=>e.textContent===${JSON.stringify(row)})`);
    };

    await openRoot(a, 'alpha.md');
    const savedA = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const row=(n)=>[...document.querySelectorAll('.col[data-col="0"] .row')]
        .find(e=>e.querySelector('.nm').textContent===n);
      const temp=()=>document.querySelector('.pane:not(.is-pinned)');
      const paneOf=(n)=>[...document.querySelectorAll('.pane.is-pinned')]
        .find(p=>p.querySelector('.pv-nm').textContent.trim()===n);
      const pin=()=>temp().querySelector('[data-act="pin"]').click();
      const waitTemp=(n)=>waitFor(()=>{const el=temp() && temp().querySelector('.pv-nm');
        return el && el.textContent.trim()===n;});
      const waitPins=(n)=>waitFor(()=>document.querySelectorAll('.pane.is-pinned').length===n);
      const ev=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:21,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const columns=()=>[...document.querySelectorAll('.pane-col')].filter(c=>!c.hidden)
        .sort((x,y)=>x.getBoundingClientRect().left-y.getBoundingClientRect().left)
        .map(c=>{
          const ps=[...c.querySelectorAll('.pane')]
            .sort((x,y)=>x.getBoundingClientRect().top-y.getBoundingClientRect().top);
          const stack=c.querySelector('.pane-stack').getBoundingClientRect();
          return {
            names:ps.map(p=>p.querySelector('.pv-nm').textContent.trim()),
            w:Math.round(c.getBoundingClientRect().width),
            split:c.classList.contains('is-split'),
            mode:ps[0].querySelector('.codeview')?'source':'preview',
            ratio:c.classList.contains('is-split')
              ? Math.round(ps[0].getBoundingClientRect().height/stack.height*100)/100 : null
          };
        });

      row('alpha.md').click(); await waitTemp('alpha.md'); pin(); await waitPins(1);
      row('beta.md').click(); await waitTemp('beta.md'); pin(); await waitPins(2);
      paneOf('beta.md').querySelector('[data-mode="source"]').click();
      await waitFor(()=>paneOf('beta.md').querySelector('.codeview'));
      // 最左列往左拖：把 beta 这一列加宽
      const col=paneOf('beta.md').closest('.pane-col');
      const grip=col.querySelector('.pane-resize');
      const gr=grip.getBoundingClientRect();
      const panes=document.querySelector('#panes');
      const x=Math.round(gr.left+2), y=Math.round(gr.top+gr.height/2);
      ev('pointerdown',grip,x,y);
      ev('pointermove',panes,x-40,y);
      ev('pointerup',panes,x-40,y);
      await wait(80);
      return columns();
    })()`);
    eqJson('A 项目两列顺序为新固定在前', savedA.map((c) => c.names[0]), ['beta.md', 'alpha.md']);
    eq('A 项目 beta 是源码模式', savedA[0].mode, 'source');

    await openRoot(b, 'other.md');
    const firstB = await runPage(`(async()=>{
      const waitForPins=(n)=>waitFor(()=>document.querySelectorAll('.pane.is-pinned').length===n);
      const pinned=()=>[...document.querySelectorAll('.pane.is-pinned')]
        .map(p=>p.querySelector('.pv-nm').textContent.trim());
      const before=pinned();
      const row=[...document.querySelectorAll('.col[data-col="0"] .row')]
        .find(e=>e.querySelector('.nm').textContent==='other.md');
      row.click();
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='other.md';});
      document.querySelector('.pane:not(.is-pinned) [data-act="pin"]').click();
      await waitForPins(1);
      return { before: before, after: pinned() };
    })()`);
    eqJson('切到 B 时 A 的固定列先清掉', firstB.before, []);
    eqJson('B 项目自己的固定列', firstB.after, ['other.md']);

    await openRoot(a, 'alpha.md');
    const backA = await runPage(`(async()=>{
      const waitPins=(n)=>waitFor(()=>document.querySelectorAll('.pane.is-pinned').length===n);
      const paneOf=(n)=>[...document.querySelectorAll('.pane.is-pinned')]
        .find(p=>p.querySelector('.pv-nm').textContent.trim()===n);
      const columns=()=>[...document.querySelectorAll('.pane-col')].filter(c=>!c.hidden)
        .sort((x,y)=>x.getBoundingClientRect().left-y.getBoundingClientRect().left)
        .map(c=>{
          const ps=[...c.querySelectorAll('.pane')]
            .sort((x,y)=>x.getBoundingClientRect().top-y.getBoundingClientRect().top);
          return {
            names:ps.map(p=>p.querySelector('.pv-nm').textContent.trim()),
            w:Math.round(c.getBoundingClientRect().width),
            split:c.classList.contains('is-split'),
            mode:ps[0].querySelector('.codeview')?'source':'preview'
          };
        });
      await waitPins(2);
      await waitFor(()=>paneOf('beta.md').querySelector('.codeview'));
      return columns();
    })()`);
    eqJson('切回 A 后固定列顺序恢复', backA.map((c) => c.names[0]), ['beta.md', 'alpha.md']);
    ok('切回 A 后列宽恢复',
      backA.length === savedA.length
        && savedA.every((c, i) => Math.abs(c.w - backA[i].w) <= 1),
      { saved: savedA.map((c) => c.w), restored: backA.map((c) => c.w) });
    eq('切回 A 后 beta 仍是源码模式', backA[0].mode, 'source');

    const splitA = await runPage(`(async()=>{
      const wait=(ms)=>new Promise(r=>setTimeout(r,ms));
      const paneOf=(n)=>[...document.querySelectorAll('.pane.is-pinned')]
        .find(p=>p.querySelector('.pv-nm').textContent.trim()===n);
      const ev=(type,el,x,y)=>el.dispatchEvent(new PointerEvent(type,{
        bubbles:true,cancelable:true,pointerId:23,button:0,
        buttons:type==='pointerup'?0:1,clientX:x,clientY:y}));
      const columns=()=>[...document.querySelectorAll('.pane-col')].filter(c=>!c.hidden)
        .map(c=>{
          const ps=[...c.querySelectorAll('.pane')]
            .sort((x,y)=>x.getBoundingClientRect().top-y.getBoundingClientRect().top);
          const stack=c.querySelector('.pane-stack').getBoundingClientRect();
          return {
            names:ps.map(p=>p.querySelector('.pv-nm').textContent.trim()),
            w:Math.round(c.getBoundingClientRect().width),
            split:c.classList.contains('is-split'),
            mode:ps[0].querySelector('.codeview')?'source':'preview',
            ratio:c.classList.contains('is-split')
              ? Math.round(ps[0].getBoundingClientRect().height/stack.height*100)/100 : null
          };
        });
      const panes=document.querySelector('#panes');
      const br=paneOf('beta.md').getBoundingClientRect();
      const grip=paneOf('alpha.md').querySelector('.pv-grip');
      const gr=grip.getBoundingClientRect();
      ev('pointerdown',grip,gr.left+gr.width/2,gr.top+gr.height/2);
      ev('pointermove',panes,gr.left+gr.width/2+8,gr.top+gr.height/2);
      ev('pointermove',panes,br.left+br.width/2,br.top+br.height*0.85);
      ev('pointerup',panes,br.left+br.width/2,br.top+br.height*0.85);
      await waitFor(()=>document.querySelector('.pane-col.is-split'));
      const splitEl=document.querySelector('.pane-col.is-split .pane-split');
      const sr=splitEl.getBoundingClientRect();
      const sx=Math.round(sr.left+sr.width/2), sy=Math.round(sr.top+sr.height/2);
      ev('pointerdown',splitEl,sx,sy);
      ev('pointermove',panes,sx,sy+50);
      ev('pointerup',panes,sx,sy+50);
      await wait(80);
      return columns();
    })()`);
    eq('A 项目分屏后只留一列', splitA.length, 1);
    eqJson('分屏上下顺序 beta / alpha', splitA[0].names, ['beta.md', 'alpha.md']);
    ok('分屏比例已调整', splitA[0].ratio > 0.55, splitA[0]);

    await openRoot(b, 'other.md');
    const secondB = await runPage(`(async()=>{
      await waitFor(()=>document.querySelectorAll('.pane.is-pinned').length===1);
      return {
        names:[...document.querySelectorAll('.pane.is-pinned')]
          .map(p=>p.querySelector('.pv-nm').textContent.trim()),
        split:!!document.querySelector('.pane-col.is-split')
      };
    })()`);
    eqJson('B 项目没有被 A 的分屏影响', secondB.names, ['other.md']);
    eq('B 项目仍是单列', secondB.split, false);

    await openRoot(a, 'alpha.md');
    const finalA = await runPage(`(async()=>{
      const waitForPins=(n)=>waitFor(()=>document.querySelectorAll('.pane.is-pinned').length===n);
      const paneOf=(n)=>[...document.querySelectorAll('.pane.is-pinned')]
        .find(p=>p.querySelector('.pv-nm').textContent.trim()===n);
      await waitForPins(2);
      await waitFor(()=>document.querySelector('.pane-col.is-split'));
      await waitFor(()=>paneOf('beta.md').querySelector('.codeview'));
      const c=document.querySelector('.pane-col.is-split');
      const ps=[...c.querySelectorAll('.pane')]
        .sort((x,y)=>x.getBoundingClientRect().top-y.getBoundingClientRect().top);
      const stack=c.querySelector('.pane-stack').getBoundingClientRect();
      return {
        names:ps.map(p=>p.querySelector('.pv-nm').textContent.trim()),
        w:Math.round(c.getBoundingClientRect().width),
        mode:ps[0].querySelector('.codeview')?'source':'preview',
        ratio:Math.round(ps[0].getBoundingClientRect().height/stack.height*100)/100
      };
    })()`);
    eqJson('切回 A 后分屏上下顺序恢复', finalA.names, ['beta.md', 'alpha.md']);
    eq('切回 A 后 beta 仍是源码模式', finalA.mode, 'source');
    eq('切回 A 后分屏列宽恢复', finalA.w, splitA[0].w);
    ok('切回 A 后分屏比例恢复',
      Math.abs(finalA.ratio - splitA[0].ratio) <= 0.02,
      { saved: splitA[0].ratio, restored: finalA.ratio });
  });

  await run('P6', '关掉的临时预览列切项目回来仍保持关闭', async () => {
    const a = freshDir('closed-a');
    const b = freshDir('closed-b');
    const runPage = await renderer();
    stub.handle(ipcMain, 'list', (_e, dir) => {
      const isA = path.basename(String(dir)).toLowerCase() === 'closed-a';
      return { entries: (isA ? ['one.md'] : ['two.md']).map((name) => ({
        name: name, path: path.join(dir, name), isDir: false, kind: 'md'
      })) };
    });
    stubRead(() => ({ text: 'BODY', size: 4 }));

    const openRoot = async (dir, row) => {
      openWorkspace(dir);
      await waitPage(runPage, `[...document.querySelectorAll('.col[data-col="0"] .row .nm')]
        .some(e=>e.textContent===${JSON.stringify(row)})`);
    };

    await openRoot(a, 'one.md');
    const closed = await runPage(`(async()=>{
      [...document.querySelectorAll('.col[data-col="0"] .row')]
        .find(e=>e.querySelector('.nm').textContent==='one.md').click();
      await waitFor(()=>{const n=document.querySelector('.pane:not(.is-pinned) .pv-nm');
        return n && n.textContent.trim()==='one.md';});
      document.querySelector('.pane:not(.is-pinned) [data-act="close"]').click();
      await waitFor(()=>PV.pane.previewOpen()===false);
      return { open: PV.pane.previewOpen(), hidden: !!document.querySelector('#preview').hidden };
    })()`);
    eq('关掉临时预览后状态是收起', closed.open, false);
    ok('关掉后预览区隐藏', closed.hidden, closed);

    await openRoot(b, 'two.md');
    await openRoot(a, 'one.md');
    const back = await runPage(`(async()=>{
      await waitFor(()=>{const r=document.querySelector('.row.is-sel .nm');
        return r && r.textContent==='one.md';});
      return {
        open: PV.pane.previewOpen(),
        hidden: !!document.querySelector('#preview').hidden,
        tempHidden: !!document.querySelector('.pane:not(.is-pinned)').hidden
      };
    })()`);
    eq('切回 A 后仍是收起状态', back.open, false);
    ok('切回 A 后预览区没有自己展开', back.hidden && back.tempHidden, back);

    const reopened = await runPage(`(async()=>{
      [...document.querySelectorAll('.col[data-col="0"] .row')]
        .find(e=>e.querySelector('.nm').textContent==='one.md').click();
      await waitFor(()=>PV.pane.previewOpen()
        && !document.querySelector('#preview').hidden
        && !document.querySelector('.pane:not(.is-pinned)').hidden);
      return {
        open: PV.pane.previewOpen(),
        name: document.querySelector('.pane:not(.is-pinned) .pv-nm').textContent.trim()
      };
    })()`);
    eq('用户主动点文件仍会打开临时预览', reopened.open, true);
    eq('打开的还是选中的文件', reopened.name, 'one.md');
  });

  await run('D4', '云文件夹右键刷新，仅失效目标目录', async () => {
    const runPage = await renderer(), ws = freshDir('cloud-cache-ui');
    const replay = stub.replay(ipcMain, ipcFixture('d4-cloud-refresh.json'));
    const refreshed = () => replay.calls.filter((c) => c.method === 'list' && c.args.refresh === true).map((c) => c.args.nodeId);
    stubList(ws, ['cache.md']); stubRead(() => ({ text: '# C', size: 4 })); openWorkspace(ws);
    await waitPage(runPage, 'document.querySelector(".col-list .nm")?.textContent==="cache.md"');
    const menu = await runPage(`(async()=>{
      const rowAt=(col,name)=>[...document.querySelectorAll('#cols .col[data-col="'+col+'"] .col-list .row')].find(e=>e.textContent.includes(name));
      const menuOn=(el)=>{const r=el.getBoundingClientRect();el.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:r.x+20,clientY:r.y+15}));};
      await waitFor(()=>document.querySelector('.cloud-fav'));document.querySelector('.cloud-fav').click();
      await waitFor(()=>document.querySelectorAll('#cols .col[data-col="1"] .col-list .row').length===3);
      menuOn(rowAt(1,'子目录'));
      await waitFor(()=>document.querySelector('.cloud-context-menu'));
      const label=document.querySelector('.cloud-context-menu').textContent.includes('刷新此文件夹');
      const inside=await new Promise(r=>{const el=document.querySelector('.cloud-context-menu'),b=el.getBoundingClientRect();r(b.x>=0&&b.y>=0&&b.right<=innerWidth&&b.bottom<=innerHeight&&el.contains(document.activeElement));});
      document.querySelector('.cloud-context-menu').dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true}));
      await waitFor(()=>!document.querySelector('.cloud-context-menu'));
      const escaped=!document.querySelector('.cloud-context-menu')&&!!document.querySelector('#cols .col[data-col="0"]');
      menuOn(rowAt(1,'子目录'));
      await waitFor(()=>document.querySelector('.cloud-context-menu'));
      document.querySelector('.cloud-context-menu button').blur();
      [...document.querySelectorAll('.cloud-context-menu button')].find(b=>b.textContent.includes('刷新此文件夹')).click();
      await waitFor(()=>document.querySelectorAll('.cloud-context-menu').length===0);
      return {label,inside,escaped};
    })()`);
    ok('文件夹右键提供刷新菜单', menu.label, menu);
    ok('菜单保持在视口内且首项可键盘操作', menu.inside, menu);
    ok('Esc 只关闭右键菜单', menu.escaped, menu);
    await waitUntil(() => refreshed().length === 1, 'folder refresh');
    eqJson('右键刷新只向宿主请求目标文件夹', refreshed(), ['teamChild']);
    await runPage(`(async()=>{
      const rowAt=(col,name)=>[...document.querySelectorAll('#cols .col[data-col="'+col+'"] .col-list .row')].find(e=>e.textContent.includes(name));
      rowAt(1,'子目录').click();
      await waitFor(()=>rowAt(2,'子目录文档'));
    })()`);
    eqJson('打开刷新过的子目录不再追加刷新请求', refreshed(), ['teamChild']);
    await runPage('document.querySelector("#btn-refresh").click();true');
    await waitUntil(() => refreshed().length === 2, 'app refresh');
    await waitPage(runPage, '!document.querySelector("#btn-refresh").disabled');
    eqJson('应用级刷新只重读当前栏', refreshed(), ['teamChild', 'teamChild']);
    await runPage(`(async()=>{
      const fav=document.querySelector('.cloud-fav'),r=fav.getBoundingClientRect();
      fav.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,clientX:r.x+20,clientY:r.y+15}));
      await waitFor(()=>document.querySelector('.cloud-context-menu'));
      [...document.querySelectorAll('.cloud-context-menu button')].find(b=>b.textContent.includes('刷新此目录')).click();
      return true;
    })()`);
    await waitUntil(() => refreshed().length >= 4, 'mount refresh');
    eqJson('快捷访问右键刷新请求根目录并同步当前栏', refreshed().slice(2).sort(), ['teamChild', 'teamFolderX']);
    ok('快捷访问根目录刷新后仍显示云栏', await runPage('!!document.querySelector(".col-badge")'));
    await runPage('document.querySelector("[data-crumb=\\"-1\\"]").click();true');
    await waitPage(runPage, '[...document.querySelectorAll(".row:not(.fav-row)")].some(e=>e.textContent.includes("cache.md"))');
    eqJson('页面发出的调用都对得上宿主录制', replay.unmatched(), []);
    stub.install(ipcMain, ['directoryCall']);
    await runPage('PV.cloud.setProject(' + JSON.stringify(ws) + ')');
  });
  await run('L1', '销毁窗格终止异步渲染资源创建', async () => {
    const f = await prepare(), runPage = await renderer();
    stubList(f.ws, ['lifecycle.svg']);
    const source = '<svg xmlns="http://www.w3.org/2000/svg"><text>Alive</text></svg>';
    let release, started = false;
    stubRead(() => { started = true; return new Promise((resolve) => { release = () => resolve({ text:source,size:source.length,mtime:1 }); }); });
    stub.handle(ipcMain, 'previewUrl', () => ({url:'data:image/svg+xml,%3Csvg/%3E'}));
    openWorkspace(f.ws);
    await waitStubbedRows(runPage);
    await runPage(`(async()=>{
      PV.pane.setPreviewOpen(true);
      document.querySelector('.col .row').click();
      PV.pane.pinCurrent();
      window.__removedPane = PV.pane.allPanes().find(p=>p.pinned);
      const pane=window.__removedPane;
      pane.svgEdit=true; pane.svgEditPath=pane.node.path;
      PV.pane.renderPane(pane,true);
      return true;
    })()`);
    await waitPage(async () => started, 'true');
    await runPage('PV.pane.unpinPane(window.__removedPane); true');
    release();
    await waitPage(runPage, 'window.__removedPane.pending === 0');
    const result = await runPage('({phase:__removedPane.lifecycle,view:!!__removedPane.view,editor:!!__removedPane.body.querySelector(".svg-edit")})');
    eq('窗格进入 destroyed 终态', result.phase, 'destroyed');
    ok('晚到 SVG 不挂载编辑器或监听资源', !result.view && !result.editor, result);
    stubRead(() => ({text:'safe',size:4,mtime:1}));
  });

  await run('L2', 'SVG 写入中撤销，以及取消手势回滚', async () => {
    const f = await prepare(), runPage = await renderer();
    const source = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200" viewBox="0 0 400 200"><rect id="box" x="30" y="30" width="100" height="60" fill="red"/><text x="50" y="50">Original</text></svg>';
    stubList(f.ws, ['save-race.svg']); stubRead(() => ({text:source,size:source.length,mtime:1}));
    const writes = []; let release;
    stub.handle(ipcMain, 'writeSvg', (_e, p, content, expected) => {
      writes.push({content,expected});
      if (writes.length === 1) return new Promise((resolve) => { release = () => resolve({ok:true,size:content.length,mtime:2}); });
      return {ok:true,size:content.length,mtime:3};
    });
    openWorkspace(f.ws); await waitStubbedRows(runPage);
    await runPage(`(async()=>{
      document.querySelector('.col .row').click();
      await waitFor(()=>document.querySelector('[data-act="svg-edit"]'));
      document.querySelector('[data-act="svg-edit"]').click();
      await waitFor(()=>document.querySelector('.svg-stage svg'));
      const text=document.querySelector('.svg-stage text');
      text.dispatchEvent(new MouseEvent('dblclick',{bubbles:true}));
      const input=document.querySelector('.svg-textinput'); input.value='Changed';
      input.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));
      return true;
    })()`);
    await waitPage(async () => !!release, 'true');
    await runPage(`document.querySelector('[data-svg="undo"]').click(); true`);
    eq('撤销后旧写入仍在途，不显示已保存', await runPage('document.querySelector(".svg-status").textContent'), '保存中…');
    release();
    await waitPage(runPage, 'document.querySelector(".svg-status").textContent === "已保存"');
    eq('撤销后的版本仍通过写入通道', writes.length, 2);
    ok('最终磁盘内容回到 Original', writes[1].content.includes('Original') && !writes[1].content.includes('Changed'), writes[1]);
    eq('第二次写入使用第一次提交的新基线', writes[1].expected.mtime, 2);
    const cancel = await runPage(`(()=>{
      const results=[];
      const pe=(type,el,x,y,id=92)=>el.dispatchEvent(new PointerEvent(type,{bubbles:true,cancelable:true,pointerId:id,buttons:1,clientX:x,clientY:y}));
      const root=()=>document.querySelector('.svg-stage svg');
      const wrap=document.querySelector('.svg-edit');
      const before=root().outerHTML;
      for(const ending of ['pointercancel','blur','lostpointercapture']) {
        const box=root().querySelector('#box'),r=box.getBoundingClientRect();
        pe('pointerdown',box,r.x+5,r.y+5); pe('pointermove',window,r.x+35,r.y+25);
        const moved=root().outerHTML!==before;
        if(ending==='blur') window.dispatchEvent(new Event('blur'));
        else pe(ending,ending==='pointercancel'?window:wrap,r.x+35,r.y+25);
        results.push({ending,moved,restored:root().outerHTML===before,redo:!document.querySelector('[data-svg="redo"]').disabled});
      }
      // 矩形 resize 也必须恢复，且不新增保存。
      const box=root().querySelector('#box'),r=box.getBoundingClientRect();
      pe('pointerdown',box,r.x+5,r.y+5); pe('pointerup',window,r.x+5,r.y+5);
      const grip=document.querySelector('.svg-grip[data-h="se"]'),g=grip.getBoundingClientRect();
      pe('pointerdown',grip,g.x,g.y); pe('pointermove',window,g.x+30,g.y+20);
      const resized=Number(root().querySelector('#box').getAttribute('width'))>100;
      pe('pointercancel',window,g.x+30,g.y+20);
      return {results,resized,resizeRestored:root().outerHTML===before};
    })()`);
    ok('每类取消先实际移动，再恢复 DOM 和 redo 历史', cancel.results.every((r)=>r.moved && r.restored && r.redo), cancel);
    ok('缩放取消恢复原始尺寸', cancel.resized && cancel.resizeRestored, cancel);
    eq('被取消的手势不发起保存', writes.length, 2);
    await clearPinnedColumns(runPage);
  });

  await run('L3', 'A→B→A 旧列表、元信息与导航恢复隔离', async () => {
    const a = freshDir('epoch-a'), b = freshDir('epoch-b'), runPage = await renderer();
    const entry=(dir,name,isDir=false)=>({path:path.join(dir,name),name,isDir,kind:isDir?'folder':'md'});
    let release, firstId, secondId, aCalls = 0;
    stub.handle(ipcMain, 'list',(_e,dir,requestId)=>{
      if(dir===a && ++aCalls===1) { firstId=requestId; return new Promise(resolve=>{release=()=>resolve({entries:[entry(a,'OLD.md')]});}); }
      if(dir===a) {secondId=requestId;return {entries:[entry(a,'NEW.md')]};}
      return {entries:[entry(b,'B.md')]};
    });
    stubRead(()=>({text:'# New document',size:14,mtime:1}));
    await runPage('PV.projects.load([]); true');
    openWorkspace(a);
    await waitPage(async()=>!!release,'true');
    openWorkspace(b);
    await waitPage(runPage,'[...document.querySelectorAll(".col .row .nm")].some(e=>e.textContent==="B.md")');
    openWorkspace(a);
    await waitPage(runPage,'[...document.querySelectorAll(".col .row .nm")].some(e=>e.textContent==="NEW.md")');
    release();
    await runPage('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
    eq('旧 A 的响应不覆盖新 A 列表',await runPage('[...document.querySelectorAll(".col:first-child .col-list .nm")].map(e=>e.textContent).join(",")'),'NEW.md');
    ok('重建同路径后请求编号仍递增', secondId>firstId,{firstId,secondId});
    await runPage('window.__metas=[]; window.__setMeta=PV.body.setMeta; PV.body.setMeta=(m)=>{__metas.push(m);__setMeta(m);}; true');
    createdWin.webContents.send('pv:meta',{dir:a,requestId:firstId,metas:{old:true}});
    createdWin.webContents.send('pv:meta',{dir:a,requestId:secondId,metas:{fresh:true}});
    await waitPage(runPage,'__metas.length>0');
    eq('仅接受当前列表所属的元信息',await runPage('JSON.stringify(__metas)'),'[{"fresh":true}]');
    await runPage('PV.body.setMeta=__setMeta; true');

    // 恢复子目录过程中用户点了根目录文件，旧恢复不能再选回保存的文件/布局。
    openWorkspace(b);
    await waitPage(runPage,'[...document.querySelectorAll(".col .row .nm")].some(e=>e.textContent==="B.md")');
    const sub=path.join(a,'sub'); let releaseSub;
    await runPage(`PV.projects.load([{path:${JSON.stringify(a)},name:'A',nav:{path:[${JSON.stringify(a)},${JSON.stringify(sub)}],sel:${JSON.stringify(path.join(sub,'saved.md'))},mode:'source',layout:{pins:[{w:350,panes:[{path:${JSON.stringify(path.join(a,'pinned.md'))},kind:'md'}]}]}}}]); true`);
    stub.handle(ipcMain, 'list',(_e,dir)=>dir===sub?new Promise(resolve=>{releaseSub=()=>resolve({entries:[entry(sub,'saved.md')]});}):{entries:[entry(a,'sub',true),entry(a,'manual.md')]});
    openWorkspace(a);
    await waitPage(async()=>!!releaseSub,'true');
    await runPage('[...document.querySelectorAll(".col:first-child .row")].find(e=>e.querySelector(".nm")?.textContent==="manual.md").click(); true');
    releaseSub();
    await runPage('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
    eq('用户的新选择优先于旧导航恢复',await runPage('PV.pane.allPanes()[0].node.name'),'manual.md');
    eq('旧布局不会在新选择后恢复',await runPage('PV.pane.allPanes().filter(p=>p.pinned).length'),0);
    eq('旧 source 模式不会覆盖新预览',await runPage('PV.pane.modeOf(PV.pane.allPanes()[0])'),'preview');
  });

  await run('L4', '遮挡所有权、图片选择归属与布局取消', async () => {
    const runPage = await renderer(), f=await prepare();
    stubList(f.ws,['overlay.md']); stubRead(()=>({text:'overlay',size:7,mtime:1}));
    openWorkspace(f.ws);await waitStubbedRows(runPage);
    const visibility=await runPage(`(()=>{
      const temp=PV.pane.allPanes()[0];
      temp.node={kind:'web',url:'https://example.test/',path:'https://example.test/',name:'web'};
      temp.el.hidden=false;document.querySelector('#preview').hidden=false; document.querySelector('#welcome').hidden=true;
      const releases=[PV.web.acquireOcclusion(),PV.web.acquireOcclusion(),PV.web.acquireDragHide()];
      PV.web.sync();const both=document.body.classList.contains('has-web');
      releases[0]();releases[0]();PV.web.sync();const one=document.body.classList.contains('has-web');
      releases[1]();PV.web.sync();const drag=document.body.classList.contains('has-web');
      releases[2]();PV.web.sync();const free=document.body.classList.contains('has-web');
      PV.pane.resetTemp();PV.pane.renderPreview();return {both,one,drag,free};
    })()`);
    ok('独立租约及幂等释放保持其他遮挡',!visibility.both&&!visibility.one&&!visibility.drag,visibility);
    ok('最后一个 owner 释放后恢复网页',visibility.free,visibility);
    const cancel=await runPage(`(()=>{
      const grip=document.querySelector('.panel-resize'),r=grip.getBoundingClientRect();
      const pe=(type,id,y)=>grip.dispatchEvent(new PointerEvent(type,{bubbles:true,pointerId:id,button:0,clientY:y}));
      pe('pointerdown',44,r.y); pe('pointermove',45,r.y+50);
      const ignored=grip.getBoundingClientRect().y===r.y;
      pe('pointermove',44,r.y+25);pe('pointercancel',44,r.y+25);
      const cleaned=!document.body.classList.contains('resizing-v')&&!grip.classList.contains('is-drag');
      const y=grip.getBoundingClientRect().y;pe('pointermove',44,r.y+90);
      return {ignored,cleaned,stopped:grip.getBoundingClientRect().y===y};
    })()`);
    ok('左栏拒绝其他指针，并在取消后释放拖动状态',cancel.ignored&&cancel.cleaned&&cancel.stopped,cancel);

    let releaseIcon;
    stub.handle(ipcMain, 'pickProjectIcon',()=>new Promise(resolve=>{releaseIcon=()=>resolve({dataUrl:'data:image/png;base64,AA=='});}));
    await runPage(`PV.projects.load([{path:${JSON.stringify(f.ws)},name:'A'},{path:${JSON.stringify(path.join(f.ws,'other'))},name:'B'}]);
      document.querySelector('.proj-tile').dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true}));
      document.querySelector('.pj-more').click();
      document.querySelector('[data-act="image"]').click(); true`);
    await waitPage(async()=>!!releaseIcon,'true');
    await runPage(`document.querySelectorAll('.proj-tile')[1].dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true})); true`);
    releaseIcon();
    await runPage('new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))');
    ok('旧图片选择结果不能写入新项目',await runPage('PV.projects.list().every(p=>!p.icon)'));
    ok('旧结果不关闭新的 picker',await runPage('!!document.querySelector(".pj-pop")'));
    await runPage('document.dispatchEvent(new KeyboardEvent("keydown",{key:"Escape",bubbles:true})); true');
  });

  if (createdWin) createdWin.destroy();
  done();
}

app.whenReady()
  .then(main)
  .catch((err) => { console.error(err); process.exitCode = 1; })
  .then(() => app.exit(process.exitCode || 0));
