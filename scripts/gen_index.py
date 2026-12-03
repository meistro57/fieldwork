#!/usr/bin/env python3
"""Emit site/index.html — a self-contained static catalog viewer.

Fetches papers.json client-side only. Vanilla JS, no external deps, no
browser Qdrant access, no fulltext. Search (title/authors/categories/summary)
+ filter (category buttons). Deterministic.

Visual layer: QMU family tokens (dark warm ground, honey accent, wax text,
violet for secondary scientific signal), Fraunces/Inter/JetBrains Mono loaded
by <link> with system fallbacks, subtle honeycomb motif. Presentation only —
the catalog schema, the verified-status gate and every escape rule are
unchanged, and the shipped <script> still runs verbatim under
scripts/test_render.mjs.
"""
import os
OUT = os.path.join(os.path.dirname(__file__), "..", "site")

HTML = r'''<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark">
<title>FIELDWORK — Research Library</title>
<meta name="description" content="A deterministic catalog of papers ingested and verified by FIELDWORK. Metadata and official links only; no full text.">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link href="https://fonts.googleapis.com/css2?family=Fraunces:ital,opsz,wght@0,9..144,400;0,9..144,600;0,9..144,700;1,9..144,400&family=Inter:wght@400;500;600&family=JetBrains+Mono:wght@400;500&display=swap" rel="stylesheet">
<style>
 :root{
  --bg:#120c07; --bg-2:#1a1209;
  --surface:rgba(255,190,90,.045); --surface-hi:rgba(255,190,90,.08);
  --line:rgba(242,169,59,.18); --line-hi:rgba(242,169,59,.45);
  --honey:#f2a93b; --honey-2:#ffd27a;
  --wax:#f6e9d2; --body:#e6d6ba; --muted:#c9b595;
  --violet:#9b7bea; --violet-2:#b9a0f5;
  --ink-dark:#1a1008;
  --serif:'Fraunces',Georgia,'Times New Roman',serif;
  --sans:'Inter',system-ui,-apple-system,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;
  --mono:'JetBrains Mono',ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
  --radius:16px;
  --ease:cubic-bezier(.2,.8,.2,1);
 }
 *{box-sizing:border-box}
 html{-webkit-text-size-adjust:100%}
 body{
  margin:0; font-family:var(--sans); color:var(--body); line-height:1.6;
  background:
    radial-gradient(1100px 620px at 82% -14%, rgba(242,169,59,.10), transparent 62%),
    radial-gradient(900px 560px at -10% 8%, rgba(155,123,234,.09), transparent 58%),
    var(--bg);
  background-attachment:fixed;
 }
 /* honeycomb texture: extremely subtle, decorative only */
 body::before{
  content:""; position:fixed; inset:0; pointer-events:none; z-index:0; opacity:.5;
  background-image:url("data:image/svg+xml;utf8,<svg xmlns='http://www.w3.org/2000/svg' width='56' height='96' viewBox='0 0 56 96'><path d='M28 2 L52 16 L52 44 L28 58 L4 44 L4 16 Z' fill='none' stroke='%23f2a93b' stroke-opacity='.055' stroke-width='1'/><path d='M0 50 L24 64 L24 92 L0 106 M56 50 L32 64 L32 92 L56 106' fill='none' stroke='%23f2a93b' stroke-opacity='.035' stroke-width='1'/></svg>");
  background-size:56px 96px;
 }
 .wrap{position:relative; z-index:1}

 a{color:var(--honey-2)}
 a:hover{color:var(--honey)}
 :focus-visible{outline:2px solid var(--honey-2); outline-offset:3px; border-radius:4px}

 /* ---------- header ---------- */
 .site-top{border-bottom:1px solid var(--line); background:linear-gradient(180deg,rgba(18,12,7,.9),rgba(18,12,7,.55))}
 .site-top-inner{max-width:76rem; margin:0 auto; padding:1rem 1.5rem; display:flex; gap:1.5rem; align-items:center; flex-wrap:wrap}
 .brand{font-family:var(--mono); font-size:.78rem; letter-spacing:.18em; text-transform:uppercase; color:var(--wax); text-decoration:none; display:flex; align-items:center; gap:.6rem}
 .brand b{color:var(--wax); font-weight:500}
 .brand .dot{width:9px; height:9px; background:var(--honey); clip-path:polygon(50% 0,97% 25%,97% 75%,50% 100%,3% 75%,3% 25%)}
 .main-nav{margin-left:auto; display:flex; gap:1.1rem; flex-wrap:wrap}
 .main-nav a{font-size:.84rem; color:var(--body); text-decoration:none; letter-spacing:.02em}
 .main-nav a:hover{color:var(--honey-2)}

 /* ---------- hero ---------- */
 .hero{max-width:76rem; margin:0 auto; padding:3.2rem 1.5rem 1.6rem;
  display:grid; grid-template-columns:minmax(0,1.15fr) minmax(0,.85fr); gap:3rem; align-items:stretch}
 .hero-copy{min-width:0}
 .hero-aside{min-width:0; display:flex; flex-direction:column; justify-content:center;
  border-left:1px solid var(--line); padding-left:2rem}
 .aside-note{font-family:var(--mono); font-size:.72rem; letter-spacing:.16em; text-transform:uppercase; color:var(--honey-2); margin:0 0 .9rem}
 .aside-body{margin:0; font-size:.92rem; color:var(--body); line-height:1.65}
 .aside-body + .aside-body{margin-top:.9rem}
 .aside-body b{color:var(--wax); font-weight:600}
 .eyebrow{font-family:var(--mono); font-size:.74rem; letter-spacing:.22em; text-transform:uppercase; color:var(--honey-2); display:block; margin-bottom:.9rem}
 h1{
  font-family:var(--serif); font-weight:600; font-size:clamp(2.4rem,6vw,4.2rem); line-height:1.02;
  color:var(--wax); margin:0; letter-spacing:-.015em;
 }
 h1 em{font-style:italic; color:var(--honey-2)}
 .lede{max-width:44rem; margin:1.1rem 0 0; font-size:1.05rem; color:var(--body)}
 
 .stats{display:grid; grid-template-columns:repeat(3,minmax(0,1fr)); gap:1.2rem; margin:2rem 0 0; padding:0; list-style:none;
  border-top:1px solid var(--line); padding-top:1.3rem}
 .stat b{display:block; font-family:var(--serif); font-size:1.9rem; color:var(--honey-2); line-height:1; font-variant-numeric:tabular-nums}
 .stat span{font-family:var(--mono); font-size:.68rem; letter-spacing:.14em; text-transform:uppercase; color:var(--body)}

 /* ---------- controls ---------- */
 main{max-width:76rem; margin:0 auto; padding:0 1.5rem 4rem}
 .panel{
  border:1px solid var(--line); border-radius:var(--radius); background:var(--surface);
  padding:1.1rem 1.2rem; margin:1.4rem 0 2rem; backdrop-filter:blur(2px);
 }
 .searchrow{display:flex; gap:.9rem; align-items:center; flex-wrap:nowrap}
 .searchbox{position:relative; flex:1; min-width:min(100%,18rem)}
 .searchbox input{
  width:100%; background:var(--bg-2); border:1px solid var(--line); color:var(--wax);
  padding:.7rem .95rem .7rem 2.3rem; border-radius:10px; font-size:.95rem; font-family:var(--sans);
  transition:border-color .18s var(--ease), background .18s var(--ease);
 }
 .searchbox input::placeholder{color:#a89375}
 .searchbox input:hover{border-color:var(--line-hi)}
 .searchbox input:focus{border-color:var(--honey); background:#1e1409; outline:none}
 .searchbox svg{position:absolute; left:.8rem; top:50%; transform:translateY(-50%); width:15px; height:15px; stroke:var(--muted); fill:none; stroke-width:2; pointer-events:none}
 .count::before{content:""; display:inline-block; width:6px; height:6px; margin-right:.5rem; vertical-align:1px;
  background:var(--honey); clip-path:polygon(50% 0,97% 25%,97% 75%,50% 100%,3% 75%,3% 25%)}
 .count{font-family:var(--mono); font-size:.74rem; letter-spacing:.1em; text-transform:uppercase; color:var(--wax);
  background:var(--bg-2); border:1px solid var(--line); border-radius:999px; padding:.42rem .85rem; white-space:nowrap}
 .count b{color:var(--honey-2); font-weight:500}
 .count{font-variant-numeric:tabular-nums}
 .chips{display:flex; gap:.45rem; flex-wrap:wrap; margin-top:1rem; padding:0}
 .chip{
  font-family:var(--mono); font-size:.75rem; letter-spacing:.06em; text-transform:none;
  background:rgba(18,12,7,.55); border:1px solid var(--line-hi); color:var(--body);
  padding:.34rem .78rem; border-radius:999px; cursor:pointer; user-select:none;
  transition:all .16s var(--ease);
 }
 .chip:hover{border-color:var(--line-hi); color:var(--wax)}
 .chip[aria-pressed="true"]{background:var(--honey); border-color:var(--honey); color:var(--ink-dark); font-weight:500}
 .chip[aria-pressed="true"]:hover{background:var(--honey-2); border-color:var(--honey-2); color:var(--ink-dark)}

 /* ---------- cards ---------- */
 #list{display:grid; gap:1.1rem}
 .paper{
  position:relative; border:1px solid var(--line); border-radius:var(--radius);
  background:linear-gradient(160deg,var(--surface-hi),var(--surface));
  padding:1.5rem 1.6rem 1.3rem; transition:border-color .2s var(--ease), transform .2s var(--ease), box-shadow .2s var(--ease);
 }
 .paper::before{
  content:""; position:absolute; left:0; top:1.5rem; bottom:1.5rem; width:2px; border-radius:2px;
  background:linear-gradient(180deg,var(--honey),rgba(242,169,59,0));
  opacity:.35; transition:opacity .2s var(--ease);
 }
 .paper:hover{border-color:var(--line-hi); transform:translateY(-2px); box-shadow:0 12px 32px -18px rgba(0,0,0,.9)}
 .paper:hover::before{opacity:1}
 .paper .id{
  font-family:var(--mono); font-size:.74rem; letter-spacing:.1em; color:var(--honey-2);
  display:block; margin-bottom:.55rem;
 }
 .paper h2{
  font-family:var(--serif); font-weight:600; font-size:clamp(1.15rem,2.2vw,1.5rem); line-height:1.25;
  margin:0 0 .6rem; letter-spacing:-.01em;
 }
 .paper h2 a{color:var(--wax); text-decoration:none; transition:color .16s var(--ease)}
 .paper h2 a:hover{color:var(--honey-2)}
 .authors{font-size:.9rem; color:var(--body); margin-bottom:.3rem; max-width:60ch}
 .subline{font-family:var(--mono); font-size:.74rem; letter-spacing:.04em; color:var(--body); margin-bottom:.9rem}
 .summary{font-size:.94rem; color:var(--body); margin:0 0 1.1rem; max-width:54ch; line-height:1.65}
 .badges{display:flex; gap:.4rem; flex-wrap:wrap; margin:0 0 1.1rem; padding:0; list-style:none}
 .badge{
  font-family:var(--mono); font-size:.7rem; letter-spacing:.05em;
  background:rgba(155,123,234,.10); border:1px solid rgba(155,123,234,.30); color:var(--violet-2);
  padding:.18rem .55rem; border-radius:6px; font-variant-numeric:tabular-nums;
 }
 .badge.cat{background:rgba(242,169,59,.09); border-color:var(--line); color:var(--honey-2)}
 .badge.pts{background:rgba(242,169,59,.06); color:var(--body); border-style:dashed; border-color:var(--line-hi)}
 .links{display:flex; gap:1.2rem; flex-wrap:wrap; padding-top:.9rem; border-top:1px solid var(--line)}
 .links a{
  font-family:var(--mono); font-size:.76rem; letter-spacing:.06em; text-transform:uppercase;
  color:var(--honey); text-decoration:none; display:inline-flex; align-items:center; gap:.4rem;
 }
 .links a:hover{color:var(--honey-2); text-decoration:underline; text-underline-offset:3px}
 .links a .ar{font-size:.9rem; line-height:1}

 /* ---------- states ---------- */
 .empty,.failed{
  text-align:center; padding:3.5rem 1.5rem; border:1px dashed var(--line); border-radius:var(--radius);
  background:var(--surface); color:var(--muted);
 }
 .empty b,.failed b{display:block; font-family:var(--serif); font-size:1.25rem; color:var(--wax); margin-bottom:.5rem; font-weight:600}
 .empty .hint{font-family:var(--mono); font-size:.72rem; letter-spacing:.1em; text-transform:uppercase; display:block; margin-top:.8rem}

 /* ---------- footer ---------- */
 .site-foot{border-top:1px solid var(--line); background:linear-gradient(0deg,rgba(18,12,7,.92),rgba(18,12,7,.5)); margin-top:2rem}
 .site-foot-inner{max-width:76rem; margin:0 auto; padding:1.6rem 1.5rem; display:flex; gap:1.2rem; justify-content:space-between; flex-wrap:wrap; align-items:baseline}
 .site-foot p{margin:0; font-family:var(--mono); font-size:.74rem; letter-spacing:.08em; color:var(--body); text-transform:uppercase}
 .site-foot a{color:var(--honey); text-decoration:none}
 .site-foot a:hover{color:var(--honey-2); text-decoration:underline}
 .gate{max-width:76rem; margin:0 auto; padding:0 1.5rem 1.4rem}
 .gate p{margin:0; font-size:.8rem; color:var(--muted); max-width:60rem}

 /* ---------- mobile ---------- */
 @media (max-width:900px){
  .hero{grid-template-columns:1fr; gap:1.6rem; align-items:start}
  .hero-aside{border-left:0; border-top:1px solid var(--line); padding-left:0; padding-top:1.2rem}
 }
 @media (max-width:720px){
  .hero{padding:2.2rem 1.1rem 1.2rem}
  main{padding:0 1.1rem 3rem}
  .site-top-inner{padding:.9rem 1.1rem; gap:.8rem}
  .main-nav{margin-left:0; width:100%; gap:.85rem}
  .main-nav a{font-size:.78rem}
  .stats{gap:.7rem}
  .stat b{font-size:1.45rem}
  .stat span{font-size:.6rem; letter-spacing:.1em}
  .paper{padding:1.2rem 1.1rem}
  .searchrow{flex-direction:column; align-items:stretch}
  .count{text-align:right}
  .site-foot-inner{padding:1.3rem 1.1rem; flex-direction:column; gap:.6rem}
  .gate{padding:0 1.1rem 1.2rem}
 }
 @media (prefers-reduced-motion:reduce){
  *,*::before,*::after{animation:none!important; transition:none!important; scroll-behavior:auto!important}
  .paper:hover{transform:none}
 }
 @media (prefers-contrast:more){
  :root{--muted:#e0cfb4; --body:#f6e9d2}
  .badge{color:#d7c6ff}
 }
</style>
</head>
<body>
<div class="wrap">
<header class="site-top">
 <div class="site-top-inner">
  <a class="brand" href="./"><span class="dot"></span><b>FIELDWORK</b>&nbsp;· research library</a>
  <nav class="main-nav" aria-label="Primary">
   <a href="https://meistro57.github.io/">QMU home</a>
   <a href="https://github.com/meistro57/fieldwork">Repository</a>
   <a href="#library">Catalog</a>
  </nav>
 </div>
</header>

<section class="hero">
 <div class="hero-copy">
  <span class="eyebrow">Quantum Minds United · research wing</span>
  <h1>FIELDWORK<br><em>Research Library.</em></h1>
  <p class="lede">Every paper listed here has been ingested, embedded and read back. Metadata and official links only — the full text stays with the publisher.</p>
  <ul class="stats" id="stats" aria-label="Catalog totals">
   <li class="stat"><b id="st-papers">–</b><span>papers verified</span></li>
   <li class="stat"><b id="st-points">–</b><span>embedded points</span></li>
   <li class="stat"><b id="st-lanes">–</b><span>embedding lanes</span></li>
  </ul>
 </div>
 <aside class="hero-aside">
  <p class="aside-note">What is counted</p>
  <p class="aside-body">A paper appears here only when its ingestion status is <b>done</b> and its embedded points have been <b>verified</b>.</p>
  <p class="aside-body">Selections queued but not yet ingested are <b>not listed</b>. The count you see is the count that exists.</p>
 </aside>
</section>

<main id="library">
 <div class="panel">
  <div class="searchrow">
   <div class="searchbox">
    <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"></circle><line x1="16.5" y1="16.5" x2="21" y2="21"></line></svg>
    <input type="search" id="q" placeholder="Search title, authors, category, summary…" autocomplete="off" aria-label="Search the catalog" aria-describedby="count">
   </div>
   <span class="count" id="count" role="status" aria-live="polite"></span>
  </div>
  <div class="chips" id="chips" role="group" aria-label="Filter by category"></div>
 </div>
 <div id="list"></div>
</main>

<div class="gate">
 <p>Catalog generated from the ingestion record. Schema and verified-status gate unchanged in this release; the page is a static render of <a href="papers.json">papers.json</a>.</p>
</div>

<footer class="site-foot">
 <div class="site-foot-inner">
  <p>FIELDWORK &mdash; research infrastructure of Quantum Minds United</p>
  <p><a href="https://meistro57.github.io/">QMU home</a> · <a href="https://github.com/meistro57/fieldwork">source</a></p>
 </div>
</footer>
</div>
<script>
let PAPERS=[], cats=new Set(), activeCat=null;
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]))}
function setCount(n){
 const el=document.getElementById('count');
 if(el){el.textContent=n+' paper'+(n===1?'':'s');el.dataset.n=String(n);}return el;
}
function renderStats(){
 const pts=PAPERS.reduce((n,p)=>n+Number(p.total_points||0),0);
 const lanes=new Set();PAPERS.forEach(p=>Object.keys(p.lanes||{}).forEach(l=>lanes.add(l)));
 const sp=document.getElementById('st-papers');if(sp)sp.textContent=PAPERS.length;
 const stp=document.getElementById('st-points');if(stp)stp.textContent=pts;
 const sl=document.getElementById('st-lanes');if(sl)sl.textContent=lanes.size;
}
function render(){
 const q=document.getElementById('q').value.trim().toLowerCase();
 let rows=PAPERS.filter(p=>{
  if(activeCat && !(p.categories||[]).includes(activeCat)) return false;
  if(!q) return true;
  const hay=[p.title,p.arxiv_id,(p.authors||[]).join(' '),(p.categories||[]).join(' '),p.summary].join(' ').toLowerCase();
  return hay.includes(q);
 });
 setCount(rows.length);
 const list=document.getElementById('list');
 if(!rows.length){list.innerHTML='<div class="empty"><b>No matches.</b>Nothing in the verified catalog fits that search.<span class="hint">Try a shorter term, or clear the category filter</span></div>';return}
 list.innerHTML=rows.map(p=>`
  <article class="paper">
   <span class="id">${esc(p.arxiv_id)}</span>
   <h2><a href="${esc(p.abs_url)}" target="_blank" rel="noopener">${esc(p.title)}</a></h2>
   <div class="authors">${esc((p.authors||[]).join(', '))}</div>
   <div class="subline">submitted ${esc((p.submitted_at||'').slice(0,10))} · ingested ${esc((p.ingested_at||'').slice(0,10))}</div>
   ${p.summary?`<p class="summary">${esc(p.summary)}</p>`:''}
   <ul class="badges">
    ${(p.categories||[]).map(c=>`<li class="badge cat">${esc(c)}</li>`).join('')}
    ${Object.entries(p.lanes||{}).map(([l,n])=>`<li class="badge lane">${esc(l)} ${esc(n)}</li>`).join('')}
    <li class="badge pts">${esc(p.total_points)} pts</li>
   </ul>
   <div class="links">
    <a href="${esc(p.abs_url)}" target="_blank" rel="noopener">arXiv abstract <span class="ar">&#8599;</span></a>
    <a href="${esc(p.pdf_url)}" target="_blank" rel="noopener">PDF <span class="ar">&#8599;</span></a>
   </div>
  </article>`).join('');
}
function renderChips(){
 cats=new Set();PAPERS.forEach(p=>(p.categories||[]).forEach(c=>cats.add(c)));
 const el=document.getElementById('chips');
 el.innerHTML='<button type="button" class="chip data-chip" data-c="" aria-pressed="true">All</button>'+
  [...cats].sort().map(c=>`<button type="button" class="chip" data-c="${esc(c)}" aria-pressed="false">${esc(c)}</button>`).join('');
 el.querySelectorAll('.chip').forEach(ch=>ch.onclick=()=>{
  activeCat=ch.dataset.c||null;
  el.querySelectorAll('.chip').forEach(x=>x.setAttribute('aria-pressed',String(x===ch)));
  render();
 });
}
async function load(){
 try{
  const r=await fetch('papers.json');
  PAPERS=await r.json();
  renderStats();renderChips();render();
 }catch(e){
  document.getElementById('list').innerHTML='<div class="failed"><b>Failed to load catalog.</b>The static catalog could not be fetched. Nothing is hidden — the file is simply unreachable right now.</div>';
 }
}
document.getElementById('q').addEventListener('input',render);
load();
</script>
</body>
</html>
'''
with open(os.path.join(OUT, "index.html"), "w") as f:
    f.write(HTML)
print(f"wrote {len(HTML)} bytes -> {OUT}/index.html")
