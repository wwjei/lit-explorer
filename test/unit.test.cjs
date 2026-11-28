'use strict';

/**
 * 不需要 Electron 的用例，毫秒级，迭代时优先跑这个。
 *
 *   S2  Markdown 渲染：链接协议白名单、属性转义、普通语法不退化
 *   S7  界面层路径比较：分隔符等价、大小写、相对根各段与排序
 *   S14 SVG 最新版本串行保存状态与竞态
 *   S15 晚到 stat 的工作区、销毁与保存基线隔离
 *
 * 宿主规则（路径授权、设置白名单、参考目录、云目录与授权）由 mygo/*_test.go 验证，
 * 这里只剩渲染层的纯逻辑。
 *
 * 跑法：npm run test:unit                     全跑
 *       npm run test:unit -- --only=S2        只跑一段
 *       npm run test:unit -- --list           列出段落 id
 */

const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { ROOT, run, ok, eq, eqJson, done } = require('./helpers.cjs');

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

  done();
})().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
