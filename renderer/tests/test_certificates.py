import copy
import hashlib
import json
from pathlib import Path

import pytest

from test_render import cli, engine, pdf, text


def certificate():
    return json.loads((Path(__file__).parent / "fixtures/certificate.json").read_text())


def test_certificate_exact_content_and_repeat_bytes():
    source = certificate()
    first = cli(source)
    reader = pdf(first)
    visible = text(reader)
    for key in ("serial", "name", "course", "batch", "completion_date", "attendance_basis", "operator", "signatory"):
        assert source[key] in visible
    assert first.stdout == cli(source).stdout
    assert not reader.attachments
    assert not reader.trailer["/Root"].get("/OpenAction")
    assert not any(page.get("/Annots") for page in reader.pages)
    fonts = [font.get_object() for page in reader.pages for font in page["/Resources"]["/Font"].get_object().values()]
    assert any("Certificate" in str(font["/BaseFont"]) for font in fonts)
    for font in fonts:
        descendants = font.get("/DescendantFonts", [font])
        for descendant in descendants:
            descriptor = descendant.get_object()["/FontDescriptor"].get_object()
            assert descriptor.get("/FontFile2") or descriptor.get("/FontFile3")


@pytest.mark.parametrize("field,value", [
    ("operator", ""), ("signatory", ""), ("template_id", "lawyerbano-finance-v1"),
    ("completion_date", "2026-02-30"), ("completion_date", "2026-11-23"),
    ("html", "<script>bad</script>"), ("url", "https://example.invalid"),
    ("name", "X" * 201), ("schema_version", True),
])
def test_certificate_closed_schema(field, value):
    source = certificate()
    source[field] = value
    result = cli(source)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_SCHEMA\n"


def test_certificate_text_escaping_and_exact_fidelity():
    source = certificate()
    source["name"] = '<img src="file:///etc/passwd"> Café'
    reader = pdf(cli(source))
    assert source["name"] in text(reader)
    assert not any(page.get("/Annots") for page in reader.pages)
    from lawyerbano_renderer.fidelity import check_fidelity
    raw = engine().render(source)
    changed = copy.deepcopy(source)
    changed["name"] = source["name"].replace("Café", "Cafe")
    with pytest.raises(engine().RenderError, match="^E_TEXT_FIDELITY$"):
        check_fidelity(raw, changed)


def test_certificate_supported_unicode_and_unsupported_glyph():
    source = certificate()
    source["name"] = "अदिति"
    assert source["name"] in text(pdf(cli(source)))
    source["name"] = "\U0010ffff"
    result = cli(source)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_GLYPH\n"


def test_certificate_snapshot_stays_unchanged():
    source = certificate()
    before = hashlib.sha256(json.dumps(source).encode()).digest()
    pdf(cli(source))
    assert before == hashlib.sha256(json.dumps(source).encode()).digest()
