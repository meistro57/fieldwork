"""FIELDWORK Marker service.

Wraps marker-pdf 1.x (PdfConverter API) behind a small FastAPI surface:

    GET  /health  -> readiness of the Marker models
    POST /parse   -> markdown, title, sections, charts, latex_blocks

Models are loaded once, in a background thread at startup (MARKER_PRELOAD=1,
the default), so /health answers immediately while the multi-GB model load runs.
/parse never returns a silent empty payload: if Marker cannot run it answers 503,
and if Marker produced no text it answers 422, so the Go pipeline marks the paper
failed instead of parsed.
"""

from __future__ import annotations

import base64
import io
import logging
import os
import re
import threading
import time
from contextlib import asynccontextmanager
from importlib import metadata as importlib_metadata
from pathlib import Path
from typing import Any

from fastapi import FastAPI, HTTPException
from fastapi.responses import JSONResponse

from models import ChartResult, HealthResponse, ParseRequest, ParseResponse

log = logging.getLogger("marker_service")
logging.basicConfig(level=os.getenv("LOG_LEVEL", "INFO").upper())

CONTEXT_WINDOW = int(os.getenv("MARKER_CONTEXT_WINDOW", "200"))
PRELOAD = os.getenv("MARKER_PRELOAD", "1").strip() not in ("0", "false", "no", "")


class MarkerEngine:
    """Owns the PdfConverter. Loads once, serializes conversions."""

    def __init__(self) -> None:
        self._converter: Any = None
        self._text_from_rendered: Any = None
        self._load_lock = threading.Lock()
        self._convert_lock = threading.Lock()
        self.state = "idle"  # idle | loading | ready | error
        self.error = ""
        self.load_seconds = 0.0

    def load(self) -> None:
        with self._load_lock:
            if self.state == "ready":
                return
            self.state = "loading"
            started = time.monotonic()
            try:
                from marker.converters.pdf import PdfConverter
                from marker.models import create_model_dict
                from marker.output import text_from_rendered

                log.info("loading marker models (first run downloads them)...")
                self._converter = PdfConverter(artifact_dict=create_model_dict())
                self._text_from_rendered = text_from_rendered
                self.load_seconds = round(time.monotonic() - started, 1)
                self.state = "ready"
                self.error = ""
                log.info("marker models ready in %.1fs", self.load_seconds)
            except Exception as exc:  # import or model load failure
                self.state = "error"
                self.error = f"{type(exc).__name__}: {exc}"
                log.exception("marker failed to load")

    def convert(self, pdf_path: str) -> tuple[str, dict[str, Any], dict[str, Any]]:
        if self.state != "ready":
            self.load()
        if self.state != "ready":
            raise RuntimeError(self.error or "marker not ready")

        with self._convert_lock:
            rendered = self._converter(pdf_path)
            markdown, _ext, images = self._text_from_rendered(rendered)
            metadata = getattr(rendered, "metadata", None) or {}
        return markdown or "", metadata if isinstance(metadata, dict) else {}, images or {}


engine = MarkerEngine()


@asynccontextmanager
async def lifespan(_app: FastAPI):
    if PRELOAD:
        threading.Thread(target=engine.load, name="marker-preload", daemon=True).start()
    yield


app = FastAPI(title="FIELDWORK Marker Service", version="0.3.0", lifespan=lifespan)


@app.get("/health", response_model=HealthResponse)
def health():
    body = HealthResponse(
        status="ok" if engine.state in ("ready", "loading", "idle") else "error",
        marker_version=get_marker_version(),
        marker_state=engine.state,
        marker_error=engine.error,
        load_seconds=engine.load_seconds,
    )
    if engine.state == "error":
        return JSONResponse(status_code=503, content=body.model_dump())
    return body


@app.post("/parse", response_model=ParseResponse)
def parse_pdf(req: ParseRequest) -> ParseResponse:
    pdf_path = Path(req.pdf_path).expanduser()
    if not pdf_path.exists():
        raise HTTPException(status_code=404, detail=f"pdf_path not found: {pdf_path}")
    if not pdf_path.is_file():
        raise HTTPException(status_code=400, detail="pdf_path must be a file")

    started = time.monotonic()
    try:
        markdown, metadata, images = engine.convert(str(pdf_path))
    except RuntimeError as exc:
        raise HTTPException(status_code=503, detail=f"marker unavailable: {exc}") from exc
    except Exception as exc:
        log.exception("conversion failed for %s", pdf_path)
        raise HTTPException(status_code=500, detail=f"marker conversion failed: {exc}") from exc

    if not markdown.strip():
        raise HTTPException(status_code=422, detail="marker produced no text for this pdf")

    response = ParseResponse(
        markdown=markdown,
        title=extract_title(metadata, markdown, pdf_path.stem),
        sections=extract_sections(markdown),
        charts=extract_charts(images, markdown),
        latex_blocks=extract_latex_blocks(markdown),
        page_count=page_count(metadata),
        parse_seconds=round(time.monotonic() - started, 1),
    )
    log.info(
        "parsed %s: %d chars, %d sections, %d charts, %d latex in %.1fs",
        pdf_path.name,
        len(markdown),
        len(response.sections),
        len(response.charts),
        len(response.latex_blocks),
        response.parse_seconds,
    )
    return response


# ---------------------------------------------------------------- extraction


def extract_title(metadata: dict[str, Any], markdown: str, fallback: str) -> str:
    title = metadata.get("title")
    if isinstance(title, str) and title.strip():
        return title.strip()

    toc = metadata.get("table_of_contents")
    if isinstance(toc, list) and toc:
        first = toc[0]
        if isinstance(first, dict):
            candidate = str(first.get("title", "")).strip()
            if candidate:
                return candidate[:300]

    for line in markdown.splitlines():
        candidate = line.strip()
        if candidate.startswith("#"):
            return candidate.lstrip("#").strip() or fallback
        if candidate and not candidate.startswith("!["):
            return candidate[:200]

    return fallback


def extract_sections(markdown: str) -> list[str]:
    sections: list[str] = []
    seen: set[str] = set()
    for line in markdown.splitlines():
        candidate = line.strip()
        if not candidate.startswith("#"):
            continue
        normalized = candidate.lstrip("#").strip().strip("*").strip()
        if normalized and normalized not in seen:
            seen.add(normalized)
            sections.append(normalized)
    return sections


def extract_latex_blocks(markdown: str) -> list[str]:
    blocks: list[str] = []
    for match in re.finditer(r"\$\$(.*?)\$\$", markdown, flags=re.DOTALL):
        snippet = match.group(1).strip()
        if snippet:
            blocks.append(snippet)
    for match in re.finditer(r"\\begin\{([^}]+)\}.*?\\end\{\1\}", markdown, flags=re.DOTALL):
        snippet = match.group(0).strip()
        if snippet:
            blocks.append(snippet)
    return blocks


CAPTION_RE = re.compile(r"^\s*(\*\*|_)?\s*(fig(ure)?\.?|table|plate)\s*\d", re.IGNORECASE)


def extract_charts(images: dict[str, Any], markdown: str) -> list[ChartResult]:
    """Turn Marker's extracted images into charts with surrounding context.

    Marker 1.x returns images as {filename: PIL.Image} and references each one
    in the markdown as ![](filename). We locate that reference to build the
    context windows, and take the next caption-looking line as the caption.
    """
    output: list[ChartResult] = []
    ordered = sorted(images.items(), key=lambda kv: _ref_position(markdown, kv[0]))

    for index, (name, image) in enumerate(ordered):
        image_b64 = image_to_png_b64(image)
        if not image_b64:
            continue

        pos = _ref_position(markdown, name)
        if pos >= len(markdown):
            before, after, caption = "", "", ""
        else:
            ref_end = markdown.find(")", pos) + 1 or pos
            before = markdown[max(0, pos - CONTEXT_WINDOW) : pos]
            after = markdown[ref_end : ref_end + CONTEXT_WINDOW]
            caption = find_caption(markdown[ref_end : ref_end + 1500])

        output.append(
            ChartResult(
                index=index,
                name=name,
                image_b64=image_b64,
                context_before=before.strip(),
                context_after=after.strip(),
                caption=caption,
            )
        )
    return output


def _ref_position(markdown: str, name: str) -> int:
    pos = markdown.find(f"]({name})")
    if pos < 0:
        return len(markdown) + 1
    return markdown.rfind("![", 0, pos) if markdown.rfind("![", 0, pos) >= 0 else pos


def find_caption(text_after: str) -> str:
    for line in text_after.splitlines()[:8]:
        if CAPTION_RE.match(line):
            return re.sub(r"(\*\*|__|(?<!\w)[*_]|[*_](?!\w))", "", line).strip()[:500]
    return ""


def image_to_png_b64(image: Any) -> str:
    try:
        buf = io.BytesIO()
        if hasattr(image, "save"):
            img = image if getattr(image, "mode", "RGB") in ("RGB", "L", "RGBA") else image.convert("RGB")
            img.save(buf, format="PNG")
            return base64.b64encode(buf.getvalue()).decode("ascii")
        if isinstance(image, (bytes, bytearray)):
            return base64.b64encode(bytes(image)).decode("ascii")
    except Exception:
        log.warning("could not encode image", exc_info=True)
    return ""


def page_count(metadata: dict[str, Any]) -> int:
    stats = metadata.get("page_stats")
    return len(stats) if isinstance(stats, list) else 0


def get_marker_version() -> str:
    try:
        return importlib_metadata.version("marker-pdf")
    except Exception:
        return "unknown"
