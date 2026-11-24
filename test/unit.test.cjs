'use strict';

/**
 * 不需要 Electron 的用例，毫秒级，迭代时优先跑这个。
 *
 *   S2  Markdown 渲染：链接协议白名单、属性转义、普通语法不退化
 *   S3  工作区路径边界：assertAllowed 按真实路径比较
 *   S4  渲染进程不能自行扩大授权根：offerRoot / isOfferedRoot
 *   S5  切换工作区后旧工作区不再可读：resetAllowedRoots
 *   S6  渲染进程提交的设置：字段白名单、窗口几何、项目路径校验
 *   S7  界面层路径比较：分隔符等价、大小写、相对根各段与排序
 *   S14 SVG 最新版本串行保存状态与竞态
 *   S15 晚到 stat 的工作区、销毁与保存基线隔离
 *
 * 跑法：npm run test:unit                     全跑
 *       npm run test:unit -- --only=S2        只跑一段
 *       npm run test:unit -- --list           列出段落 id
 */

const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { ROOT, run, ok, eq, eqJson, done, freshDir, linkDir, sseFrame } = require('./helpers.cjs');

/**
 * 在沙箱里加载渲染进程的 IIFE 模块。
 * 它们只通过 window.PV 互相引用，沙箱里让 window 指向自己即可，
 * 不用把宿主进程的全局变量弄脏。共享契约要按 index.html 的顺序先加载。
 */
function loadRenderer() {
  const sandbox = { pv: { platform: process.platform } };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(
    fs.readFileSync(path.join(ROOT, 'src/shared/contracts.js'), 'utf8'),
    sandbox, { filename: 'contracts.js' });
  for (const file of ['paths.js', 'highlight.js', 'markdown.js']) {
    const code = fs.readFileSync(path.join(ROOT, 'src/renderer', file), 'utf8');
    vm.runInContext(code, sandbox, { filename: file });
  }
  return sandbox;
}

(async () => {
  await run('S2', 'Markdown 链接与转义', () => {
    const toHtml = loadRenderer().PV.markdown.toHtml;

    eq('属性转义同时处理单双引号',
      loadRenderer().PV.highlight.escapeAttr('<a b="c" \'d\'>'),
      '&lt;a b=&quot;c&quot; &#39;d&#39;&gt;');

    const injected = toHtml('[click](#"onclick="window.__x=1)');
    ok('引号逃不出 href 属性（没有 on* 属性）', !/\son[a-z]+\s*=/i.test(injected), injected);
    ok('payload 被关在 href 值里', injected.indexOf('href="#%22onclick=') >= 0, injected);

    for (const bad of ['javascript:1', 'JaVaScRiPt:1', 'data:text/html,x', 'vbscript:1', 'file:///etc/passwd']) {
      const html = toHtml('[x](' + bad + ')');
      ok('不生成危险协议链接：' + bad, html.indexOf('<a ') < 0, html);
    }

    const good = toHtml('[a](https://e.example/x?y=1&z=2) [b](mailto:x@e.example) [c](./rel.md) [d](#sec)');
    eq('白名单内的链接都保留', (good.match(/<a /g) || []).length, 4);
    ok('查询串里的 & 没有被破坏', good.indexOf('y=1&amp;z=2') >= 0, good);

    ok('原始 HTML 仍被转义', toHtml('<img src=x onerror=1>').indexOf('&lt;img') >= 0);

    const front = toHtml('---\nname: <script>\nversion: 2.7.5\n---\n# Body');
    ok('front matter 不执行 HTML 并保留正文', front.includes('md-frontmatter') && front.includes('&lt;script&gt;') && front.includes('<h1>Body</h1>'), front);
    ok('没有闭合的分隔线不吞掉正文', toHtml('---\nplain').includes('plain'));
    const paths = loadRenderer().PV.paths;
    eq('相对链接解析父目录与编码空格', paths.resolveLink('/ws/docs/a.md', '../b%20c.md'), '/ws/b c.md');
    eq('无效编码不能生成路径', paths.resolveLink('/ws/a.md', '%zz'), null);

    // 图片：地址由主进程解析成 pv://；没有解析结果就落成占位，渲染器不猜路径
    const md = loadRenderer().PV.markdown;
    const imgMap = new Map([['figures/a b.png', {
      src: 'figures/a b.png', url: 'pv://local/C%3A/p/figures/a%20b.png?v=1-2'
    }]]);
    const img = md.toHtml('![分层 × 出包](<figures/a b.png> "图 <&>")', imgMap);
    ok('图片渲染成 <img>，地址用主进程给的 pv://',
      /<img src="pv:\/\/local\/[^"]+\?v=1-2"/.test(img), img);
    ok('alt 与标题都进了属性并转义',
      img.indexOf('alt="分层 × 出包"') >= 0 && img.indexOf('title="图 &lt;&amp;&gt;"') >= 0, img);
    ok('图片带懒加载', img.indexOf('loading="lazy"') >= 0, img);
    ok('不残留 !', img.indexOf('!') < 0, img);

    const remote = md.toHtml('![x](https://e.example/a.png?x=1&y=2)', imgMap);
    ok('远程图片直接用原地址（& 转义）',
      remote.indexOf('src="https://e.example/a.png?x=1&amp;y=2"') >= 0, remote);

    const protoRel = md.toHtml('![x](//host/x.png)');
    ok('协议相对地址按 https 处理（file:// 宿主里不会变成 file://主机名）',
      protoRel.indexOf('src="https://host/x.png"') >= 0, protoRel);

    for (const bad of ['javascript:1', 'data:image/png;base64,AA', 'file:///etc/passwd', 'vbscript:1']) {
      const html = md.toHtml('![x](' + bad + ')');
      ok('不生成图片：' + bad, html.indexOf('<img') < 0, html);
      ok('也不留下半截链接：' + bad, html.indexOf('<a ') < 0, html);
    }

    const miss = md.toHtml('![缺失](figures/nope.png)');
    ok('没有解析结果时落成占位（不产出 <img>）',
      miss.indexOf('<img') < 0 && miss.indexOf('md-img-missing') >= 0, miss);
    ok('占位里写明原因', miss.indexOf('无法读取') >= 0, miss);
    const gone = md.toHtml('![没了](figures/gone.png)',
      new Map([['figures/gone.png', { src: 'figures/gone.png', error: 'ENOENT' }]]));
    ok('主进程报 ENOENT 时占位写「文件不存在」', gone.indexOf('文件不存在') >= 0, gone);
    const denied = md.toHtml('![越界](../outside/x.png)',
      new Map([['../outside/x.png', { src: '../outside/x.png', error: 'EACCES_ROOT' }]]));
    ok('越界图片的占位写明不在工作区内', denied.indexOf('不在工作区内') >= 0, denied);

    const linkedImg = md.toHtml('[![a](<figures/a b.png>)](https://e.example)', imgMap);
    ok('图片可以嵌在链接文字里',
      /<a href="https:\/\/e\.example"[^>]*><img /.test(linkedImg), linkedImg);
    ok('行内代码里的图片语法不会变成图片',
      md.toHtml('`![a](<figures/a b.png>)`', imgMap).indexOf('<img') < 0);

    eqJson('imageSources 只收本地地址、去重、跳过代码块', md.imageSources([
      '![a](x.png)', '![](https://e.example/y.png)', '',
      '```', '![](skip.png)', '```', '',
      '![a](x.png)', '![b](<my fig.png>)'
    ].join('\n')), ['x.png', 'my fig.png']);

    const rich = toHtml([
      '# H', '', '**粗** *斜* `码` ~~删~~', '',
      '- a', '- b', '', '> q', '',
      '| a | b |', '| --- | --- |', '| 1 | 2 |', '',
      '```js', 'const x = 1;', '```'
    ].join('\n'));
    ok('标题', rich.indexOf('<h1>') >= 0);
    ok('加粗 / 斜体 / 行内代码 / 删除线',
      /<strong>/.test(rich) && /<em>/.test(rich) && /<code>/.test(rich) && /<del>/.test(rich));
    eq('列表项', (rich.match(/<li>/g) || []).length, 2);
    ok('引用', rich.indexOf('<blockquote>') >= 0);
    eq('表格单元', (rich.match(/<td>/g) || []).length, 2);
    ok('围栏代码块', rich.indexOf('md-code') >= 0);
    ok('链接文字里的行内样式仍然生效',
      toHtml('[**粗** 和 `码`](https://x.example)').indexOf('<code>码</code>') >= 0);
    ok('占位符不漏进输出', !/[\u0000\u0001]/.test(rich + injected + img + miss + linkedImg));

    // 行内代码占位符不能落进 href：否则回填 <code> 时会把代码里的引号带进属性
    const codeInUrl = toHtml('[x](http://a`"onclick="window.__x=1//`)');
    ok('地址里含行内代码时不生成链接', codeInUrl.indexOf('<a ') < 0, codeInUrl);
    ok('代码里的引号被转义成实体', codeInUrl.indexOf('&quot;onclick=') >= 0, codeInUrl);
    ok('协议名里夹控制字符不生成链接',
      toHtml('[x](java\u0001script:1)').indexOf('<a ') < 0);
  });

  await run('S3', '工作区路径边界', async () => {
    const fsApi = require(path.join(ROOT, 'test/host/fs-api.js'));

    const ws = freshDir('ws');
    const outside = freshDir('outside');
    const sibling = freshDir('ws-evil');
    fs.writeFileSync(path.join(outside, 'marker.txt'), 'OUTSIDE');
    fs.writeFileSync(path.join(sibling, 'marker.txt'), 'SIBLING');
    fs.writeFileSync(path.join(ws, 'inside.txt'), 'INSIDE');

    const linked = linkDir(outside, path.join(ws, 'linked'));
    ok('能建出目录链接（junction）', linked);

    await fsApi.allowRoot(ws);
    const read = (p) => fsApi.readFileForPreview(p).then((r) => r.text || r.error, (e) => e.code);

    eq('工作区内的文件可读', await read(path.join(ws, 'inside.txt')), 'INSIDE');
    if (linked) {
      eq('链接指向外部时被拒', await read(path.join(ws, 'linked', 'marker.txt')), 'EACCES_ROOT');
    }
    eq('未授权目录被拒', await read(path.join(outside, 'marker.txt')), 'EACCES_ROOT');
    eq('前缀相同的兄弟目录被拒（不是裸前缀比较）',
      await read(path.join(sibling, 'marker.txt')), 'EACCES_ROOT');
    if (process.platform === 'win32') {
      eq('Windows 上大小写不同的同一路径仍放行',
        await fsApi.assertAllowed(path.join(ws.toUpperCase(), 'inside.txt')).then(() => 'ok', (e) => e.code),
        'ok');
    }

    const entries = (await fsApi.listDir(ws)).entries;
    ok('列表里越界链接标成 blocked',
      !!((entries.find((e) => e.name === 'linked') || {}).blocked));
    ok('普通条目不带 blocked',
      !((entries.find((e) => e.name === 'inside.txt') || {}).blocked));

    eq('assertAllowed 返回真实路径（调用方拿到的就是校验过的那一份）',
      await fsApi.assertAllowed(path.join(ws, 'inside.txt')),
      fs.realpathSync(path.join(ws, 'inside.txt')));
  });

  await run('S4', '渲染进程不能自行扩大授权根', () => {
    const fsApi = require(path.join(ROOT, 'test/host/fs-api.js'));
    const sample = path.join(ROOT, 'sample-project');
    const other = path.join(ROOT, 'docs');

    eq('主进程没给过的目录打不开', fsApi.isOfferedRoot(sample), false);
    fsApi.offerRoot(sample);
    eq('给过之后可以打开', fsApi.isOfferedRoot(sample), true);
    eq('别的目录仍然打不开', fsApi.isOfferedRoot(other), false);
    eq('空值打不开', fsApi.isOfferedRoot(''), false);
    eq('路径写法归一后仍算同一个', fsApi.isOfferedRoot(path.join(sample, 'sub', '..')), true);
    if (process.platform === 'win32') {
      eq('Windows 上大小写不同仍算同一个', fsApi.isOfferedRoot(sample.toUpperCase()), true);
    }
    eq('offerRoot 返回原值（便于链式使用）', fsApi.offerRoot(sample), sample);
  });

  await run('S5', '切换工作区后旧工作区不再可读', async () => {
    const fsApi = require(path.join(ROOT, 'test/host/fs-api.js'));

    const first = freshDir('ws-first');
    const second = freshDir('ws-second');
    fs.writeFileSync(path.join(first, 'a.txt'), 'FIRST');
    fs.writeFileSync(path.join(second, 'b.txt'), 'SECOND');
    const read = (p) => fsApi.readFileForPreview(p).then((r) => r.text || r.error, (e) => e.code);

    fsApi.resetAllowedRoots();
    await fsApi.allowRoot(first);
    eq('第一个工作区可读', await read(path.join(first, 'a.txt')), 'FIRST');
    eq('第二个工作区此时不可读', await read(path.join(second, 'b.txt')), 'EACCES_ROOT');

    // openWorkspace 切换工作区时就是这两步
    fsApi.resetAllowedRoots();
    await fsApi.allowRoot(second);
    eq('切换后新工作区可读', await read(path.join(second, 'b.txt')), 'SECOND');
    eq('切换后旧工作区不再可读', await read(path.join(first, 'a.txt')), 'EACCES_ROOT');
  });

  await run('S6', '渲染进程提交的设置：字段白名单与路径校验', () => {
    const san = require(path.join(ROOT, 'test/host/state-sanitize.js'));

    const bounds = san.windowBounds({
      width: 1200, height: 800, x: 10, y: -20,
      webPreferences: { sandbox: false, nodeIntegration: true }
    });
    eqJson('窗口参数只保留几何字段', bounds, { width: 1200, height: 800, x: 10, y: -20 });
    eq('宽高不可用时返回 null', san.windowBounds({ webPreferences: { sandbox: false } }), null);
    eq('离谱的宽高被拒绝', san.windowBounds({ width: 10, height: 10 }), null);

    const offered = new Set(['C:\\ok']);
    const patch = san.sanitizePatch({
      theme: 'dark',
      previewOpen: false,
      previewWidth: 99999,
      leftSplitRatio: 5,
      window: { width: 1200, height: 800, webPreferences: { sandbox: false } },
      lastRoot: 'C:\\Windows',
      recentRoots: ['C:\\Windows'],
      projects: [
        { path: 'C:\\ok', name: 'ok', icon: { type: 'glyph', id: 'code' } },
        { path: 'C:\\Windows', name: 'bad' },
        { path: 'C:\\ok', icon: { type: 'image', data: 'data:text/html,<script>' } },
        { path: 'C:\\ok', icon: { type: 'text', text: ' 中文A ' } }
      ]
    }, (p) => offered.has(p));

    eq('不接收 window', patch.window, undefined);
    eq('不接收 lastRoot', patch.lastRoot, undefined);
    eq('不接收 recentRoots', patch.recentRoots, undefined);
    eq('普通偏好照常保存', patch.theme, 'dark');
    eq('previewWidth 有上限', patch.previewWidth, 10000);
    eq('leftSplitRatio 有范围', patch.leftSplitRatio, 0.92);
    eq('只保留主进程给过的项目', patch.projects.length, 3);
    eq('未授权的项目路径被丢弃',
      patch.projects.some((p) => p.path === 'C:\\Windows'), false);
    eq('非图片 data URL 的图标被丢弃', patch.projects[1].icon, null);
    eqJson('文字图标去掉空白并只留两个字符', patch.projects[2].icon, { type: 'text', text: '中文' });

    // 网页快捷方式：只认 http(s)，且不能借网页条目把 path 写进设置
    const webUrl = require(path.join(ROOT, 'test/host/web-url.js'));
    eq('http(s) 地址规范化', webUrl.normalizeWebUrl(' HTTP://A.EXAMPLE '), 'http://a.example/');
    eq('危险 / 本地 / 带凭据的地址一律拒绝',
      ['javascript:alert(1)', 'file:///C:/secret', 'data:text/html,x', 'ms-msdt:/id',
        'https://user:pass@a.example/', 'https://a.example/\tfoo']
        .map(webUrl.normalizeWebUrl).join('|'), '|||||');

    const list = san.sanitizeFavorites({
      'c:\\ws': [
        { path: 'C:\\ws\\a.md', name: 'a', isDir: false, kind: 'md' },
        { kind: 'web', url: 'https://example.com/doc?x=1#h', name: '文档' },
        { kind: 'web', url: 'https://example.com/doc?x=1#h', name: '重复' },
        { kind: 'web', url: 'javascript:alert(1)', name: 'bad' },
        { kind: 'web', url: 'https://example.com/no-name' },
        { kind: 'web', url: 'https://example.com/no-name', path: 'C:\\Windows\\evil' }
      ]
    })['c:\\ws'];
    eq('网页条目只留合法且去重的', list.length, 3);
    eq('网页条目保留地址 / kind / 默认域名',
      [list[1].url, list[1].kind, list[2].name].join('|'),
      'https://example.com/doc?x=1#h|web|example.com');
    eq('网页条目不带 path（不能借它注入路径）',
      list.filter((f) => f.kind === 'web' && Object.prototype.hasOwnProperty.call(f, 'path')).length, 0);
    eq('文件条目照常保留', list[0].path, 'C:\\ws\\a.md');

    // 每个项目记住的固定列布局：结构、数量与数值都要收敛
    const nav = san.sanitizeNav({
      path: ['C:\\ws'],
      sel: 'C:\\ws\\a.md',
      mode: 'source',
      layout: {
        mainFloor: 99999,
        pins: [
          { w: 100, split: 2, panes: [
            { path: 'C:\\ws\\a.md', name: 'a.md', kind: 'md', mode: 'source', zoom: 99, continuous: true },
            { kind: 'web', url: ' HTTP://EXAMPLE.com/doc ', name: '文档' },
            { path: 'C:\\ws\\third.md', kind: 'md' }
          ] },
          { w: 500, split: 0.4, panes: [] },
          { w: 500, split: 0.4, panes: [{ path: 'C:\\ws\\b.md', kind: 'evil' }] },
          { w: 500, split: 0.4, panes: [{ path: 'C:\\ws\\c.md', kind: 'md' }] },
          { w: 500, split: 0.4, panes: [{ path: 'C:\\ws\\d.md', kind: 'md' }] }
        ]
      }
    });
    eq('固定列最多 3 列', nav.layout.pins.length, 3);
    eq('空列被丢掉、每列最多 2 格', nav.layout.pins[0].panes.length, 2);
    eq('宽度 / 分屏比例 / 主栏下限都有界',
      [nav.layout.pins[0].w, nav.layout.pins[0].split, nav.layout.mainFloor].join('|'),
      '240|0.8|10000');
    eq('文件格保留模式、缩放与连续预览',
      [nav.layout.pins[0].panes[0].mode, nav.layout.pins[0].panes[0].zoom,
        nav.layout.pins[0].panes[0].continuous].join('|'),
      'source|8|true');
    eq('网页格只留规范化后的 http(s) 地址',
      [nav.layout.pins[0].panes[1].url, nav.layout.pins[0].panes[1].path,
        nav.layout.pins[0].panes[1].kind].join('|'),
      'http://example.com/doc|http://example.com/doc|web');
    eq('未知文件类型退回 txt', nav.layout.pins[1].panes[0].kind, 'txt');
    eq('只有非法网页的布局整份丢弃',
      san.sanitizeNav({ layout: { pins: [{ panes: [{ kind: 'web', url: 'javascript:alert(1)' }] }] } }).layout,
      undefined);
  });

  await run('S7', '界面层路径比较与排序', () => {
    const p = loadRenderer().PV.paths;

    eq('反斜杠与斜杠等价', p.same('C:\\ws\\a.md', 'C:/ws/a.md'), true);
    eq('Windows 上大小写不敏感、其它平台区分大小写',
      p.same('C:\\WS\\A.MD', 'c:/ws/a.md'), process.platform === 'win32');
    eq('前缀相同的兄弟目录不在根内', p.within('C:\\ws', 'C:\\ws-evil\\x'), false);
    eq('根自身算在根内', p.within('C:\\ws', 'C:/ws'), true);
    eqJson('相对根的各段', p.partsUnder('C:\\ws', 'C:/ws/docs/a.md'), ['docs', 'a.md']);
    eq('根自身没有段', p.partsUnder('C:\\ws', 'C:\\ws\\').length, 0);
    eq('界外返回 null', p.partsUnder('C:\\ws', 'D:\\other\\a.md'), null);
    eq('副标题保留原分隔符', p.relUnder('C:\\ws', 'C:\\ws\\docs\\a.md'), 'docs\\a.md');
    eq('baseName 去掉末尾分隔符', p.baseName('C:\\ws\\a.md\\'), 'a.md');
    eq('目录排在文件前', p.compareNodes({ name: 'z', isDir: true }, { name: 'a', isDir: false }) < 0, true);
    eq('数字按数值排序', p.compareNodes({ name: 'a10', isDir: false }, { name: 'a2', isDir: false }) > 0, true);
  });

  await run('S8', '外部参考目录的授权、撤销与只读边界', async () => {
    const fsApi = require('./host/fs-api');
    const { createReferenceDirs } = require('./host/reference-dirs');
    const project = freshDir('reference-project');
    const other = freshDir('reference-other');
    const external = freshDir('reference-external');
    const file = path.join(external, 'ref.svg');
    fs.writeFileSync(file, '<svg/>');
    let state = {};
    let pick = async () => external;
    const service = createReferenceDirs({ fsApi,
      store: { load: async () => state, patch: async (p) => { state = { ...state, ...p }; } },
      pick: () => pick()
    });
    fsApi.resetAllowedRoots();
    const root = await fsApi.allowRoot(project);
    service.activate(root, []);
    const added = await service.add();
    eq('选择框添加真实目录', added.dirs.length, 1);
    eq('参考文件可读取', (await fsApi.readFileForPreview(file)).text, '<svg/>');
    let error;
    try { await fsApi.writeSvgFile(file, '<svg/>', {}); } catch (err) { error = err.code; }
    eq('参考目录不可写入 SVG', error, 'EREAD_ONLY');
    await service.add();
    eq('重复目录不重复保存', service.list().length, 1);
    const prepared = await service.prepare(root);
    eq('可从主进程设置恢复目录', prepared.length, 1);
    const link = path.join(external, 'escape');
    if (linkDir(other, link)) {
      error = null;
      try { await fsApi.assertAllowed(path.join(link, 'secret')); } catch (err) { error = err.code; }
      ok('参考目录中的链接不能越界', !!error, error);
    }
    const sanitized = require('./host/state-sanitize').sanitizePatch({ referenceDirs: { [root]: [other] } }, () => true);
    eq('页面设置不能伪造参考目录授权', Object.keys(sanitized).length, 0);
    await service.remove(external);
    error = null;
    try { await fsApi.assertAllowed(file); } catch (err) { error = err.code; }
    ok('移除后立即不可读', !!error, error);
    let choose;
    pick = () => new Promise((resolve) => { choose = resolve; });
    const pending = service.add();
    fsApi.resetAllowedRoots();
    const next = await fsApi.allowRoot(other);
    service.activate(next, []);
    choose(external);
    eq('项目切换后丢弃旧选择框结果', (await pending).error, 'SUPERSEDED');
    eq('新项目没有旧项目的参考目录', service.list().length, 0);
    fsApi.resetAllowedRoots();
  });

  await run('S12', '内置金山插件：浏览器授权、目录与独立文件夹', async () => {
    const {createDirectoryPlugins,invokeDirectoryPlugin}=require('./host/directory-plugins');
    const fixture=require('./fixtures/kdocs-skill.json');
    let saved={},calls=[],clock=100000,mode='normal',secure=null;
    const api=createDirectoryPlugins({authNow:()=>clock,kdocsCredentials:{load:async()=>secure,save:async(v)=>{secure=v;return true;},remove:async()=>{secure=null;}},store:{load:async()=>saved,patch:async(p)=>{saved={...saved,...p};}},fetch:async(raw,options)=>{
      const url=new URL(raw),body=JSON.parse(options.body);calls.push({url,options,body});
      let data;
      if(url.hostname==='api.wps.cn') data=fixture.authorized;
      else data=fixture[mode]|| (body.tool==='get_file_link'?fixture.link:body.tool==='get_file_info'?(body.args.file_id==='folder_A'?fixture.folderDetails:fixture.fileDetails):body.tool==='list_files'?fixture.nestedPage:body.args.page_token?fixture.lastPage:fixture.firstPage);
      // 官方工具端点以 SSE 返回业务结果，只有交换端点返回普通 JSON。
      if(url.hostname==='api.wps.cn') return new Response(JSON.stringify(data));
      return new Response(sseFrame(data));
    }});
    api.activate('/kdocs');
    const descriptor=api.providers().find(p=>p.id==='kdocs-skill');
    ok('金山使用专用浏览器认证',descriptor.kdocsAuth&&!descriptor.browserAuth);
    eq('旧开放平台插件不再暴露',api.providers().some(p=>p.id==='kdocs-personal'),false);
    const auth=(await invokeDirectoryPlugin(api,'kdocsAuthStart',{attemptId:'login'})).value;
    ok('授权页面是官方引导页',auth.url.startsWith('https://mcp-center.wps.cn/kdocs-auth/auth-guide?auth_code='));
    clock+=1000;
    const ready=await api.kdocsAuthPoll({authId:auth.authId});
    eq('用户确认后就绪',ready.phase,'ready');
    ok('授权结果不含 token',!JSON.stringify(ready).includes('skill-fixture-secret'));
    const root=await api.connect({providerId:'kdocs-skill',rootId:'',name:'我的金山文档'});
    const first=await api.list(root.id,root.rootId,'');
    eq('根目录使用 list_my_files',calls.at(-1).body.tool,'list_my_files');
    eq('修改时间正确标准化',first.entries[0].modifiedAt,'1700000010');
    eq('原生分页标记正确',first.nextCursor,'next-page');
    const last=await api.list(root.id,root.rootId,first.nextCursor);
    eq('下一页通过官方 page_token 传递',calls.at(-1).body.args.page_token,'next-page');
    eq('分页结束',last.nextCursor,'');
    eq('不能伪造分页',(await invokeDirectoryPlugin(api,'list',{mountId:root.id,nodeId:root.rootId,cursor:'forged'})).error,'OUTSIDE_MOUNT');
    await api.list(root.id,'folder_A','');
    eq('子目录携带 drive_id',calls.at(-1).body.args.drive_id,'drive_A');
    eq('详情使用 get_file_info',(await api.details(root.id,'file_A')).name,'接口说明');
    eq('详情请求工具正确',calls.at(-1).body.tool,'get_file_info');
    const pinned=await api.pin(root.id,'folder_A');
    eq('子目录独立加入快捷访问',pinned.rootId,'folder_A');
    eq('重复添加复用原项',(await api.pin(root.id,'folder_A')).id,pinned.id);
    eq('文件不能作为目录项',(await invokeDirectoryPlugin(api,'pin',{mountId:root.id,nodeId:'file_A'})).error,'BAD_REQUEST');
    await api.remove(root.id);
    eq('移除原入口后仍可打开',(await api.open(pinned.id,'file_A')).url,'https://www.kdocs.cn/l/fixtureDoc');
    ok('只调用固定读取工具',calls.filter(c=>c.url.hostname==='mcp-center.wps.cn').every(c=>['list_my_files','list_files','get_file_info','get_file_link','read_file'].includes(c.body.tool)));
    ok('协议使用固定 HTTPS 端点且禁止重定向',calls.every(c=>c.url.protocol==='https:'&&c.options.redirect==='error'));
    ok('普通项目设置中没有凭据',!JSON.stringify(saved).includes('skill-fixture-secret'));
    mode='limited';eq('限流归一化',(await invokeDirectoryPlugin(api,'list',{mountId:pinned.id,nodeId:'folder_A',refresh:true})).error,'RATE_LIMITED');
    mode='forbidden';eq('权限归一化',(await invokeDirectoryPlugin(api,'open',{mountId:pinned.id,nodeId:'file_A'})).error,'FORBIDDEN');
    mode='notFound';eq('无效对象标识归一化为不存在',(await invokeDirectoryPlugin(api,'open',{mountId:pinned.id,nodeId:'file_A'})).error,'NOT_FOUND');
    mode='expired';eq('失效令牌断开连接',(await invokeDirectoryPlugin(api,'list',{mountId:pinned.id,nodeId:'folder_A',refresh:true})).error,'AUTH_REQUIRED');
    eq('失效凭据从安全存储移除',secure,null);
  });

  await run('S13', '金山原生授权边界与系统保护存储', async () => {
    const {createKdocsPlugin}=require('./host/kdocs-plugin');
    const {protectedCredentials}=require('./host/protected-credentials');
    const fixture=require('./fixtures/kdocs-skill.json');
    const file=path.join(freshDir('kdocs-credentials'),'credential.bin');
    const store=protectedCredentials({file,available:()=>true,encrypt:(s)=>Buffer.from(s).map(v=>v^170),decrypt:(b)=>Buffer.from(b.map(v=>v^170)).toString()});
    let clock=100000,replies=[],calls=0;
    const plugin=createKdocsPlugin({now:()=>clock,credentials:store,fetch:async()=>{calls++;return new Response(JSON.stringify(replies.shift()));}});
    const reject=async(label,fn,code)=>{let actual;try{await fn();}catch(err){actual=err.code;}eq(label,actual,code);};
    const a=await plugin.start({attemptId:'native'});
    eq('过早轮询不会发送请求',(await plugin.poll('native')).phase,'authorization');
    eq('轮询节流生效',calls,0);
    replies=[fixture.pending,fixture.authorized];clock+=1000;
    eq('等待用户确认',(await plugin.poll(a.authId)).phase,'authorization');clock+=1000;
    const ready=await plugin.poll(a.authId);
    ok('系统保护可用时保持登录',ready.persistent);
    ok('磁盘不是明文 token',!fs.readFileSync(file).includes(Buffer.from('skill-fixture-secret')));
    const restored=createKdocsPlugin({now:()=>clock,credentials:store,fetch:async()=>{throw Error('unexpected network');}});
    eq('重启可复用安全保存的授权',(await restored.start({attemptId:'restored'})).phase,'ready');
    await restored.logout();eq('退出删除安全凭据',fs.existsSync(file),false);
    const beforeIdentity=await plugin.identity(new AbortController().signal);
    await plugin.start({attemptId:'other-account',forceLogin:true});replies=[fixture.authorizedOther];clock+=1000;await plugin.poll('other-account');
    await reject('旧连接不能换用新账号的凭据',()=>plugin.invoke('list',{id:'@my-documents'},'',new AbortController().signal,beforeIdentity),'AUTH_REQUIRED');
    ok('旧连接失败不会删除新账号授权',(await plugin.identity(new AbortController().signal))!==beforeIdentity);
    await plugin.start({attemptId:'denied',forceLogin:true});replies=[fixture.cancelled];clock+=1000;
    await reject('用户取消终止授权',()=>plugin.poll('denied'),'AUTH_DENIED');
    await plugin.start({attemptId:'enterprise',forceLogin:true});replies=[fixture.enterprise];clock+=1000;
    await reject('企业账号不反复重试',()=>plugin.poll('enterprise'),'KDOCS_PERSONAL_ONLY');
    await plugin.start({attemptId:'expired',forceLogin:true});clock+=301000;
    await reject('授权码五分钟过期',()=>plugin.poll('expired'),'AUTH_EXPIRED');
    await plugin.start({attemptId:'closed',forceLogin:true});plugin.clear();
    await reject('切项目取消待授权',()=>plugin.poll('closed'),'AUTH_REQUIRED');
    const memoryFile=path.join(path.dirname(file),'must-not-exist.bin');
    const memoryStore=protectedCredentials({file:memoryFile,available:()=>false});
    eq('安全存储不可用时禁止明文降级',await memoryStore.save({token:'secret'}),false);
    eq('不生成明文凭据文件',fs.existsSync(memoryFile),false);
    const blocked=createKdocsPlugin({now:()=>clock,fetch:(_u,o)=>new Promise((resolve,reject)=>{o.signal.addEventListener('abort',()=>reject(Error('abort')));})});
    await blocked.start({attemptId:'pending'});clock+=1000;const pending=blocked.poll('pending');
    await Promise.resolve();blocked.clear();
    await reject('关闭授权中断在途请求',()=>pending,'SUPERSEDED');
    // 官方工具端点以 SSE 回报：业务结果在 event:result 帧，event:finish 帧只表示结束。
    const sse=createKdocsPlugin({now:()=>clock,credentials:store,fetch:async()=>new Response(sseFrame({code:0,data:{drive_id:'drive_A',items:[{id:'file_A',name:'接口说明',type:'file',drive_id:'drive_A',mtime:1700000030}],next_page_token:''}}))});
    await sse.start({attemptId:'sse'});
    const listed=await sse.invoke('list',{id:'@my-documents'},'',new AbortController().signal,'');
    eq('SSE 结果帧可读出目录项',listed.data.items.length,1);
    eq('SSE 结果帧可读出条目标识',listed.data.items[0].id,'file_A');
    const finishOnly=createKdocsPlugin({now:()=>clock,credentials:store,fetch:async()=>new Response('event:finish\ndata:{"code":0,"msg":"success","type":"finish"}\n\n')});
    await finishOnly.start({attemptId:'finish'});
    await reject('只有结束帧视为没有结果',()=>finishOnly.invoke('list',{id:'@my-documents'},'',new AbortController().signal,''),'BAD_RESPONSE');
    const errorFrame=createKdocsPlugin({now:()=>clock,credentials:store,fetch:async()=>new Response(sseFrame({code:400006,msg:'token expired'}))});
    await errorFrame.start({attemptId:'error'});
    await reject('SSE 错误帧归一化为需要登录',()=>errorFrame.invoke('list',{id:'@my-documents'},'',new AbortController().signal,''),'AUTH_REQUIRED');
  });


  await run('S14', '保存状态机：撤销、合并、冲突、重试和销毁', async () => {
    const sandbox = { window: { PV: {} } };
    sandbox.PV = sandbox.window.PV;
    vm.runInNewContext(fs.readFileSync(path.join(ROOT, 'src/renderer/save-queue.js'), 'utf8'), sandbox);
    const create = sandbox.PV.saveQueue.create;
    const deferred = () => { let resolve; const promise = new Promise((r) => { resolve = r; }); return { promise, resolve }; };
    let gate = deferred(), disk = 'A';
    const writes = [], phases = [], errors = [];
    let baseline = 1;
    const queue = create({ initial: 'A',
      write: async (xml) => { writes.push({ xml, baseline }); await gate.promise; disk = xml; return { ok: true, mtime: baseline + 1 }; },
      onState: (phase) => phases.push(phase), onSaved: (res) => { baseline = res.mtime; }, onError: (res) => errors.push(res) });
    const job = queue.submit('B');
    await Promise.resolve();
    queue.submit('A'); // B 已发出，但撤销回来的 A 仍必须写回。
    eq('写入途中保持 writing', queue.state().phase, 'writing');
    eq('旧写入没有提前宣布新版本已保存', phases.includes('idle'), false);
    gate.resolve(); await job;
    eq('撤销后最终磁盘回到 A', disk, 'A');
    eqJson('串行写入基线随成功结果更新', writes, [{xml:'B',baseline:1},{xml:'A',baseline:2}]);
    eq('最后期望版本已落盘', queue.state().persistedRevision, queue.state().revision);
    gate = deferred();
    const next = queue.submit('C'); await Promise.resolve();
    queue.submit('D'); queue.submit('E'); gate.resolve(); await next;
    eq('合并中间版本，仅写最终 E', writes.slice(-2).map((w) => w.xml).join(','), 'C,E');
    eq('最终回 idle', queue.state().phase, 'idle');

    let calls = 0;
    const conflict = create({ initial:'A', write:async()=>{calls++;return {error:'CONFLICT'};}, onState:()=>{},onSaved:()=>{},onError:()=>{} });
    await conflict.submit('B'); await conflict.submit('C');
    eq('冲突保持终止写入直到重载', conflict.state().phase, 'conflict'); eq('冲突后不继续尝试覆盖', calls, 1);
    const retry = create({ initial:'A',write:async()=> ++calls === 2 ? {error:'EWRITE'} : {ok:true},onState:()=>{},onSaved:()=>{},onError:()=>{} });
    await retry.submit('B'); eq('普通失败保留 error',retry.state().phase,'error');
    await retry.submit('B'); eq('相同内容可在下一次提交重试',retry.state().phase,'idle');
    gate = deferred(); let notified = 0;
    const disposed = create({ initial:'A',write:()=>gate.promise,onState:()=>{},onSaved:()=>{notified++;},onError:()=>{notified++;} });
    const pending = disposed.submit('B'); await Promise.resolve(); disposed.dispose(); gate.resolve({ok:true}); await pending;
    eq('销毁后旧结果不产生回调', notified, 0); eq('销毁是终态',disposed.state().phase,'disposed');
  });

  await run('S15', '版本监测丢弃旧工作区及旧保存基线的 stat', async () => {
    const sandbox = { PV: { pane: { renderPane() {} } } };
    vm.runInNewContext(fs.readFileSync(path.join(ROOT, 'src/renderer/changes.js'), 'utf8'), sandbox);
    let epoch=1, resolveStat;
    const state={root:'/ws',path:[{path:'/ws'}]},dirKnown=new Map(),dirtyDirs=new Set();
    const changes=sandbox.PV.changes.create({ pv:{stat:()=>new Promise(resolve=>{resolveStat=resolve;})},
      state,dirKnown,dirtyDirs,WEB_KIND:'web',workspace:()=>epoch,paintRescan(){} });
    const node={path:'/ws/a.md'},pane={node,lifecycle:'alive',reqId:1,known:{path:node.path,size:1,mtime:1},changed:false};
    let job=changes.pollPane(pane);epoch++;resolveStat({size:2,mtime:2});await job;
    eq('旧工作区 poll 不标记新工作区变化',pane.changed,false);
    job=changes.pollPane(pane);pane.known={path:node.path,size:3,mtime:3};resolveStat({size:2,mtime:2});await job;
    eq('在途 poll 不误报刚保存的新基线',pane.changed,false);
    changes.noteLoaded(pane,node,{});
    changes.noteLoaded(pane,node,{size:4,mtime:4});resolveStat({size:2,mtime:2});await Promise.resolve();
    eq('晚到 baseline stat 不覆盖新保存基线',pane.known.mtime,4);
    changes.noteDirLoaded('/ws');epoch++;resolveStat({mtime:1});await Promise.resolve();
    eq('旧工作区目录基线不进入新工作区',dirKnown.has('/ws'),false);
    job=changes.pollOpenDirs();epoch++;resolveStat({error:'ENOENT'});await job;
    eq('旧工作区目录错误不污染 dirty 集合',dirtyDirs.size,0);
    job=changes.pollPane(pane);pane.lifecycle='destroyed';resolveStat({error:'ENOENT'});await job;
    eq('销毁窗格不再被 poll 更新',pane.changed,false);
  });


  await run('S16', '目录缓存 48 小时、文件夹分页失效与旧响应隔离', async () => {
    const {createDirectoryPlugins}=require('./host/directory-plugins');
    const {sseFrame}=require('./helpers.cjs');
    const fixture=require('./fixtures/kdocs-skill.json');
    let now=0, state={}, calls=0, cursor='next-page', hold='', release;
    let secure={token:'skill-fixture-secret',expiresAt:10**12};
    const api=createDirectoryPlugins({authNow:()=>now,cacheNow:()=>now,
      kdocsCredentials:{load:async()=>secure,save:async(v)=>{secure=v;return true;},remove:async()=>{secure=null;}},
      store:{load:async()=>state,patch:async(p)=>{state={...state,...p};}},
      fetch:async(raw,options)=>{
        calls++;const url=new URL(raw);const body=JSON.parse(options.body);let data;
        if(url.hostname==='api.wps.cn') data=fixture.authorized;
        else if(body.tool==='list_files'&&body.args.parent_id==='folder_A') data=fixture.nestedPage;
        else if(body.args.page_token&&body.args.page_token===hold){
          hold='';
          return new Promise(resolve=>{release=()=>resolve(new Response(sseFrame({code:0,data:{items:[],next_page_token:''}})));});
        }
        else if(body.args.page_token) data={code:0,data:{items:[],next_page_token:''}};
        else data={...structuredClone(fixture.firstPage),data:{...fixture.firstPage.data,next_page_token:cursor}};
        return new Response(sseFrame(data));
      }});
    api.activate('/cache');
    const root='@my-documents';
    const mount=await api.connect({providerId:'kdocs-skill',name:'cache'});
    await api.list(mount.id,root,'next-page');await api.list(mount.id,'folder_A','');
    const initial=calls;
    now=47*60*60*1000;
    await api.list(mount.id,root,'');await api.list(mount.id,root,'next-page');await api.list(mount.id,'folder_A','');
    eq('47 小时内各分页仍复用缓存',calls,initial);
    now=48*60*60*1000;
    await api.list(mount.id,root,'');eq('恰好 48 小时不再命中',calls,initial+1);
    await api.list(mount.id,'folder_A','');
    cursor='next-v2';
    await api.list(mount.id,root,'',true);
    const afterRefresh=calls;
    await api.list(mount.id,'folder_A','');eq('刷新父目录不清其他文件夹缓存',calls,afterRefresh);
    let error;try{await api.list(mount.id,root,'next-page');}catch(err){error=err.code;}
    eq('刷新清除该文件夹旧分页游标',error,'OUTSIDE_MOUNT');
    const refreshed=await api.list(mount.id,root,'');
    eq('刷新后游标由服务端重新给出',refreshed.nextCursor,'next-v2');
    hold='next-v2';
    const stale=api.list(mount.id,root,'next-v2').then(()=>'',err=>err.code);
    await Promise.resolve();
    cursor='next-v3';
    await api.list(mount.id,root,'',true);
    release();
    eq('刷新前发出的旧页不能重建缓存',await stale,'SUPERSEDED');
    const fresh=await api.list(mount.id,root,'');eq('最新第一页游标保留',fresh.nextCursor,'next-v3');
    const before=calls;await api.list(mount.id,root,'next-v3');eq('新分页重新从服务获取',calls,before+1);
  });
  await run('S17', '团队文档库、文件夹链接与分享链接的入口解析', async () => {
    const {createDirectoryPlugins,providers}=require('./host/directory-plugins');
    const {sseFrame}=require('./helpers.cjs');
    const fixture=require('./fixtures/kdocs-skill.json');
    let state={},calls=[],secure={token:'skill-fixture-secret',expiresAt:Date.now()+3600*1000},readFails=false;
    const api=createDirectoryPlugins({kdocsCredentials:{load:async()=>secure,save:async(v)=>{secure=v;return true;},remove:async()=>{secure=null;}},
      store:{load:async()=>state,patch:async(p)=>{state={...state,...p};}},
      fetch:async(raw,options)=>{
        const url=new URL(raw),body=JSON.parse(options.body);calls.push({url,body});
        let data;
        if(url.hostname==='api.wps.cn') data=fixture.authorized;
        else if(body.tool==='get_file_info') data=body.args.file_id==='teamChild'?fixture.teamChildDetails:fixture.teamFolderDetails;
        else if(body.tool==='get_doclib_meta') data=fixture.teamDriveMeta;
        else if(body.tool==='list_files') data=body.args.parent_id==='0'?fixture.teamRootPage:fixture.teamPage;
        else if(body.tool==='read_file') { eq('快捷方式用 link_id 解析目标',body.args.link_id,'teamLinkX'); data=readFails?fixture.notFound:fixture.teamShortcutRead; }
        else if(body.tool==='get_file_link') data=body.args.file_id==='teamTarget'?fixture.teamShortcutTargetLink:fixture.teamShortcutLink;
        else throw new Error('unexpected tool '+body.tool);
        return new Response(sseFrame(data));
      }});
    api.activate('/team');
    const mount=await api.connect({providerId:'kdocs-skill',rootId:'https://365.kdocs.cn/ent/10000001/9000000001/7000000001'});
    eq('URL 数字文件夹 ID 解析成接口真实 ID',mount.rootId,'teamFolderX');
    eq('团队盘身份随挂载保存',mount.scopeId,'9000000001');
    eq('挂载名称采用文件夹名',mount.name,'AI应用');
    const page=await api.list(mount.id,mount.rootId,'');
    eq('团队目录子文件夹可展开',page.entries[0].kind,'directory');
    eq('团队目录文件是文档',page.entries[1].kind,'document');
    eq('团队子目录保留盘身份',page.entries[0].scopeId,'9000000001');
    eq('快捷方式保留 link_id',page.entries[2].linkId,'teamLinkX');
    readFails=true;
    const fallback=await api.open(mount.id,'teamShortcut');
    eq('目标解析失败时退回快捷方式入口',fallback.url,'https://www.kdocs.cn/l/teamLinkX');
    eq('退回入口时 Wiki 也用快捷方式',fallback.wikiUrl,'https://www.kdocs.cn/wiki/l/0lteamLinkX');
    readFails=false;
    const shortcut=await api.open(mount.id,'teamShortcut');
    eq('快捷方式解析到实际文档链接',shortcut.url,'https://www.kdocs.cn/l/teamTargetLink');
    eq('快捷方式用实际文档名',shortcut.name,'Wiki 索引.otl');
    eq('快捷方式 Wiki 用实际文档 link_id',shortcut.wikiUrl,'https://www.kdocs.cn/wiki/l/0lteamTargetLink');
    ok('解析快捷方式只读取目录，不写入',calls.filter(c=>c.body.tool==='read_file').every(c=>c.body.args.enable_upload_medias===false));
    const pinned=await api.pin(mount.id,'teamChild');
    eq('子目录加入快速访问带盘身份',pinned.scopeId,'9000000001');
    const library=await api.connect({providerId:'kdocs-skill',rootId:'https://365.kdocs.cn/ent/10000001/9000000001'});
    eq('团队文档库根以盘名命名',library.name,'示例团队');
    eq('团队文档库根用 0 表示',library.rootId,'0');
    const libraryPage=await api.list(library.id,'0','');
    eq('团队文档库根可列目录',libraryPage.entries[0].kind,'directory');
    const shared=await api.connect({providerId:'kdocs-skill',rootId:'https://www.kdocs.cn/l/teamShareX'});
    eq('分享链接解析成实体文件夹',shared.rootId,'teamFolderX');
    let error;try{await api.connect({providerId:'kdocs-skill',rootId:'https://www.kdocs.cn/p/123456'});}catch(err){error=err.code;}
    eq('不支持的链接给出固定错误码',error,'KDOCS_LINK_UNSUPPORTED');
    let manifest;try{providers({...require('../src/shared/directory-providers.json'),providers:[{transport:'feishu-drive'}]});}catch(err){manifest=err.code;}
    eq('清单里只接受金山读取链路',manifest,'PLUGIN_MANIFEST');
    ok('挂载配置不含访问令牌',!JSON.stringify(state).includes('skill-fixture-secret'));
  });

  done();
})().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
