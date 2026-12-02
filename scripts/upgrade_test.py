"""Exercise offline migration ordering, read-only mounts, rollback and privacy."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]


class UpgradeTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.work = Path(tmp.name)
        self.new, self.old, self.bin = (self.work / name for name in ("new", "old", "bin"))
        for path in (self.new, self.old, self.bin):
            path.mkdir()
        self.log = self.work / "actions"
        self.env = dict(os.environ, PATH=f"{self.bin}:{os.environ['PATH']}", ACTIONS=str(self.log))
        self.stub("uname", 'case "$1" in -s) echo Linux;; -m) echo x86_64;; esac')
        self.stub("sha256sum", '[ "${FAIL_SUM:-}" != yes ]')
        self.stub("curl", '[ "${FAIL_TLS:-}" != yes ]')
        self.stub("docker", '''printf '%s %s\\n' "${PWD##*/}" "$*" >> "$ACTIONS"
case "$*" in
    "compose config --quiet") [ "${FAIL_CONFIG:-}" != yes ];;
    "compose config --images") printf '%s\\n' backend frontend mongo;;
    "image inspect "*) echo linux/amd64;;
    "compose ps --status running -q chat") [ "${NEW_LIVE:-}" != yes ] || echo current;;
    "compose ps -aq chat") echo legacy;;
    *com.docker.compose.project*) echo "${TEST_PROJECT:-lan-chat}";;
    *Mounts*) echo "${TEST_VOLUME:-lan-chat_chat-data}";;
    *State.Running*) echo true;;
    'inspect --format {{.Image}} legacy') echo sha256:previous;;
    'cp '*) [ "${FAIL_BACKUP:-}" != yes ] || exit 6; mkdir -p "$3/audio"; echo before > "$3/chat.db";;
    *'chat migrate /legacy') [ "${FAIL_MIGRATE:-}" != yes ];;
esac''')
        for name in ("verify-release.sh", "upgrade.sh"):
            shutil.copy(ROOT / "deploy/ubuntu-amd64" / name, self.new)
        for name in ("images.tar", "SHA256SUMS", ".env", "compose.yaml"):
            (self.new / name).write_text("package fixture")
        (self.old / "compose.yaml").write_text("original")
        (self.old / "certs").mkdir()
        for name in ("ca.crt", "ca.key", "server.crt", "server.key"):
            (self.old / "certs" / name).write_text("original-" + name)

    def stub(self, name, body):
        path = self.bin / name
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o755)

    def run_upgrade(self, **settings):
        return subprocess.run(["sh", self.new / "upgrade.sh", self.old],
                              env=dict(self.env, **settings), capture_output=True, text=True)

    def test_migrates_from_actual_volume_before_cutover(self):
        result = self.run_upgrade(TEST_VOLUME="lan-chat_restore_20261110")
        self.assertEqual(result.returncode, 0, result.stderr)
        actions = self.log.read_text()
        steps = ["old compose stop chat", "old cp legacy:/data", "new compose up -d",
                 "-v lan-chat_restore_20261110:/legacy:ro chat migrate /legacy",
                 "new compose up --wait"]
        self.assertEqual(sorted(actions.index(s) for s in steps), [actions.index(s) for s in steps])
        self.assertEqual((self.old / "compose.yaml").read_text(), "original")
        self.assertEqual((self.new / "certs/server.key").read_text(), "original-server.key")
        self.assertTrue(list(self.old.glob("backups/*/data/chat.db")))
        self.assertNotIn("rm ", actions.replace("run --rm ", "run "))

    def test_invalid_config_checksum_legacy_volume_or_project_prevents_stop(self):
        for setting in ({"FAIL_SUM": "yes"}, {"FAIL_CONFIG": "yes"}, {"TEST_PROJECT": "unrelated"},
                        {"TEST_VOLUME": "bind:/data"}, {"NEW_LIVE": "yes"}):
            with self.subTest(setting=setting):
                self.log.unlink(missing_ok=True)
                self.assertNotEqual(self.run_upgrade(**setting).returncode, 0)
                self.assertNotIn("compose stop", self.log.read_text() if self.log.exists() else "")

    def test_backup_failure_restores_old(self):
        self.assertNotEqual(self.run_upgrade(FAIL_BACKUP="yes").returncode, 0)
        actions = self.log.read_text()
        self.assertIn("old compose start chat", actions)
        self.assertNotIn("chat migrate /legacy", actions)

    def test_migration_failure_keeps_immutable_source_and_stops_cutover(self):
        self.assertNotEqual(self.run_upgrade(FAIL_MIGRATE="yes").returncode, 0)
        actions = self.log.read_text()
        self.assertNotIn("new compose up --wait", actions)
        self.assertNotIn("old compose start chat", actions)
        self.assertTrue(list(self.old.glob("backups/*/data/chat.db")))

    def test_https_failure_stops_new_frontend_and_backend(self):
        self.assertNotEqual(self.run_upgrade(FAIL_TLS="yes").returncode, 0)
        self.assertIn("new compose stop frontend chat", self.log.read_text())

    def test_unrelated_certificates_never_replaced(self):
        (self.new / "certs").mkdir()
        (self.new / "certs/server.key").write_text("other")
        self.assertNotEqual(self.run_upgrade().returncode, 0)
        self.assertEqual((self.new / "certs/server.key").read_text(), "other")
        self.assertNotIn("old compose stop", self.log.read_text())


class PackageTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location("release", ROOT / "scripts/package-ubuntu-amd64.py")
        cls.release = importlib.util.module_from_spec(spec)
        previous = sys.dont_write_bytecode
        try:
            sys.dont_write_bytecode = True
            spec.loader.exec_module(cls.release)
        finally:
            sys.dont_write_bytecode = previous

    def test_source_filter_excludes_runtime_and_secrets(self):
        for path in ("frontend/node_modules/pkg/index.js", "frontend/.env.local", ".env", "scripts/tmp.key",
                     "deploy/certs/server.crt", "frontend/dist/index.html", "scripts/__pycache__/x.pyc"):
            self.assertIsNone(self.release.source_filter(tarfile.TarInfo("lan-chat/" + path)))
        for path in ("frontend/src/App.vue", ".env.example"):
            self.assertIsNotNone(self.release.source_filter(tarfile.TarInfo("lan-chat/" + path)))

    def test_compose_derives_all_services_and_preserves_secret_variables(self):
        config = self.release.release_compose()
        self.assertEqual(set(config["services"]), {"frontend", "mongo", "chat"})
        for name, service in config["services"].items():
            self.assertEqual(service["image"], self.release.IMAGES[name])
            self.assertEqual(service["platform"], "linux/amd64")
            self.assertNotIn("build", service)
        self.assertIn("${MINIO_SECRET_KEY", json.dumps(config["services"]["chat"]["environment"]))


if __name__ == "__main__":
    unittest.main()
