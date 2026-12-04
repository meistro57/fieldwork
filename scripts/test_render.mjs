// Browser-render regression test for site/index.html (no dependencies).
// Runs the ACTUAL <script> shipped in site/index.html inside a minimal DOM
// shim, so a regression like esc() throwing on numeric total_points is caught
// here (the old code returned HTTP 200 but threw TypeError on render).
// Run: node scripts/test_render.mjs   (exits non-zero on any failure)
import { readFileSync } from 'node:fs';

const ROOT = new URL('..', import.meta.url).pathname;
const html = readFileSync(ROOT + 'site/index.html', 'utf8');
const papers = JSON.parse(readFileSync(ROOT + 'site/papers.json', 'utf8'));

const m = html.match(/<script>([\s\S]*?)<\/script>/);
if (!m) { console.error('FAIL: no <script> block in index.html'); process.exit(1); }
const script = m[1];

function makeElement() {
  return {
    innerHTML: '', textContent: '', value: '', dataset: {},
    classList: { toggle(){}, add(){}, remove(){} },
    addEventListener(){}, querySelectorAll(){ return []; },
    querySelector(){ return makeElement(); },
  };
}
const elQ = makeElement(), elList = makeElement(), elCount = makeElement(), elChips = makeElement();
globalThis.document = {
  getElementById(id) {
    if (id === 'q') return elQ;
    if (id === 'list') return elList;
    if (id === 'count') return elCount;
    if (id === 'chips') return elChips;
    return makeElement(); // tolerate any other id
  },
};

// Drive the shipped render() directly with real data, inside the same scope
// so the script's `let PAPERS` / `function render` are visible.
const driver = `
;(function(){
  PAPERS = JSON.parse(globalThis.__PAPERS_JSON__);
  globalThis.__render = () => {
    try { render(); globalThis.__renderErr = null; }
    catch (e) { globalThis.__renderErr = e; }
  };
})();
`;
globalThis.__PAPERS_JSON__ = JSON.stringify(papers);
new Function('document', script + driver)(globalThis.document);

let failed = 0;
function check(name, cond, extra) {
  if (cond) console.log('ok  - ' + name);
  else { console.error('FAIL- ' + name + (extra ? ' | ' + extra : '')); failed++; }
}

elQ.value = '';
globalThis.__render();
check('render() does not throw on numeric total_points', !globalThis.__renderErr,
  globalThis.__renderErr && globalThis.__renderErr.message);
check('count matches papers.length', elCount.textContent === (papers.length + ' paper' + (papers.length === 1 ? '' : 's')), 'got: ' + elCount.textContent);
const first = papers[0];
check('numeric "' + first.total_points + ' pts" badge rendered', new RegExp('\\b' + first.total_points + ' pts\\b').test(elList.innerHTML));
// Every verified paper's title must render exactly once (escaped), regardless
// of source (arXiv or external).
let titleOk = true;
const flatHtml = elList.innerHTML.replace(/\s+/g, ' ');
// Titles are rendered through the page's esc(), so compare the escaped form:
// a title containing a quote must appear as &quot;, never as a bare quote.
const escHtml = s => String(s ?? '').replace(/[&<>"']/g,
  c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
for (const p of papers) {
  const t = escHtml((p.title || '').trim()).replace(/\s+/g, ' ');
  const n = (flatHtml.match(new RegExp(t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'g')) || []).length;
  if (n !== 1) { titleOk = false; break; }
}
check('titles with quotes/angle brackets are escaped',
  papers.filter(p => /["<>]/.test(p.title || '')).every(p => !elList.innerHTML.includes('>' + p.title + '<')));
check('each title rendered exactly once', titleOk);
// URL assertions target the first arXiv paper (external-source papers use their
// own canonical URL, not arxiv.org).
const arxivFirst = papers.find(p => (p.abs_url || '').startsWith('https://arxiv.org/abs/'));
if (arxivFirst) {
  check('abs URL -> arxiv.org/abs', elList.innerHTML.includes('arxiv.org/abs/' + arxivFirst.arxiv_id));
  check('pdf URL -> arxiv.org/pdf/*.pdf', elList.innerHTML.includes('arxiv.org/pdf/' + arxivFirst.arxiv_id + '.pdf'));
} else {
  check('abs URL -> arxiv.org/abs', false, 'no arXiv paper in catalog');
  check('pdf URL -> arxiv.org/pdf/*.pdf', false, 'no arXiv paper in catalog');
}

elQ.value = 'quantum';
globalThis.__render();
const qm = elCount.textContent.match(/^(\d+) paper/);
check('search "quantum" -> valid count', qm && +qm[1] >= 1 && +qm[1] <= papers.length, 'got: ' + elCount.textContent);

elQ.value = 'zzz_nothing_zzz';
globalThis.__render();
check('search nonsense -> 0 papers', elCount.textContent === '0 papers', 'got: ' + elCount.textContent);

if (failed) { console.error(failed + ' check(s) failed'); process.exit(1); }
console.log('PASS: ' + papers.length + ' verified paper(s) rendered; search + links exercised');
