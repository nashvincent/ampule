#!/usr/bin/env python3
"""Strict, deterministic Anthropic Messages mock for Ampule's Claude Code lab."""

from __future__ import annotations

import json
import os
import re
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import urlparse


LISTEN_HOST = os.environ.get("AMPULE_MOCK_HOST", "127.0.0.1")
LISTEN_PORT = int(os.environ.get("AMPULE_MOCK_PORT", "19082"))
EXPECTED_AUTH_CREDENTIAL = os.environ.get("AMPULE_EXPECTED_AUTH_CREDENTIAL", "")
MODEL = "ampule-claude-mock"
TOKEN_PATTERN = re.compile(r"AMPULE_CLAUDE_[A-Za-z0-9_.:-]+")


def expected_auth() -> str:
    if not EXPECTED_AUTH_CREDENTIAL:
        return ""
    credential_path = os.path.join(
        os.environ["CREDENTIALS_DIRECTORY"], EXPECTED_AUTH_CREDENTIAL
    )
    with open(credential_path, encoding="utf-8") as credential:
        return credential.read().rstrip("\r\n")


def content_text(content: Any) -> str:
    if isinstance(content, str):
        return content
    if not isinstance(content, list):
        return ""
    return "\n".join(
        block.get("text", "")
        for block in content
        if isinstance(block, dict)
        and block.get("type") == "text"
        and isinstance(block.get("text"), str)
    )


def response_for(payload: dict[str, Any]) -> tuple[str | None, str | None]:
    messages = payload.get("messages")
    if not isinstance(messages, list):
        return None, "messages must be an array"

    users = [message for message in messages if isinstance(message, dict) and message.get("role") == "user"]
    assistants = [
        message
        for message in messages
        if isinstance(message, dict) and message.get("role") == "assistant"
    ]
    user_texts = [content_text(message.get("content")) for message in users]
    assistant_texts = [content_text(message.get("content")) for message in assistants]

    if len(users) == 1 and not assistants:
        token_match = TOKEN_PATTERN.search(user_texts[0])
        if token_match:
            return f"CLAUDE_FIRST_ACK:{token_match.group(0)}", None

    if len(users) == 2 and "AMPULE_CLAUDE_RESUME" in user_texts[-1]:
        token_match = TOKEN_PATTERN.search(user_texts[0])
        if token_match:
            expected = f"CLAUDE_FIRST_ACK:{token_match.group(0)}"
            if any(expected in text for text in assistant_texts):
                return f"CLAUDE_RESUME_ACK:{token_match.group(0)}:users=2", None
            return None, "resume history is missing the exact prior assistant acknowledgement"

    return None, "request did not match the Ampule Claude Code resume scenario"


class Handler(BaseHTTPRequestHandler):
    server_version = "ampule-anthropic-mock/1"

    def log_message(self, _format: str, *_args: object) -> None:
        return

    def send_json(self, status: HTTPStatus, body: dict[str, Any]) -> None:
        encoded = json.dumps(body, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def do_GET(self) -> None:
        path = urlparse(self.path).path
        if path == "/healthz":
            self.send_json(HTTPStatus.OK, {"status": "ok", "model": MODEL})
            return
        self.send_json(
            HTTPStatus.NOT_FOUND,
            {"type": "error", "error": {"type": "not_found_error", "message": "not found"}},
        )

    def do_POST(self) -> None:
        if urlparse(self.path).path != "/v1/messages":
            self.send_json(
                HTTPStatus.NOT_FOUND,
                {"type": "error", "error": {"type": "not_found_error", "message": "not found"}},
            )
            return

        configured_auth = expected_auth()
        if configured_auth and (
            self.headers.get("x-api-key") != configured_auth
            or self.headers.get("Authorization") is not None
            or self.headers.get("Proxy-Authorization") is not None
        ):
            self.send_json(
                HTTPStatus.UNAUTHORIZED,
                {
                    "type": "error",
                    "error": {
                        "type": "authentication_error",
                        "message": "relay-owned authentication is required",
                    },
                },
            )
            return

        try:
            length = int(self.headers.get("Content-Length", "0"))
            payload = json.loads(self.rfile.read(length))
            if not isinstance(payload, dict):
                raise ValueError("request body must be an object")
        except (ValueError, json.JSONDecodeError) as exc:
            self.send_json(
                HTTPStatus.BAD_REQUEST,
                {"type": "error", "error": {"type": "invalid_request_error", "message": str(exc)}},
            )
            return

        text, mismatch = response_for(payload)
        if text is None:
            self.send_json(
                HTTPStatus.CONFLICT,
                {
                    "type": "error",
                    "error": {"type": "ampule_mock_scenario_mismatch", "message": mismatch},
                },
            )
            return

        if payload.get("stream") is True:
            self.send_stream(text)
            return
        self.send_json(HTTPStatus.OK, self.message(text))

    @staticmethod
    def message(text: str) -> dict[str, Any]:
        return {
            "id": f"msg_ampule_{time.time_ns()}",
            "type": "message",
            "role": "assistant",
            "model": MODEL,
            "content": [{"type": "text", "text": text}],
            "stop_reason": "end_turn",
            "stop_sequence": None,
            "usage": {"input_tokens": 1, "output_tokens": 1},
        }

    @classmethod
    def stream_events(cls, text: str) -> list[tuple[str, dict[str, Any]]]:
        message = cls.message("")
        # Anthropic starts the message before announcing any content blocks.
        # The block itself is introduced by the following content_block_start.
        message["content"] = []
        message["stop_reason"] = None
        message["usage"]["output_tokens"] = 0
        return [
            ("message_start", {"type": "message_start", "message": message}),
            (
                "content_block_start",
                {
                    "type": "content_block_start",
                    "index": 0,
                    "content_block": {"type": "text", "text": ""},
                },
            ),
            (
                "content_block_delta",
                {
                    "type": "content_block_delta",
                    "index": 0,
                    "delta": {"type": "text_delta", "text": text},
                },
            ),
            ("content_block_stop", {"type": "content_block_stop", "index": 0}),
            (
                "message_delta",
                {
                    "type": "message_delta",
                    "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                    "usage": {"output_tokens": 1},
                },
            ),
            ("message_stop", {"type": "message_stop"}),
        ]

    def send_stream(self, text: str) -> None:
        events = self.stream_events(text)
        encoded = "".join(
            f"event: {event}\ndata: {json.dumps(data, separators=(',', ':'))}\n\n"
            for event, data in events
        ).encode()
        self.send_response(HTTPStatus.OK)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(encoded)
        self.wfile.flush()
        self.close_connection = True


if __name__ == "__main__":
    ThreadingHTTPServer((LISTEN_HOST, LISTEN_PORT), Handler).serve_forever()
