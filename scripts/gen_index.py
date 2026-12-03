#!/usr/bin/env python3
"""Emit site/index.html — a self-contained static catalog viewer.

Fetches papers.json client-side only. Vanilla JS, no external deps, no
browser Qdrant access, no fulltext. Search (title/authors/categories/summary)
+ filter (category buttons). Deterministic.
"""
import os
OUT = os.path.join(os.path.dirname(__file__), "..", "site")

HTML = r'''<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>FIELDWORK — Research Library</title>
<style>
 :root{--bg:#0f1117;--fg:#e6e8ee;--muted:#9aa0ab;--card:#181b23;--accent:#6aa9ff;
        --border:#262b36}
 *{box-sizing:border-box} body{margin:0;font-family:system-ui,Segoe UI,Roboto,sans-serif;
   background:var(--bg);color:var(--fg);line-height:1.5}
 header{padding:1.4rem 1.5rem;border-bottom:1px solid var(--border)}
 h1{font-size:1.3rem;margin:0 0 .25rem} .sub{color:var(--muted);font-size:.85rem}
 main{max-width:60rem;margin:0 auto;padding:1.2rem 1.5rem 3rem}
 .controls{display:flex;gap:.6rem;flex-wrap:wrap;margin-bottom:1.2rem;align-items:center}
 input[type=search]{flex:1;min-width:16rem;background:var(--card);border:1px solid var(--border);
   color:var(--fg);padding:.55rem .8rem;border-radius:8px;font-size:.95rem}
 .chips{display:flex;gap:.4rem;flex-wrap:wrap} .chip{background:var(--card);border:1px solid var(--border);
   color:var(--muted);padding:.3rem .7rem;border-radius:999px;font-size:.8rem;cursor:pointer;user-select:none}
 .chip.on{background:var(--accent);color:#08111f;border-color:var(--accent)}
 .count{color:var(--muted);font-size:.8rem}
 .paper{background:var(--card);border:1px solid var(--border);border-radius:10px;
   padding:1rem 1.2rem;margin-bottom:1rem}
 .paper h2{font-size:1.05rem;margin:0 0 .35rem} .paper h2 a{color:var(--fg);text-decoration:none}
 .paper h2 a:hover{color:var(--accent)}
 .meta{color:var(--muted);font-size:.82rem;margin-bottom:.5rem}
 .authors{color:var(--fg)} .summary{font-size:.9rem;color:#c7ccd6;margin:.4rem 0 .6rem}
 .badges{display:flex;gap:.4rem;flex-wrap:wrap;margin:.4rem 0}
 .badge{background:#212631;border:1px solid var(--border);color:#b8c2d4;font-size:.72rem;
   padding:.15rem .55rem;border-radius:6px}
 .lane{font-variant-numeric:tabular-nums}
 .links a{color:var(--accent);font-size:.85rem;text-decoration:none;margin-right:1rem}
 .links a:hover{text-decoration:underline}
 .empty{color:var(--muted);text-align:center;padding:3rem 0}
</style>
</head>
<body>
<header>
 <h1>FIELDWORK — Research Library</h1>
 <div class="sub">Deterministic static catalog of verified ingested papers. No fulltext.</div>
</header>
<main>
 <div class="controls">
  <input type="search" id="q" placeholder="Search title, authors, category, summary…" autocomplete="off">
  <span class="count" id="count"></span>
 </div>
 <div class="chips" id="chips"></div>
 <div id="list"></div>
</main>
<script>
let PAPERS=[], cats=new Set(), activeCat=null;
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;"}[c]))}
function laneText(l){const names={text_chunk:'text',abstract:'abstract',chart:'chart'};const n=names[l]||l;
 return `${l}:${(l.count??l)}`}
function render(){
 const q=document.getElementById('q').value.trim().toLowerCase();
 let rows=PAPERS.filter(p=>{
  if(activeCat && !(p.categories||[]).includes(activeCat)) return false;
  if(!q) return true;
  const hay=[p.title,p.arxiv_id,(p.authors||[]).join(' '),(p.categories||[]).join(' '),p.summary].join(' ').toLowerCase();
  return hay.includes(q);
 });
 document.getElementById('count').textContent=rows.length+' paper'+(rows.length===1?'':'s');
 const list=document.getElementById('list');
 if(!rows.length){list.innerHTML='<div class="empty">No matches.</div>';return}
 list.innerHTML=rows.map(p=>`
  <div class="paper">
   <h2><a href="${esc(p.abs_url)}" target="_blank" rel="noopener">${esc(p.title)}</a></h2>
   <div class="meta"><span class="authors">${esc((p.authors||[]).join(', '))}</span>
     <br>${esc(p.arxiv_id)} · submitted ${esc((p.submitted_at||'').slice(0,10))}</div>
   ${p.summary?`<div class="summary">${esc(p.summary)}</div>`:''}
   <div class="badges">
    ${(p.categories||[]).map(c=>`<span class="badge">${esc(c)}</span>`).join('')}
    ${Object.entries(p.lanes||{}).map(([l,n])=>`<span class="badge lane">${esc(l)} ${n}</span>`).join('')}
    <span class="badge">${esc(p.total_points)} pts</span>
   </div>
   <div class="links">
    <a href="${esc(p.abs_url)}" target="_blank" rel="noopener">arXiv abstract</a>
    <a href="${esc(p.pdf_url)}" target="_blank" rel="noopener">PDF</a>
   </div>
  </div>`).join('');
}
function renderChips(){cats=new Set();PAPERS.forEach(p=>(p.categories||[]).forEach(c=>cats.add(c)));
 const el=document.getElementById('chips');
 el.innerHTML='<span class="chip data-chip" data-c="">All</span>'+[...cats].sort().map(c=>
  `<span class="chip" data-c="${esc(c)}">${esc(c)}</span>`).join('');
 el.querySelectorAll('.chip').forEach(ch=>ch.onclick=()=>{activeCat=ch.dataset.c||null;
  el.querySelectorAll('.chip').forEach(x=>x.classList.toggle('on',x===ch));render()});
 el.querySelector('.data-chip').classList.add('on');}
async function load(){try{const r=await fetch('papers.json');PAPERS=await r.json();
  renderChips();render()}catch(e){document.getElementById('list').innerHTML='<div class="empty">Failed to load catalog.</div>'}}
document.getElementById('q').addEventListener('input',render);
load();
</script>
</body>
</html>
'''
with open(os.path.join(OUT, "index.html"), "w") as f:
    f.write(HTML)
print(f"wrote {len(HTML)} bytes -> {OUT}/index.html")
