"""Run a command with disposable, loopback-only MongoDB and MinIO services."""
import os
import secrets
import subprocess
import sys
import time
import urllib.request
from contextlib import ExitStack


def docker(*args, **kwargs):
    return subprocess.check_output(["docker", *args], text=True, **kwargs).strip()


def start(stack, label, image, port, env, command):
    args = ["run", "-d", "--name", label, "-p", f"127.0.0.1::{port}"]
    for key in env:
        args.extend(["-e", key])
    ident = docker(*args, image, *command, env={**os.environ, **env})
    stack.callback(subprocess.run, ["docker", "rm", "-fv", ident], stdout=subprocess.DEVNULL)
    return docker("port", ident, str(port)).splitlines()[0]


def run(command):
    tag = "comm-tcp-test-" + secrets.token_hex(5)
    password = secrets.token_hex(16)
    mongo_user = {"MONGO_INITDB_ROOT_USERNAME": "tester", "MONGO_INITDB_ROOT_PASSWORD": password}
    minio_user = {"MINIO_ROOT_USER": "tester", "MINIO_ROOT_PASSWORD": password}
    with ExitStack() as stack:
        mongo = start(stack, tag+"-mongo", os.getenv("TEST_MONGO_IMAGE", "mongo:latest"), 27017, mongo_user, [])
        minio = start(stack, tag+"-minio", os.getenv("TEST_MINIO_IMAGE", "minio/minio"), 9000, minio_user, ["server", "/data"])
        # During initialization Mongo briefly listens on a private loopback socket.
        # Check that the final mongod is PID 1 before making the test URI available.
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            result = subprocess.run(["docker", "exec", tag+"-mongo", "sh", "-ec",
                'test "$(cat /proc/1/comm)" = mongod && mongosh --quiet -u tester -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --eval "quit(db.adminCommand({ping:1}).ok ? 0 : 1)"'],
                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            if result.returncode == 0:
                try:
                    with urllib.request.urlopen("http://"+minio+"/minio/health/ready",timeout=2):
                        break
                except OSError:
                    pass
            time.sleep(0.5)
        else:
            raise RuntimeError("test storage did not become ready")
        env = dict(os.environ, COMM_TCP_TEST_STORAGE="1", MONGO_DATABASE="comm_tcp_test",
            MONGO_URI=f"mongodb://tester:{password}@{mongo}/?authSource=admin",
            MINIO_ENDPOINT=minio, MINIO_BUCKET="comm-tcp-test", MINIO_SECURE="false",
            MINIO_ACCESS_KEY="tester", MINIO_SECRET_KEY=password)
        return subprocess.run(command, env=env).returncode


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("usage: python3 scripts/with-test-storage.py COMMAND [ARGS...]")
    sys.exit(run(sys.argv[1:]))
