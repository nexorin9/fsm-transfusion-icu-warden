#!/usr/bin/env python3
"""Print the canonical benchmark seed.

The M4 benchmark uses a single fixed seed (`20260708`, matching the
round-#43 run date) so the injector, baseline simulator, and FSM CLI
all agree on a deterministic input stream. This script exists so
downstream tools (cross-stack fixture tests, regression checkers)
can import the seed instead of hard-coding the literal.

Usage::

    $ python3 deterministic_seed.py
    20260708

    $ python3 -c "import deterministic_seed; print(deterministic_seed.SEED)"
    20260708
"""
from __future__ import annotations

SEED = 20260708


def main() -> int:
    print(SEED)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
