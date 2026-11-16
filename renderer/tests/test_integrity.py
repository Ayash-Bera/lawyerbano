import copy
import hashlib
import json
import os
import subprocess
import sys
import time

import pytest

from test_render import ROOT, cli, engine, pdf


def test_trusted_assets_have_matching_manifest_hashes():
    renderer = engine()
    for path, digest in renderer.manifest()["assets"].items():
        assert hashlib.sha256(renderer.asset_bytes(path, digest)).hexdigest() == digest
    response = renderer.TrustedFetcher().fetch("renderer:font/NotoSans-Regular.ttf")
    try:
        assert response.read(4) == b"\x00\x01\x00\x00"
    finally:
        response.close()


@pytest.mark.parametrize("kind", ["changed", "missing", "symlink"])
def test_changed_missing_or_linked_assets_fail_closed(tmp_path, monkeypatch, kind):
    renderer = engine()
    monkeypatch.setattr(renderer, "PACKAGE", tmp_path)
    path = tmp_path / "font.ttf"
    digest = hashlib.sha256(b"expected font").hexdigest()
    if kind == "changed":
        path.write_bytes(b"changed")
    elif kind == "symlink":
        target = tmp_path / "target.ttf"
        target.write_bytes(b"expected font")
        path.symlink_to(target)
    with pytest.raises(renderer.RenderError, match="^E_ASSET$"):
        renderer.asset_bytes("font.ttf", digest)


def test_fidelity_keeps_real_word_separators(snapshot):
    from lawyerbano_renderer.fidelity import check_fidelity
    snapshot["buyer"]["name"] = "AB CD"
    data = engine().render(snapshot)
    changed = copy.deepcopy(snapshot)
    changed["buyer"]["name"] = "ABCD"
    with pytest.raises(engine().RenderError, match="^E_TEXT_FIDELITY$"):
        check_fidelity(data, changed)


@pytest.mark.parametrize("rendered_name", ["XTestName", "TestNameX", "TestName TestName"])
def test_fidelity_rejects_extra_characters_at_field_boundaries(snapshot, rendered_name):
    from lawyerbano_renderer.fidelity import check_fidelity
    snapshot["buyer"]["name"] = rendered_name
    data = engine().render(snapshot)
    expected = copy.deepcopy(snapshot)
    expected["buyer"]["name"] = "TestName"
    with pytest.raises(engine().RenderError, match="^E_TEXT_FIDELITY$"):
        check_fidelity(data, expected)


@pytest.mark.parametrize("different", ["Cafe", "Cafe\u0301", "Caf\u00a0é", "Café\u200c", "Café\u200d"])
def test_fidelity_does_not_normalize_away_unicode_differences(snapshot, different):
    from lawyerbano_renderer.fidelity import check_fidelity
    snapshot["buyer"]["name"] = "Café"
    data = engine().render(snapshot)
    changed = copy.deepcopy(snapshot)
    changed["buyer"]["name"] = different
    with pytest.raises(engine().RenderError, match="^E_TEXT_FIDELITY$"):
        check_fidelity(data, changed)


@pytest.mark.parametrize("separator", [" ", "\t", "\r", "\n", "\f"])
def test_fidelity_allows_only_the_documented_ascii_layout_separators(snapshot, separator):
    from lawyerbano_renderer.fidelity import check_fidelity
    snapshot["buyer"]["name"] = "Test Buyer"
    data = engine().render(snapshot)
    expected = copy.deepcopy(snapshot)
    expected["buyer"]["name"] = "Test" + separator + "Buyer"
    check_fidelity(data, expected)


def test_supplied_layout_whitespace_and_line_wrapping_are_supported(snapshot):
    snapshot["buyer"]["name"] = "Test\nBuyer"
    snapshot["lines"][0]["description"] = "WRAPPED" * 140
    pdf(cli(snapshot))


def test_arguments_cannot_select_paths_or_options(snapshot):
    result = subprocess.run(
        [sys.executable, "-m", "lawyerbano_renderer", "--output", "/tmp/forbidden"],
        input=json.dumps(snapshot).encode(), capture_output=True,
        env=dict(os.environ, PYTHONPATH=str(ROOT / "src")), timeout=20,
    )
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_ARGUMENTS\n"


def test_unterminated_stdin_stops_with_internal_wall_budget():
    start = time.monotonic()
    with subprocess.Popen(
        [sys.executable, "-m", "lawyerbano_renderer"], stdin=subprocess.PIPE,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        env=dict(os.environ, PYTHONPATH=str(ROOT / "src")),
    ) as process:
        process.wait(timeout=20)
        assert process.returncode != 0
        assert process.stdout.read() == b""
        assert process.stderr.read() == b"E_RESOURCE\n"
    assert time.monotonic() - start < 20


def test_actual_twenty_page_boundary(snapshot):
    line = snapshot["lines"][0]
    line["tax_lines"] = []
    snapshot["lines"] = [line] * 88
    assert len(pdf(cli(snapshot)).pages) == 20
    snapshot["lines"] = [line] * 92
    result = cli(snapshot)
    assert result.returncode != 0
    assert result.stdout == b""
    assert result.stderr == b"E_PAGE_LIMIT\n"


def test_runtime_requires_the_attested_python_version():
    info = engine().manifest()
    info["python_version"] = "0.0.0"
    with pytest.raises(engine().RenderError, match="^E_ENVIRONMENT$"):
        engine()._check_environment(info)
