import json
import re
from datetime import date, datetime
from importlib.resources import files
from zoneinfo import ZoneInfo

from jsonschema import Draft202012Validator, validators

MAX_INPUT = 256 * 1024
MAX_PDF = 10 * 1024 * 1024
MAX_PAGES = 20
MAX_PAISE = 9_000_000_000_000_000


class RenderError(Exception):
    pass


def _integer(checker, value):
    return type(value) is int


_validator_type = validators.extend(
    Draft202012Validator,
    type_checker=Draft202012Validator.TYPE_CHECKER.redefine("integer", _integer),
)
_schema = json.loads(files(__package__).joinpath("schema.json").read_text())
_validator = _validator_type(_schema)
_certificate_schema = json.loads(files(__package__).joinpath("certificate-schema.json").read_text())
_certificate_validator = _validator_type(_certificate_schema)
with files("tzdata.zoneinfo.Asia").joinpath("Kolkata").open("rb") as _tz:
    _kolkata = ZoneInfo.from_file(_tz, key="Asia/Kolkata")

_timestamp = re.compile(
    r"[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}"
    r"(?:\.[0-9]+)?(?:[Zz]|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])\Z"
)


def parse_time(value):
    if not _timestamp.fullmatch(value):
        raise RenderError("E_SCHEMA")
    try:
        return datetime.fromisoformat(value.upper()).astimezone(_kolkata)
    except (ValueError, OverflowError):
        raise RenderError("E_SCHEMA") from None


def _unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise RenderError("E_JSON")
        result[key] = value
    return result


def _constant(value):
    raise RenderError("E_JSON")


def decode(raw):
    if len(raw) > MAX_INPUT:
        raise RenderError("E_INPUT_SIZE")
    try:
        data = json.loads(
            raw.decode("utf-8"), object_pairs_hook=_unique_object,
            parse_constant=_constant,
        )
        certificate = isinstance(data, dict) and data.get("kind") == "certificate"
        validator = _certificate_validator if certificate else _validator
        if next(validator.iter_errors(data), None) is not None:
            raise RenderError("E_SCHEMA")
        issued = parse_time(data["issued_at"])
        if certificate:
            try:
                completed = date.fromisoformat(data["completion_date"])
            except ValueError:
                raise RenderError("E_SCHEMA") from None
            if completed > issued.date():
                raise RenderError("E_SCHEMA")
        elif data["original_document"] is not None:
            parse_time(data["original_document"]["issued_at"])
        return data
    except (UnicodeError, ValueError, RecursionError):
        raise RenderError("E_JSON") from None


def money(value):
    rupees, paise = divmod(value, 100)
    digits = str(rupees)
    tail = digits[-3:]
    head = digits[:-3]
    groups = []
    while head:
        groups.append(head[-2:])
        head = head[:-2]
    grouped = ",".join([*reversed(groups), tail])
    return f"INR {grouped}.{paise:02d}"


def display_time(value):
    local = parse_time(value)
    clock = local.replace(tzinfo=None).isoformat(sep=" ", timespec="seconds")
    offset = local.strftime("%z")
    offset = offset[0] + ":".join(offset[index:index + 2] for index in range(1, len(offset), 2))
    return f"{clock} {offset} (Asia/Kolkata)"
