#!/usr/bin/env python3
"""Unittest discovery wrapper so CI's scripts/**/test_*.py runner executes scripts/test/ai_review_test.py (#52660)."""

from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ai_review_test import (  # noqa: E402, F401
    CheckRunAndAnnotationTests,
    DiffParsingAndAnchoringTests,
    EndToEndDriverFlowTests,
    GitHubAppJwtAndSecurityTests,
    JsonExtractionAndNormalizationTests,
    ThreadDedupAndResolveTests,
)

if __name__ == "__main__":
    unittest.main()
