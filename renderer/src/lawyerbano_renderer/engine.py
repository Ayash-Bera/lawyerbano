import ctypes
import hashlib
import io
import json
import logging
import os
from pathlib import Path
import platform
import unicodedata
from datetime import timezone
from importlib.metadata import version

from fontTools.ttLib import TTFont
from jinja2 import Environment, StrictUndefined

from .protocol import MAX_PAGES, MAX_PDF, RenderError, display_time, money, parse_time

PACKAGE = Path(__file__).resolve().parent
os.environ["FONTCONFIG_FILE"] = str(PACKAGE / "fonts.conf")
os.environ["FONTCONFIG_PATH"] = str(PACKAGE)

from weasyprint import CSS, HTML  # noqa: E402
from weasyprint.text.fonts import FontConfiguration  # noqa: E402
from weasyprint.urls import FatalURLFetchingError, URLFetcher, URLFetcherResponse  # noqa: E402


class AssetDenied(FatalURLFetchingError):
    pass


def manifest():
    return json.loads((PACKAGE / "manifest.json").read_text(encoding="utf-8"))


def asset_bytes(path, expected):
    target = PACKAGE / path
    if target.is_symlink() or not target.resolve().is_relative_to(PACKAGE):
        raise RenderError("E_ASSET")
    try:
        data = target.read_bytes()
    except OSError:
        raise RenderError("E_ASSET") from None
    if hashlib.sha256(data).hexdigest() != expected:
        raise RenderError("E_ASSET")
    return data


class TrustedFetcher(URLFetcher):
    def __init__(self):
        self.assets = {
            "renderer:font/" + entry["filename"]: (
                "assets/fonts/" + entry["filename"], entry["sha256"]
            ) for entry in manifest()["fonts"]
        }

    def fetch(self, url, headers=None):
        if url not in self.assets:
            raise AssetDenied("E_ASSET")
        path, digest = self.assets[url]
        return URLFetcherResponse(url, io.BytesIO(asset_bytes(path, digest)),
                                  {"Content-Type": "font/ttf"})


class BoundedPDF(io.BytesIO):
    def write(self, data):
        if self.tell() + len(data) > MAX_PDF:
            raise RenderError("E_OUTPUT_SIZE")
        return super().write(data)


class _RenderLog(logging.Handler):
    def __init__(self):
        super().__init__(logging.WARNING)
        self.problem = False

    def emit(self, record):
        self.problem = True


def _check_environment(info):
    if platform.system() != "Linux" or platform.machine() != "x86_64":
        raise RenderError("E_ENVIRONMENT")
    if platform.python_version() != info["python_version"]:
        raise RenderError("E_ENVIRONMENT")
    for name, expected in info["python_dependencies"].items():
        if version(name) != expected:
            raise RenderError("E_ENVIRONMENT")
    for library, symbol, expected in info["native_apis"]:
        handle = ctypes.CDLL(library)
        function = getattr(handle, symbol)
        function.restype = ctypes.c_char_p
        if function().decode("ascii") != expected:
            raise RenderError("E_ENVIRONMENT")


def _strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for child in value.values():
            yield from _strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from _strings(child)


def _check_glyphs(snapshot, info):
    coverage = set()
    for entry in info["fonts"]:
        data = asset_bytes("assets/fonts/" + entry["filename"], entry["sha256"])
        with TTFont(io.BytesIO(data), lazy=True) as font:
            if font["OS/2"].fsType != 0:
                raise RenderError("E_ASSET")
            coverage.update(code for code, glyph in font.getBestCmap().items()
                            if glyph != ".notdef")
    # Join controls participate in Indic/Arabic shaping without standalone glyphs.
    coverage.update(map(ord, "\n\r\t\u200c\u200d"))
    for value in _strings(snapshot):
        if any(ord(char) not in coverage for char in value):
            raise RenderError("E_GLYPH")


def _direction(value):
    for char in value:
        direction = unicodedata.bidirectional(char)
        if direction in ("R", "AL"):
            return "rtl"
        if direction == "L":
            return "ltr"
    return "ltr"


def render(snapshot):
    info = manifest()
    _check_environment(info)
    for path, digest in info["assets"].items():
        asset_bytes(path, digest)
    _check_glyphs(snapshot, info)
    environment = Environment(autoescape=True, undefined=StrictUndefined)
    environment.filters.update(money=money, display_time=display_time, direction=_direction)
    certificate = snapshot["kind"] == "certificate"
    asset = "certificate" if certificate else "finance"
    template = environment.from_string((PACKAGE / f"assets/{asset}.html").read_text())
    # UTC avoids the engine losing a negative zero hour in sub-hour offsets.
    metadata_time = parse_time(snapshot["issued_at"]).astimezone(timezone.utc)
    html = template.render(
        d=snapshot, title="Certificate" if certificate else "Invoice" if snapshot["kind"] == "invoice" else "Credit note",
        metadata_time=metadata_time.isoformat(timespec="seconds").replace("+00:00", "Z"),
    )
    fetcher = TrustedFetcher()
    font_config = FontConfiguration()
    logger = logging.getLogger("weasyprint")
    handler = _RenderLog()
    logger.addHandler(handler)
    try:
        css = CSS(string=(PACKAGE / f"assets/{asset}.css").read_text(),
                  url_fetcher=fetcher, font_config=font_config)
        document = HTML(string=html, url_fetcher=fetcher).render(
            stylesheets=[css], font_config=font_config, presentational_hints=False,
        )
        if len(document.pages) > MAX_PAGES:
            raise RenderError("E_PAGE_LIMIT")
        if handler.problem:
            raise RenderError("E_RENDER")
        output = BoundedPDF()
        document.write_pdf(target=output, pdf_identifier=snapshot["document_id"].encode("ascii"))
        if handler.problem:
            raise RenderError("E_RENDER")
        return output.getvalue()
    finally:
        logger.removeHandler(handler)
