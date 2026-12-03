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
check('count == "1 paper"', elCount.textContent === '1 paper', 'got: ' + elCount.textContent);
check('numeric "6 pts" badge rendered', /\b6 pts\b/.test(elList.innerHTML));
check('title rendered once', (elList.innerHTML.match(/Recall Using Stochastic Quantum/g) || []).length === 1);
check('abs URL -> arxiv.org/abs', elList.innerHTML.includes('arxiv.org/abs/2612.02535v1'));
check('pdf URL -> arxiv.org/pdf/*.pdf', elList.innerHTML.includes('arxiv.org/pdf/2612.02535v1.pdf'));

elQ.value = 'quantum';
globalThis.__render();
check('search "quantum" -> 1 paper', elCount.textContent === '1 paper', 'got: ' + elCount.textContent);

elQ.value = 'zzz_nothing_zzz';
globalThis.__render();
check('search nonsense -> 0 papers', elCount.textContent === '0 papers', 'got: ' + elCount.textContent);

if (failed) { console.error(failed + ' check(s) failed'); process.exit(1); }
console.log('PASS: ' + papers.length + ' verified paper(s) rendered; search + links exercised');
