#!/usr/bin/env python3
"""Protocol-shape tests for Ampule's deterministic Anthropic mock."""

from __future__ import annotations

import importlib.util
import json
import unittest
from pathlib import Path


MODULE_PATH = Path(__file__).with_name("anthropic-mock.py")
SPEC = importlib.util.spec_from_file_location("ampule_anthropic_mock", MODULE_PATH)
if SPEC is None or SPEC.loader is None:  # pragma: no cover - import machinery failure
    raise RuntimeError(f"could not load {MODULE_PATH}")
MOCK = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOCK)


class AnthropicStreamShapeTest(unittest.TestCase):
    def test_expected_auth_strips_only_newline(self) -> None:
        import tempfile

        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8") as credential:
            credential.write("upstream-secret\n")
            credential.flush()
            previous_name = MOCK.EXPECTED_AUTH_CREDENTIAL
            previous_directory = MOCK.os.environ.get("CREDENTIALS_DIRECTORY")
            try:
                MOCK.EXPECTED_AUTH_CREDENTIAL = Path(credential.name).name
                MOCK.os.environ["CREDENTIALS_DIRECTORY"] = str(Path(credential.name).parent)
                self.assertEqual(MOCK.expected_auth(), "upstream-secret")
            finally:
                MOCK.EXPECTED_AUTH_CREDENTIAL = previous_name
                if previous_directory is None:
                    MOCK.os.environ.pop("CREDENTIALS_DIRECTORY", None)
                else:
                    MOCK.os.environ["CREDENTIALS_DIRECTORY"] = previous_directory

    def test_stream_event_sequence_and_payloads(self) -> None:
        response_text = "CLAUDE_FIRST_ACK:AMPULE_CLAUDE_TEST"
        events = MOCK.Handler.stream_events(response_text)

        self.assertEqual(
            [name for name, _ in events],
            [
                "message_start",
                "content_block_start",
                "content_block_delta",
                "content_block_stop",
                "message_delta",
                "message_stop",
            ],
        )

        message_start = events[0][1]
        self.assertEqual(message_start["type"], "message_start")
        self.assertEqual(message_start["message"]["content"], [])
        self.assertIsNone(message_start["message"]["stop_reason"])
        self.assertEqual(message_start["message"]["usage"]["output_tokens"], 0)

        block_start = events[1][1]
        self.assertEqual(
            block_start["content_block"],
            {"type": "text", "text": ""},
        )

        delta = events[2][1]
        self.assertEqual(
            delta["delta"],
            {"type": "text_delta", "text": response_text},
        )

        self.assertEqual(events[3][1], {"type": "content_block_stop", "index": 0})
        self.assertEqual(events[4][1]["delta"]["stop_reason"], "end_turn")
        self.assertEqual(events[5][1], {"type": "message_stop"})

    def test_stream_events_are_json_serializable(self) -> None:
        for name, payload in MOCK.Handler.stream_events("hello"):
            encoded = json.dumps(payload, separators=(",", ":"))
            self.assertEqual(json.loads(encoded)["type"], name)


if __name__ == "__main__":
    unittest.main()
