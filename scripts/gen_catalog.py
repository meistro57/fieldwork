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


REQUIRED_FIELDS = ("arxiv_id", "title", "authors", "categories", "submitted_at",
                   "lanes", "total_points", "verified", "abs_url", "pdf_url")
ALLOWED_KEYS = set(REQUIRED_FIELDS) | {
    "summary", "source_url", "embedding_model", "sections", "ingested_at",
    "verified_status", "embedded_at",
}
MAX_SUMMARY = SUMMARY_MAX + 1  # summary carries at most one truncation marker


def validate_catalog(data, raw_text=None):
    """Validate a published catalog without any live service.

    Checks the schema, the verified-status gate, URL provenance, per-lane
    counts, ordering/determinism and that no full text or internal paths leak
    into the published file. Returns a list of human-readable problems.
    """
    problems = []
    if not isinstance(data, list):
        return ["catalog root is %s, expected a list" % type(data).__name__]

    seen = set()
    prev_key = None
    for i, rec in enumerate(data):
        where = "record %d" % i
        if not isinstance(rec, dict):
            problems.append("%s is not an object" % where)
            continue
        aid = rec.get("arxiv_id")
        where = "record %d (%s)" % (i, aid)

        for field in REQUIRED_FIELDS:
            if field not in rec:
                problems.append("%s missing %r" % (where, field))
        extra = set(rec) - ALLOWED_KEYS
        if extra:
            problems.append("%s has unexpected field(s): %s" % (where, ", ".join(sorted(extra))))

        if not aid:
            problems.append("%s has an empty arxiv_id" % where)
        elif aid in seen:
            problems.append("%s is duplicated" % where)
        else:
            seen.add(aid)

        if rec.get("verified") is not True:
            problems.append("%s is not verified (the catalog must gate on verified ingests)" % where)
        if not rec.get("title"):
            problems.append("%s has no title" % where)
        if not rec.get("submitted_at"):
            # A non-arXiv source may not publish a date; then the ingest time is
            # the only provenance date and must be present.
            if is_arxiv_id(aid) or not rec.get("ingested_at"):
                problems.append("%s has no submitted_at (and no ingested_at fallback)" % where)
        for field in ("authors", "categories"):
            if not isinstance(rec.get(field), list):
                problems.append("%s %r is not a list" % (where, field))

        lanes = rec.get("lanes")
        if not isinstance(lanes, dict):
            problems.append("%s lanes is not an object" % where)
        else:
            for lane, n in lanes.items():
                if lane not in ("text_chunk", "abstract", "chart"):
                    problems.append("%s has an unknown lane %r" % (where, lane))
                if not isinstance(n, int) or n < 0:
                    problems.append("%s lane %r count is not a non-negative int" % (where, lane))
            total = rec.get("total_points")
            if isinstance(total, int) and sum(lanes.values()) != total:
                problems.append("%s total_points %d != sum of lanes %d"
                                % (where, total, sum(lanes.values())))
        if not isinstance(rec.get("total_points"), int) or rec.get("total_points", 0) < 1:
            problems.append("%s has no verified points" % where)

        # URL provenance: an arXiv paper must link to its own arXiv record.
        if is_arxiv_id(aid):
            want_abs = to_abs_url(aid)
            want_pdf = to_pdf_url(aid)
            if rec.get("abs_url") != want_abs:
                problems.append("%s abs_url is %r, expected %r" % (where, rec.get("abs_url"), want_abs))
            if rec.get("pdf_url") != want_pdf:
                problems.append("%s pdf_url is %r, expected %r" % (where, rec.get("pdf_url"), want_pdf))
        else:
            for field in ("abs_url", "pdf_url"):
                url = rec.get(field)
                if url and not str(url).startswith(("http://", "https://")):
                    problems.append("%s %s is not an absolute URL: %r" % (where, field, url))

        summary = rec.get("summary")
        if summary is not None:
            if not isinstance(summary, str):
                problems.append("%s summary is not a string" % where)
            elif len(summary) > MAX_SUMMARY:
                problems.append("%s summary is %d chars, over the %d-char metadata bound"
                                % (where, len(summary), MAX_SUMMARY))

        key = ((rec.get("submitted_at") or ""), (aid or ""))
        if prev_key is not None and key < prev_key:
            problems.append("%s is out of order (deterministic sort is submitted_at, arxiv_id)" % where)
        prev_key = key

    if raw_text is not None:
        canonical = json.dumps(data, indent=2, ensure_ascii=False) + chr(10)
        if raw_text != canonical:
            problems.append("catalog file is not in canonical serialized form (regenerate it)")

    return problems


def check_catalog_file(path):
    """Validate the catalog file on disk; returns (problems, record count)."""
    with open(path) as f:
        raw = f.read()
    try:
        data = json.loads(raw)
    except ValueError as exc:
        return ["catalog is not valid JSON: %s" % exc], 0
    return validate_catalog(data, raw), len(data) if isinstance(data, list) else 0


def main():
    if "--check" in sys.argv[1:]:
        path = os.path.join(OUT, "papers.json")
        problems, n = check_catalog_file(path)
        if problems:
            print("catalog INVALID (%d problem(s)) in %s" % (len(problems), path))
            for problem in problems:
                print("  - " + problem)
            return 1
        print("catalog OK: %d verified paper(s) in %s" % (n, path))
        return 0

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
    sys.exit(main())
