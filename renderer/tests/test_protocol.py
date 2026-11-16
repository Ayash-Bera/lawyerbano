import copy
import importlib
import json

import pytest


def protocol():
    try:
        return importlib.import_module("lawyerbano_renderer.protocol")
    except ModuleNotFoundError:
        pytest.fail("Schema1 decoder is not implemented")


def encoded(value):
    return json.dumps(value, ensure_ascii=True).encode()


def test_accepts_invoice_and_keeps_supplied_values(snapshot):
    snapshot["total_paise"] = 7
    snapshot["lines"][0]["quantity_display"] = "not a number"
    assert protocol().decode(encoded(snapshot)) == snapshot


def test_accepts_linked_credit_note(snapshot):
    snapshot["kind"] = "credit_note"
    snapshot["original_document"] = {
        "document_id": "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
        "number": "TEST-INV-PRIOR",
        "issued_at": "2026-03-31T23:59:59+05:30",
    }
    assert protocol().decode(encoded(snapshot)) == snapshot


@pytest.mark.parametrize("original", [False, True])
def test_uuid_must_not_accept_trailing_newline(snapshot, original):
    target = snapshot
    if original:
        snapshot["kind"] = "credit_note"
        snapshot["original_document"] = {
            key: snapshot[key] for key in ("document_id", "number", "issued_at")
        }
        target = snapshot["original_document"]
    target["document_id"] += "\n"
    with pytest.raises(protocol().RenderError, match="^E_SCHEMA$"):
        protocol().decode(encoded(snapshot))


@pytest.mark.parametrize("amount", [0, 1, 9000000000000000])
def test_accepts_exact_integer_paise(snapshot, amount):
    snapshot["total_paise"] = amount
    assert protocol().decode(encoded(snapshot))["total_paise"] == amount


@pytest.mark.parametrize("path,value", [
    (("total_paise",), True), (("total_paise",), 1.0),
    (("total_paise",), -1), (("total_paise",), 9000000000000001),
    (("total_paise",), "1"), (("schema_version",), True),
    (("schema_version",), 1.0), (("template_version",), 2),
    (("currency",), "USD"), (("locale",), "hi-IN"),
    (("template_id",), "file:///etc/passwd"),
    (("document_id",), "00000000-0000-0000-0000-000000000000"),
    (("document_id",), "AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE"),
    (("document_id",), "11111111222243338444555555555555"),
    (("issued_at",), "2026-04-01"), (("issued_at",), "2026-04-01T00:00:00"),
    (("issued_at",), "2026-02-30T00:00:00Z"),
    (("number",), ""), (("number",), "x" * 81),
    (("financial_period",), "x" * 41), (("notes",), ["x"] * 11),
    (("notes",), ["x" * 1001]), (("notes",), ["private\x00text"]),
    (("buyer", "name"), "x" * 201),
    (("buyer", "name"), "\ud800"),
    (("buyer", "address_lines"), ["x"] * 9),
    (("buyer", "address_lines"), ["x" * 301]),
    (("buyer", "tax_identifier"), "x" * 81),
    (("buyer", "unknown"), "secret"), (("unknown",), "secret"),
    (("lines",), []), (("original_document",), {}),
])
def test_rejects_invalid_fields(snapshot, path, value):
    target = snapshot
    for key in path[:-1]:
        target = target[key]
    target[path[-1]] = value
    with pytest.raises(protocol().RenderError, match="^E_SCHEMA$"):
        protocol().decode(encoded(snapshot))


def test_rejects_missing_fields_and_credit_reference(snapshot):
    for key in snapshot:
        bad = copy.deepcopy(snapshot)
        del bad[key]
        with pytest.raises(protocol().RenderError, match="^E_SCHEMA$"):
            protocol().decode(encoded(bad))
    snapshot["kind"] = "credit_note"
    with pytest.raises(protocol().RenderError, match="^E_SCHEMA$"):
        protocol().decode(encoded(snapshot))


def test_line_and_tax_bounds(snapshot):
    snapshot["lines"] *= 101
    with pytest.raises(protocol().RenderError):
        protocol().decode(encoded(snapshot))
    snapshot["lines"] = snapshot["lines"][:1]
    for owner in [snapshot, snapshot["lines"][0]]:
        owner["tax_lines"] *= 11
        with pytest.raises(protocol().RenderError):
            protocol().decode(encoded(snapshot))
        owner["tax_lines"] = owner["tax_lines"][:1]


def test_counts_unicode_codepoints_not_bytes(snapshot):
    snapshot["buyer"]["name"] = "क" * 200
    assert protocol().decode(encoded(snapshot))["buyer"]["name"] == "क" * 200


@pytest.mark.parametrize("raw", [b"", b"[]", b"{} {}", b"\xff", b"{\"x\":NaN}",
    b'{"schema_version":1,"schema_version":1}', b"[" * 2000 + b"]" * 2000])
def test_rejects_malformed_wire_input(raw):
    with pytest.raises(protocol().RenderError):
        protocol().decode(raw)


def test_wire_size_boundary(snapshot):
    raw = encoded(snapshot)
    assert protocol().decode(raw + b" " * (262144 - len(raw))) == snapshot
    with pytest.raises(protocol().RenderError, match="^E_INPUT_SIZE$"):
        protocol().decode(raw + b" " * (262145 - len(raw)))


@pytest.mark.parametrize("value,want", [(0, "INR 0.00"), (1, "INR 0.01"),
    (123456789, "INR 12,34,567.89"),
    (9000000000000000, "INR 9,00,00,00,00,00,000.00")])
def test_exact_money_display(value, want):
    assert protocol().money(value) == want


def test_timestamp_uses_pinned_kolkata(snapshot):
    assert protocol().display_time(snapshot["issued_at"]) == "2026-04-02 01:45:30 +05:30 (Asia/Kolkata)"


def test_historical_timezone_offset_keeps_seconds():
    assert protocol().display_time("1900-01-01T00:00:00Z") == "1900-01-01 05:21:10 +05:21:10 (Asia/Kolkata)"
