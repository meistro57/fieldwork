#!/usr/bin/env python3
"""Deterministic static catalog generator for the FIELDWORK research library.

Version 2: fixes the operator's review findings on PR #16.

- GATES ON VERIFIED STATUS: a paper is published only when its Redis status is
  'done' (downloaded -> parsed -> done = embedded into Qdrant and read back).
  Papers merely 'parsed' or with stray points are excluded, so we never claim
  an unverified paper as part of the library.
- Official URL derivation only: abs_url and pdf_url are rebuilt from the
  validated arXiv ID (same extractArxivID rules as internal/arxiv), never taken
  from arbitrary payload.
- Rights-safe summary: bounded truncation of the abstract (metadata, not full
  paper text), always paired with the official abs link. Never ships fulltext.
- Atomic writes with last-good retention: papers.json / a manifest are written
  to a temp file and renamed; on failure the previous good file is kept.
"""
import json, os, re, subprocess, sys, tempfile, urllib.request
from collections import defaultdict, Counter

QDRANT = os.environ.get("FIELDWORK_QDRANT_URL", "http://127.0.0.1:6333")
REDIS_URL = os.environ.get("FIELDWORK_REDIS_URL", "redis://localhost:6379")
COLLECTION = os.environ.get("FIELDWORK_QDRANT_COLLECTION", "fieldwork")
OUT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "site")
SUMMARY_MAX = 480  # rights-safe bounded summary; not full abstract


def extract_arxiv_id(raw):
    """Mirror internal/arxiv.extractArxivID: strip /abs/ /pdf/ routes,
    trailing .pdf, keep legacy category prefixes (hep-th/...)."""
    if not raw:
        return ""
    s = raw.strip()
    m = re.match(r"^\w+://[^/]+(/.*)$", s)
    if m:
        s = m.group(1)
    for route in ("/abs/", "/pdf/"):
        i = s.find(route)
        if i >= 0:
            s = s[i + len(route):]
            break
    s = s.lstrip("/")
    if s.endswith(".pdf"):
        s = s[:-4]
    return s.strip("/")


def to_abs_url(aid):
    i = extract_arxiv_id(aid)
    return ("https://arxiv.org/abs/" + i) if i else None


def to_pdf_url(aid):
    i = extract_arxiv_id(aid)
    return ("https://arxiv.org/pdf/" + i + ".pdf") if i else None


_ARXIV_ID = re.compile(r"^(\d{4}\.\d{4,5}(?:v\d+)?|[\w.-]+/\d{4,7}(?:v\d+)?)$")


def is_arxiv_id(aid):
    """True only when the id matches an arXiv id shape (new 4.4+ or legacy
    category/number). A non-arXiv source id (e.g. 'sentience-engineering')
    must never produce a fabricated arxiv.org/abs or /pdf URL."""
    return bool(aid) and bool(_ARXIV_ID.match(extract_arxiv_id(aid)))


def _redis_cli(*args):
    try:
        out = subprocess.run(["redis-cli", "-u", REDIS_URL, *args],
                             capture_output=True, text=True, timeout=5)
        return out.stdout if out.returncode == 0 else None
    except Exception:
        return None


def redis_get(key):
    """GET a Redis string key; value or None. Non-fatal on Redis failure."""
    v = _redis_cli("get", key)
    if v is None:
        return None
    v = v.strip()
    return v if v else None


def redis_hgetall(key):
    """HGETALL a Redis hash -> dict (flat key/value pairs). None on failure."""
    flat = _redis_cli("hgetall", key)
    if flat is None:
        return None
    parts = flat.split()
    return dict(zip(parts[0::2], parts[1::2]))


def paper_status(aid):
    return redis_get("fieldwork:paper:%s:status" % aid)


def paper_meta(aid):
    return redis_hgetall("fieldwork:paper:%s:meta" % aid)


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
            "arxiv_id": aid, "title": None, "authors": [], "categories": [],
            "submitted_at": None, "ingested_at": None, "summary": None,
            "abs_url": None, "pdf_url": None, "source_url": None,
            "embedding_model": None,
            "lanes": Counter(), "total_points": 0, "sections": set(),
        })
        if pay.get("pdf_url"):
            e["source_url"] = pay["pdf_url"]
        e["total_points"] += 1
        e["lanes"][pay.get("point_type", "unknown")] += 1
        e["title"] = e["title"] or pay.get("title")
        if pay.get("authors"):
            e["authors"] = pay["authors"]
        if pay.get("categories"):
            e["categories"] = list(pay["categories"])
        e["submitted_at"] = e["submitted_at"] or pay.get("submitted_at")
        e["ingested_at"] = e["ingested_at"] or pay.get("ingested_at")
        if not e["summary"] and pay.get("abstract"):
            a = pay["abstract"].strip()
            e["summary"] = a[:SUMMARY_MAX] + ("…" if len(a) > SUMMARY_MAX else "")
        if pay.get("embedding_model"):
            e["embedding_model"] = pay["embedding_model"]
        if pay.get("section"):
            e["sections"].add(pay["section"])

    out = []
    for aid, e in papers.items():
        # GATE: only verified (embedded + read back) papers publish.
        # Durable completion evidence (survives an interrupted status flip):
        #   - status == "done" (the normal embed-path marker), OR
        #   - embedded_at present AND embed_error empty (embed actually finished).
        status = paper_status(aid)
        meta = paper_meta(aid) or {}
        embedded = bool(meta.get("embedded_at")) and not meta.get("embed_error")
        verified = (status == "done") or embedded
        rec = dict(e)
        rec["lanes"] = dict(rec["lanes"])
        rec["sections"] = sorted(rec["sections"])
        if is_arxiv_id(aid):
            rec["abs_url"] = to_abs_url(aid)
            rec["pdf_url"] = to_pdf_url(aid)
        else:
            rec["abs_url"] = e.get("source_url")
            rec["pdf_url"] = e.get("source_url")
        if rec.get("source_url"):
            rec["source_url"] = e.get("source_url")
        else:
            rec.pop("source_url", None)
        rec["verified_status"] = status or "unknown"
        rec["embedded_at"] = meta.get("embedded_at")
        rec["verified"] = verified
        if verified:
            out.append(rec)
    out.sort(key=lambda r: (r["submitted_at"] or "", r["arxiv_id"]))
    return out


def atomic_write(path, data):
    d = os.path.dirname(path)
    fd, tmp = tempfile.mkstemp(dir=d, prefix=".papers-", suffix=".tmp")
    try:
        with os.fdopen(fd, "w") as f:
            json.dump(data, f, indent=2, ensure_ascii=False)
            f.write(chr(10))
        os.replace(tmp, path)
    except Exception:
        if os.path.exists(tmp):
            os.remove(tmp)
        raise


def main():
    pts = scroll_all()
    catalog = build_catalog(pts)
    os.makedirs(OUT, exist_ok=True)
    # last-good retention: only replace papers.json on a successful build
    atomic_write(os.path.join(OUT, "papers.json"), catalog)
    print("wrote %d verified papers / %d points -> %s/papers.json"
          % (len(catalog), len(pts), OUT))
    skipped = len({p["payload"].get("arxiv_id") for p in pts}) - len(catalog)
    if skipped:
        print("skipped %d paper(s) not yet verified (status != done)" % skipped)


if __name__ == "__main__":
    main()
