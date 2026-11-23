import io
import re

from pypdf import PdfReader

from .protocol import RenderError, display_time, money

_LAYOUT_SPACE = " \t\r\n\f"


def _tax_text(taxes):
    for tax in taxes:
        yield tax["label"]
        yield tax["rate_display"]
        yield money(tax["amount_paise"])


def expected_text(snapshot):
    if snapshot["kind"] == "certificate":
        yield "Certificate"
        for label, key in (("Serial", "serial"), ("Name", "name"), ("Course", "course"),
                           ("Batch", "batch"), ("Completion date", "completion_date"),
                           ("Attendance basis", "attendance_basis"), ("Operator", "operator"),
                           ("Signatory", "signatory")):
            yield label
            yield snapshot[key]
        yield "Issued at"
        yield display_time(snapshot["issued_at"])
        return
    yield "Invoice" if snapshot["kind"] == "invoice" else "Credit note"
    yield snapshot["number"]
    for label, key in (("Document ID", "document_id"), ("Financial period", "financial_period")):
        yield label
        yield snapshot[key]
    yield "Issued at"
    yield display_time(snapshot["issued_at"])
    if original := snapshot["original_document"]:
        yield "Original invoice"
        yield original["number"]
        yield original["document_id"]
        yield display_time(original["issued_at"])
    for label, party in (("Seller", snapshot["seller"]), ("Buyer", snapshot["buyer"])):
        yield label
        yield party["name"]
        yield from party["address_lines"]
        if party["tax_identifier"]:
            yield "Tax identifier"
            yield party["tax_identifier"]
    yield "Line items"
    for index, line in enumerate(snapshot["lines"], 1):
        yield f"Item {index}"
        yield line["description"]
        yield "Quantity"
        yield line["quantity_display"]
        yield "Unit price"
        yield money(line["unit_price_paise"])
        yield "Net amount"
        yield money(line["net_paise"])
        if line["tax_lines"]:
            yield "Line taxes"
        yield from _tax_text(line["tax_lines"])
        yield "Line total"
        yield money(line["total_paise"])
    yield "Document totals"
    yield "Subtotal"
    yield money(snapshot["subtotal_paise"])
    if snapshot["tax_lines"]:
        yield "Document taxes"
    yield from _tax_text(snapshot["tax_lines"])
    yield "Total (INR)"
    yield money(snapshot["total_paise"])
    if snapshot["notes"]:
        yield "Notes"
    yield from snapshot["notes"]


def _layout_pattern(value):
    parts = []
    for token in re.split(r"([ \t\r\n\f]+)", value):
        if token:
            if token[0] in _LAYOUT_SPACE:
                parts.append(r"[ \t\r\n\f]+")
            else:
                parts.append(r"[\r\n\f]*".join(re.escape(char) for char in token))
    return "".join(parts)


def check_fidelity(data, snapshot):
    reader = PdfReader(io.BytesIO(data), strict=True)
    pages = []
    for index, page in enumerate(reader.pages, 1):
        extracted = page.extract_text().rstrip("\r\n")
        footer = f"Page {index} of {len(reader.pages)}"
        pages.append(extracted.removesuffix(footer))
    text = "\n".join(pages)
    separator = r"[ \t\r\n\f]*"
    pattern = separator + separator.join(
        _layout_pattern(value) for value in expected_text(snapshot) if value
    ) + separator
    if re.fullmatch(pattern, text) is None:
        raise RenderError("E_TEXT_FIDELITY")
