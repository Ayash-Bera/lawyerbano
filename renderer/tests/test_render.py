import importlib
import io
import json
import os
from datetime import datetime, timezone
from pathlib import Path
import subprocess
import sys

from pypdf import PdfReader
import pytest

ROOT = Path(__file__).resolve().parents[1]


def cli(snapshot=None, *, raw=None, extra_env=None):
    env = dict(os.environ, PYTHONPATH=str(ROOT / "src"))
    env.update(extra_env or {})
    return subprocess.run(
        [sys.executable, "-m", "lawyerbano_renderer"],
        input=raw if raw is not None else json.dumps(snapshot).encode(),
        capture_output=True, env=env, timeout=20, check=False,
    )


def pdf(result):
    assert result.returncode == 0, result.stderr
    assert result.stderr == b""
    assert result.stdout.startswith(b"%PDF-")
    assert result.stdout.endswith(b"%%EOF\n")
    assert len(result.stdout) <= 10 * 1024 * 1024
    reader = PdfReader(io.BytesIO(result.stdout), strict=True)
    assert 1 <= len(reader.pages) <= 20
    return reader


def text(reader):
    return "\n".join(page.extract_text() for page in reader.pages)


def test_actual_invoice_cli(snapshot):
    reader = pdf(cli(snapshot))
    extracted = text(reader)
    for expected in ["Invoice", "TEST-INV-0001", "TEST ONLY: Example Buyer",
                     "INR 110.00", "10% (test only)", "2026-04-02 01:45:30"]:
        assert expected in extracted
    assert reader.trailer["/Root"]["/Lang"] == "en-IN"
    assert reader.metadata.creation_date.isoformat() == "2026-04-01T20:15:30+00:00"
    assert reader.metadata.modification_date == reader.metadata.creation_date
    assert not reader.attachments
    assert not reader.trailer["/Root"].get("/OpenAction")
    assert not reader.pages[0].get("/Annots")


@pytest.mark.parametrize("offset,visible", [
    ("-00:30", "2026-04-02 02:15:30"), ("-00:01", "2026-04-02 01:46:30"),
    ("+05:30", "2026-04-01 20:15:30"), ("-05:30", "2026-04-02 07:15:30"),
    ("+00:30", "2026-04-02 01:15:30"),
])
def test_metadata_preserves_supplied_instant_and_repeat_bytes(snapshot, offset, visible):
    snapshot["issued_at"] = "2026-04-01T20:15:30.123456" + offset
    expected = datetime.fromisoformat(snapshot["issued_at"]).astimezone(timezone.utc).replace(microsecond=0)
    first = cli(snapshot)
    reader = pdf(first)
    assert reader.metadata.creation_date == expected
    assert reader.metadata.modification_date == expected
    assert reader.trailer["/ID"][0].original_bytes == snapshot["document_id"].encode()
    assert visible + " +05:30 (Asia/Kolkata)" in text(reader)
    second = cli(snapshot)
    pdf(second)
    assert first.stdout == second.stdout


def test_actual_credit_note_cli(snapshot):
    snapshot["kind"] = "credit_note"
    snapshot["number"] = "TEST-CN-0001"
    snapshot["original_document"] = {
        "document_id": "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
        "number": "TEST-INV-PRIOR", "issued_at": "2026-03-31T23:59:59+05:30",
    }
    extracted = text(pdf(cli(snapshot)))
    for expected in ["Credit note", "TEST-CN-0001", "TEST-INV-PRIOR",
                     "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "2026-03-31 23:59:59"]:
        assert expected in extracted


def test_pdf_preserves_maximum_paise_and_supplied_inconsistent_totals(snapshot):
    snapshot["subtotal_paise"] = 9000000000000000
    snapshot["total_paise"] = 1
    extracted = text(pdf(cli(snapshot)))
    assert "INR 9,00,00,00,00,00,000.00" in extracted
    assert "INR 0.01" in extracted


def test_plain_text_is_escaped_and_never_creates_links(snapshot):
    snapshot["buyer"]["name"] = '<img src="file:///etc/passwd"> & <script>x</script>'
    snapshot["notes"] = ['<style>@import "https://example.invalid/x";</style>',
                         "https://example.invalid/", "$(touch /tmp/forbidden)"]
    reader = pdf(cli(snapshot))
    extracted = text(reader)
    assert snapshot["buyer"]["name"] in extracted
    assert snapshot["notes"][0] in extracted
    assert not any(page.get("/Annots") for page in reader.pages)


@pytest.mark.xfail(strict=True, reason="Pinned engine loses Unicode cluster mappings; candidate proof only")
def test_candidate_multiscript_extraction_proof_gate(snapshot):
    snapshot["buyer"]["name"] = "TEST: Aditi अदिति শ্রেয়া"
    snapshot["lines"][0]["description"] = "क्षेत्र ज्ञान प्रार्थना किंतु বাংলা শ্রদ্ধা যুক্তি ক্ষত্রিয় Cafe\u0301"
    snapshot["notes"] += ["TEST RTL: العربية עברית 123", "क्\u200dष ক্\u200cষ"]
    reader = PdfReader(io.BytesIO(engine().render(snapshot)), strict=True)
    extracted = text(reader)
    for word in ["अदिति", "শ্রেয়া", "क्षेत्र", "ज्ञान", "শ্রদ্ধা", "যুক্তি", "Cafe\u0301"]:
        assert word in extracted
    names = {str(font.get_object()["/BaseFont"]) for page in reader.pages
             for font in page["/Resources"]["/Font"].get_object().values()}
    for script in ["Sans", "Devanagari", "Bengali", "Arabic", "Hebrew"]:
        assert any(script in name for name in names), names


@pytest.mark.parametrize("buyer,description", [
    ("अदिति", "किंतु"), ("শ্রেয়া", "যুক্তি"), ("العربية עברית", "TEST"),
])
def test_cli_refuses_reproduced_text_fidelity_failures(snapshot, buyer, description):
    snapshot["buyer"]["name"] = buyer
    snapshot["lines"][0]["description"] = description
    result = cli(snapshot)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_TEXT_FIDELITY\n"


def test_supported_multiscript_cli_preserves_codepoints(snapshot):
    snapshot["buyer"]["name"] = "अदिति"
    snapshot["lines"][0]["description"] = "क्षेत्र ज्ञान বাংলা Cafe\u0301"
    extracted = text(pdf(cli(snapshot)))
    for value in ["अदिति", "क्षेत्र", "ज्ञान", "বাংলা", "Cafe\u0301"]:
        assert value in extracted


def test_long_names_and_unbroken_words_do_not_drop_text(snapshot):
    snapshot["buyer"]["name"] = "ABCD" * 50
    snapshot["seller"]["name"] = "বাংলা नाम Test " * 10
    snapshot["lines"][0]["description"] = "LONG" * 250
    snapshot["notes"] = ["END-OF-DOCUMENT"]
    extracted = "".join(text(pdf(cli(snapshot))).split())
    assert snapshot["buyer"]["name"] in extracted
    assert snapshot["lines"][0]["description"] in extracted
    assert "END-OF-DOCUMENT" in extracted


@pytest.mark.parametrize("value", ["\U0010ffff", "漢字", "\u0378"])
def test_missing_glyphs_fail_closed_without_payload_logs(snapshot, value):
    snapshot["buyer"]["name"] = "PRIVATE " + value
    result = cli(snapshot)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_GLYPH\n"


@pytest.mark.parametrize("raw,code", [(b"\xff", b"E_JSON\n"),
    (b"{} {}", b"E_JSON\n"), (b"[]", b"E_SCHEMA\n"),
    (b" " * 262145, b"E_INPUT_SIZE\n")])
def test_cli_invalid_input_is_bounded_and_private(raw, code):
    result = cli(raw=raw)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == code


def test_repeat_input_produces_identical_pdf_across_fresh_processes(snapshot):
    first = cli(snapshot, extra_env={"TZ": "UTC", "PYTHONHASHSEED": "1"})
    second = cli(snapshot, extra_env={"TZ": "Pacific/Honolulu", "PYTHONHASHSEED": "987",
                                      "SOURCE_DATE_EPOCH": "1"})
    pdf(first)
    pdf(second)
    assert first.stdout == second.stdout
    identifier = PdfReader(io.BytesIO(first.stdout)).trailer["/ID"][0].original_bytes
    assert identifier == snapshot["document_id"].encode()


def test_excessive_pages_rejected_before_output(snapshot):
    line = snapshot["lines"][0]
    line["description"] = "Full page test paragraph. " * 38
    line["tax_lines"] = [{"label": "Test levy " + str(i), "rate_display": "TEST",
                          "amount_paise": 0} for i in range(10)]
    snapshot["lines"] = [line] * 80
    result = cli(snapshot)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_PAGE_LIMIT\n"


def engine():
    try:
        return importlib.import_module("lawyerbano_renderer.engine")
    except ModuleNotFoundError:
        pytest.fail("PDF renderer is not implemented")


def test_output_buffer_enforces_limit_before_keeping_excess_bytes():
    buffer = engine().BoundedPDF()
    buffer.write(b"x" * (10 * 1024 * 1024))
    with pytest.raises(engine().RenderError, match="^E_OUTPUT_SIZE$"):
        buffer.write(b"x")
    assert len(buffer.getvalue()) == 10 * 1024 * 1024


@pytest.mark.parametrize("url", ["https://example.invalid/logo.png", "http://127.0.0.1/x",
    "file:///etc/passwd", "file:///tmp/secret", "data:text/css,body{}",
    "renderer:font/../../etc/passwd", "renderer:font/NotoSans-Regular.ttf?x=1"])
def test_fetcher_has_no_network_or_arbitrary_file_fallback(url):
    with pytest.raises(engine().AssetDenied):
        engine().TrustedFetcher().fetch(url)


@pytest.mark.parametrize("html", [
    '<style>@import url("file:///etc/passwd");</style>',
    '<style>body{background:url("https://example.invalid/x")}</style>x',
    '<style>@font-face{font-family:Bad;src:url("file:///tmp/font.ttf")}body{font-family:Bad}</style>x',
])
def test_indirect_css_assets_are_fatal(html):
    renderer = engine()
    from weasyprint import HTML
    with pytest.raises(renderer.AssetDenied):
        HTML(string=html, url_fetcher=renderer.TrustedFetcher()).write_pdf()
