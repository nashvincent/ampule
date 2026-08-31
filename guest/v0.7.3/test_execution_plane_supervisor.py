import importlib.machinery
import importlib.util
import json
import os
import pathlib
import tempfile
import unittest


class SupervisorTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temporary = tempfile.TemporaryDirectory()
        os.environ["AMPULE_WORKSPACE"] = cls.temporary.name
        source = pathlib.Path(__file__).with_name("execution-plane-supervisor")
        loader = importlib.machinery.SourceFileLoader("ampule_guest_supervisor_v073", str(source))
        spec = importlib.util.spec_from_loader(loader.name, loader)
        cls.supervisor = importlib.util.module_from_spec(spec)
        loader.exec_module(cls.supervisor)

    @classmethod
    def tearDownClass(cls):
        cls.temporary.cleanup()

    def test_pi_uses_durable_session_identity_and_config(self):
        models = {
            "providers": {
                "ampule-local": {
                    "baseUrl": "http://172.16.0.1:18081/v1",
                    "api": "openai-completions",
                    "apiKey": "local-test-only",
                    "models": [{"id": "ampule-test"}],
                }
            }
        }
        argv, cwd, environment, native = self.supervisor.build_command(
            {
                "harness": "pi",
                "session_id": "ses_test_123",
                "input": {"message": "remember this", "provider": "ampule-local", "model": "ampule-test"},
                "pi_models": models,
            }
        )
        self.assertTrue(native)
        self.assertEqual(cwd, os.path.realpath(self.temporary.name))
        self.assertIn("--session-id", argv)
        self.assertEqual(argv[argv.index("--session-id") + 1], "ses_test_123")
        self.assertEqual(environment["PI_CODING_AGENT_DIR"], self.supervisor.PI_CONFIG)
        with open(pathlib.Path(self.supervisor.PI_CONFIG) / "models.json", encoding="utf-8") as configured:
            self.assertEqual(json.load(configured), models)

    def test_claude_first_request_uses_stable_session_and_native_jsonl(self):
        request = {
            "harness": "claude-code",
            "session_id": "ses_claude_first",
            "input": {"message": "remember this"},
            "claude_config": {
                "base_url": "http://172.16.0.1:18082",
                "api_key": "local-test-only",
                "default_model": "ampule-claude-test",
            },
        }
        argv, cwd, environment, native = self.supervisor.build_command(request)

        expected = self.supervisor.claude_session_uuid("ses_claude_first")
        self.assertTrue(native)
        self.assertEqual(cwd, os.path.realpath(self.temporary.name))
        self.assertEqual(argv[0], "/usr/local/bin/claude")
        self.assertEqual(argv[argv.index("--session-id") + 1], expected)
        self.assertNotIn("--resume", argv)
        self.assertEqual(argv[argv.index("--output-format") + 1], "stream-json")
        self.assertEqual(argv[argv.index("--permission-mode") + 1], "bypassPermissions")
        self.assertEqual(argv[argv.index("--model") + 1], "ampule-claude-test")
        self.assertEqual(argv[-2], "--")
        self.assertEqual(argv[-1], "remember this")
        self.assertEqual(environment["HOME"], os.path.realpath(self.temporary.name))
        self.assertEqual(environment["CLAUDE_CONFIG_DIR"], self.supervisor.CLAUDE_CONFIG)
        self.assertEqual(environment["ANTHROPIC_BASE_URL"], "http://172.16.0.1:18082")
        self.assertEqual(environment["ANTHROPIC_API_KEY"], "local-test-only")
        self.assertEqual(environment["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"], "1")

    def test_claude_later_request_resumes_and_public_model_overrides_default(self):
        session_id = "ses_claude_resume"
        session_uuid = self.supervisor.claude_session_uuid(session_id)
        session_file = pathlib.Path(self.supervisor.CLAUDE_CONFIG) / "projects" / "-workspace" / f"{session_uuid}.jsonl"
        session_file.parent.mkdir(parents=True, exist_ok=True)
        session_file.write_text('{"type":"user"}\n', encoding="utf-8")

        argv, _cwd, _environment, _native = self.supervisor.build_command(
            {
                "harness": "claude-code",
                "session_id": session_id,
                "input": {"message": "what did I say?", "model": "request-model"},
                "claude_config": {
                    "base_url": "http://172.16.0.1:18082",
                    "api_key": "local-test-only",
                    "default_model": "server-default",
                },
            }
        )

        self.assertEqual(argv[argv.index("--resume") + 1], session_uuid)
        self.assertNotIn("--session-id", argv)
        self.assertEqual(argv[argv.index("--model") + 1], "request-model")
        self.assertEqual(argv[-2:], ["--", "what did I say?"])

    def test_claude_leading_dash_message_is_literal_prompt(self):
        argv, _cwd, _environment, _native = self.supervisor.build_command(
            {
                "harness": "claude-code",
                "session_id": "ses_claude_option_like_prompt",
                "input": {"message": "--version"},
                "claude_config": {
                    "base_url": "http://172.16.0.1:18082",
                    "api_key": "local-test-only",
                    "default_model": "ampule-claude-test",
                },
            }
        )

        self.assertEqual(argv[-2:], ["--", "--version"])

    def test_claude_session_uuid_is_deterministic_and_separated(self):
        first = self.supervisor.claude_session_uuid("ses_a")
        self.assertEqual(first, self.supervisor.claude_session_uuid("ses_a"))
        self.assertNotEqual(first, self.supervisor.claude_session_uuid("ses_b"))
        self.assertEqual(len(first), 36)

    def test_claude_rejects_missing_provider_configuration(self):
        with self.assertRaisesRegex(ValueError, "configuration must be an object"):
            self.supervisor.build_command(
                {"harness": "claude-code", "session_id": "ses_test", "input": {"message": "hello"}}
            )

    def test_raw_process_cannot_escape_workspace(self):
        with self.assertRaisesRegex(ValueError, "cwd must be inside"):
            self.supervisor.build_command(
                {"harness": "raw-process", "input": {"argv": ["true"], "cwd": "/etc"}}
            )

    def test_supervisor_service_runs_as_non_root(self):
        service = pathlib.Path(__file__).with_name("execution-plane-supervisor.service").read_text(encoding="utf-8")
        self.assertIn("User=ampule", service)
        self.assertIn("Group=ampule", service)
        self.assertIn("NoNewPrivileges=true", service)

    def test_native_event_limits_fit_the_node_api_contract(self):
        self.assertEqual(self.supervisor.MAX_EVENT_BYTES, 1_000_000)
        self.assertLess(self.supervisor.MAX_HARNESS_PAYLOAD_BYTES, self.supervisor.MAX_EVENT_BYTES)


if __name__ == "__main__":
    unittest.main()
