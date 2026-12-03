#!/usr/bin/env python3
"""Deterministic static catalog generator for the FIELDWORK research library.

Reads the verified 'fieldwork' Qdrant collection (read-only) and emits a
self-contained static site: site/index.html (search/filter, vanilla JS) +
site/papers.json (the derived catalog). No browser Qdrant access, no secrets,
no fulltext — title/authors/categories/date/summary/official links/lane counts/provenance.

Re-run on every verified paper to refresh; deterministic given the collection.
"""
import json, os, sys, urllib.request
from collections import defaultdict, Counter

QDRANT = os.environ.get("FIELDWORK_QDRANT_URL", "http://127.0.0.1:6333")
COLLECTION = "fieldwork"
OUT = os.path.join(os.path.dirname(__file__), "..", "site")


def scroll_all():
    pts = []
    offset = None
    while True:
        body = {"limit": 100, "with_payload": True, "with_vector": False}
        if offset is not None:
            body["offset"] = offset
        req = urllib.request.Request(
            f"{QDRANT}/collections/{COLLECTION}/points/scroll",
            data=json.dumps(body).encode(),
            headers={"Content-Type": "application/json"},
        )
        with urllib.request.urlopen(req, timeout=30) as resp:
            result = json.load(resp)["result"]
        pts.extend(result.get("points", []))
        nxt = result.get("next_page_offset")
        if nxt is None:
            return pts
        offset = nxt


def build_catalog(pts):
    papers = {}
    for p in pts:
        pay = p["payload"]
        aid = pay.get("arxiv_id") or pay.get("id")
        if not aid:
            continue
        e = papers.setdefault(aid, {
            "arxiv_id": aid,
            "title": None,
            "authors": [],
            "categories": [],
            "submitted_at": None,
            "ingested_at": None,
            "summary": None,
            "abs_url": None,
            "pdf_url": None,
            "embedding_model": None,
            "lanes": Counter(),
            "total_points": 0,
            "sections": set(),
        })
        e["total_points"] += 1
        e["lanes"][pay.get("point_type", "unknown")] += 1
        e["title"] = e["title"] or pay.get("title")
        if pay.get("authors"):
            e["authors"] = pay["authors"]
        if pay.get("categories"):
            e["categories"] = list(pay["categories"])
        e["submitted_at"] = e["submitted_at"] or pay.get("submitted_at")
        e["ingested_at"] = e["ingested_at"] or pay.get("ingested_at")
        e["summary"] = e["summary"] or pay.get("abstract")
        if pay.get("pdf_url"):
            e["pdf_url"] = pay["pdf_url"]
        if pay.get("embedding_model"):
            e["embedding_model"] = pay["embedding_model"]
        if pay.get("section"):
            e["sections"].add(pay["section"])
        # derive official abs link (arxiv_id -> abs URL)
        base = aid.split("v")[0] if aid.count("v") and aid[-1].isdigit() else aid
        # keep full id in URL (arxiv accepts versioned abs links)
        e["abs_url"] = f"https://arxiv.org/abs/{aid}"

    out = []
    for aid, e in papers.items():
        rec = dict(e)
        rec["lanes"] = dict(rec["lanes"])
        rec["sections"] = sorted(rec["sections"])
        out.append(rec)
    out.sort(key=lambda r: (r["submitted_at"] or "", r["arxiv_id"]))
    return out


def main():
    pts = scroll_all()
    catalog = build_catalog(pts)
    os.makedirs(OUT, exist_ok=True)
    with open(os.path.join(OUT, "papers.json"), "w") as f:
        json.dump(catalog, f, indent=2, ensure_ascii=False)
    print(f"wrote {len(catalog)} papers / {len(pts)} points -> {OUT}/papers.json")


if __name__ == "__main__":
    main()
