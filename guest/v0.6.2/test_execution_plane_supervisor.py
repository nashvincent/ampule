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
        loader = importlib.machinery.SourceFileLoader("ampule_guest_supervisor", str(source))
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

    def test_raw_process_cannot_escape_workspace(self):
        with self.assertRaisesRegex(ValueError, "cwd must be inside"):
            self.supervisor.build_command(
                {"harness": "raw-process", "input": {"argv": ["true"], "cwd": "/etc"}}
            )


if __name__ == "__main__":
    unittest.main()
