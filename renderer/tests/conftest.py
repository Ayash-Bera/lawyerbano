import copy
import json
from pathlib import Path

import pytest


@pytest.fixture
def snapshot():
    return copy.deepcopy(json.loads(
        (Path(__file__).parent / "fixtures/invoice.json").read_text(encoding="utf-8")
    ))
