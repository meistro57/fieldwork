from pydantic import BaseModel, Field


class ParseRequest(BaseModel):
    pdf_path: str = Field(..., min_length=1)


class ChartResult(BaseModel):
    index: int
    name: str = ""
    image_b64: str
    context_before: str
    context_after: str
    caption: str


class ParseResponse(BaseModel):
    markdown: str
    title: str
    sections: list[str]
    charts: list[ChartResult]
    latex_blocks: list[str]
    page_count: int = 0
    parse_seconds: float = 0.0


class HealthResponse(BaseModel):
    status: str
    marker_version: str
    marker_state: str = "idle"
    marker_error: str = ""
    load_seconds: float = 0.0
