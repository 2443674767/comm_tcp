#!/usr/bin/env python3
"""Run file transfer acceptance through Vue/Vite, Go, and isolated MongoDB/MinIO.

Default: 8 MiB smoke test. Full boundary and slow-stream verification:
  python3 scripts/file_transfer_test.py --size-mib 4096 --download-delay 35
Only a small generated chunk is held in memory; no source fixture is created.
"""

import argparse
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request


ROOT = Path(__file__).resolve().parents[1]
MIB = 1024 * 1024


class Client:
    def __init__(self, base):
        self.base = base
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))

    def request(self, method, path, data=None, headers=None):
        headers = dict(headers or {})
        if isinstance(data, dict):
            data = json.dumps(data).encode()
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(self.base + path, data=data, headers=headers, method=method)
        try:
            return self.opener.open(req, timeout=150)
        except urllib.error.HTTPError as error:
            return error

    def json(self, method, path, data=None, expected=(200,), headers=None):
        with self.request(method, path, data, headers) as response:
            raw = response.read()
            assert response.status in expected, (method, path, response.status, raw[:300])
            return json.loads(raw)


def chunk_bytes(index, length):
    pattern = struct.pack("<Q", index) + b"lan-chat-file-test-bytes!"
    return (pattern * ((length + len(pattern) - 1) // len(pattern)))[:length]


def run_transfer(base, size, delay):
    owner, stranger, anonymous = (Client(base) for _ in range(3))
    owner.json("POST", "/api/login", {"nickname": "文件验收"})
    stranger.json("POST", "/api/login", {"nickname": "文件验收"})
    limits = owner.json("GET", "/api/files")
    chunk_size = limits["chunk_size"]
    assert limits["max_size"] == 4294967296
    assert limits["default_retention_days"] == 30
    assert chunk_size == 4 * MIB
    with owner.request("POST", "/api/files", {
        "client_id": "too-large", "name": "large.bin", "size": 4294967297,
        "mode": "private", "retention_days": 30,
    }) as response:
        assert response.status in (400, 413), response.status
    create = {
        "client_id": "large-transfer", "name": "4GB 校验文件.bin", "size": size,
        "mode": "private", "retention_days": 30,
    }
    info = owner.json("POST", "/api/files", create, expected=(200, 201))
    file_id = info["id"]
    assert owner.json("POST", "/api/files", create, expected=(200, 201))["id"] == file_id
    assert stranger.json("GET", "/api/files")["files"] == []
    assert owner.json("GET", "/api/messages") == []
    with stranger.request("GET", f"/api/files/{file_id}/upload") as response:
        assert response.status in (403, 404)

    digest = hashlib.sha256()
    started = time.monotonic()
    for offset in range(0, size, chunk_size):
        payload = chunk_bytes(offset // chunk_size, min(chunk_size, size - offset))
        digest.update(payload)
        headers = {"Content-Type": "application/octet-stream", "X-Chunk-SHA256": hashlib.sha256(payload).hexdigest()}
        path = f"/api/files/{file_id}/chunks?offset={offset}"
        confirmed = owner.json("PUT", path, payload, headers=headers)
        assert confirmed["offset"] == offset + len(payload)
        if offset == 0:
            # Discard the first successful acknowledgment, recover the server offset,
            # then repeat the already committed block: no duplicate appended bytes.
            assert owner.json("GET", f"/api/files/{file_id}/upload")["offset"] == len(payload)
            again = owner.json("PUT", path, payload, headers=headers, expected=(200, 409))
            assert again["offset"] == len(payload)
        if (offset + len(payload)) % (512 * MIB) == 0 or offset + len(payload) == size:
            print(f"upload {offset + len(payload):,}/{size:,} bytes", flush=True)
    completed = owner.json("POST", f"/api/files/{file_id}/complete", {})
    assert completed["file"]["status"] == "ready"
    assert not completed.get("message")
    assert owner.json("POST", f"/api/files/{file_id}/complete", {})["file"]["id"] == file_id
    assert owner.json("GET", "/api/messages") == []
    upload_seconds = time.monotonic() - started
    private = completed["file"]
    share_path = urllib.parse.urlsplit(private["share_url"]).path
    with anonymous.request("GET", share_path) as response:
        assert response.status == 200
    token = share_path.rstrip("/").rsplit("/", 1)[-1]
    shared = anonymous.json("GET", f"/api/shares/{token}")
    download_path = urllib.parse.urlsplit(shared["download_url"]).path
    with anonymous.request("HEAD", download_path) as response:
        assert response.status == 200
        assert int(response.headers["Content-Length"]) == size
        assert response.headers["Accept-Ranges"] == "bytes"
        assert "attachment" in response.headers["Content-Disposition"]
        etag = response.headers["ETag"]
    for start in {0, max(0, size - 17), min(max(0, size - 17), 2147483648 - 8)}:
        end = min(start + 16, size - 1)
        with anonymous.request("GET", download_path, headers={"Range": f"bytes={start}-{end}", "If-Range": etag}) as response:
            assert response.status == 206
            actual = response.read()
            expected = b"".join(chunk_bytes(i, min(chunk_size, size - i * chunk_size))
                                for i in range(start // chunk_size, end // chunk_size + 1))
            assert actual == expected[start % chunk_size:start % chunk_size + end - start + 1]

    received, count = hashlib.sha256(), 0
    started = time.monotonic()
    with anonymous.request("GET", download_path, headers={"Range": "bytes=0-", "If-Range": etag}) as response:
        assert response.status == 206
        while block := response.read(chunk_size):
            received.update(block)
            count += len(block)
            if delay:
                time.sleep(delay * len(block) / size)
            if count % (512 * MIB) == 0 or count == size:
                print(f"download {count:,}/{size:,} bytes", flush=True)
    assert count == size
    assert received.digest() == digest.digest(), "download content differs from uploaded bytes"
    download_seconds = time.monotonic() - started

    owner.json("POST", "/api/logout", {})
    owner.json("POST", "/api/login", {"nickname": "重新登录的文件管理者"})
    assert any(f["id"] == file_id for f in owner.json("GET", "/api/files")["files"])
    with stranger.request("DELETE", f"/api/files/{file_id}") as response:
        assert response.status in (403, 404)
    owner.json("DELETE", f"/api/files/{file_id}")
    with anonymous.request("GET", download_path) as response:
        assert response.status in (404, 410)

    public = owner.json("POST", "/api/files", {
        "client_id": "public-file", "name": "public.txt", "size": 5,
        "mode": "channel", "channel_id": "public", "retention_days": 1,
    }, expected=(200, 201))
    public_id = public["id"]
    owner.json("PUT", f"/api/files/{public_id}/chunks?offset=0", b"hello",
               headers={"Content-Type": "application/octet-stream", "X-Chunk-SHA256": hashlib.sha256(b"hello").hexdigest()})
    published = owner.json("POST", f"/api/files/{public_id}/complete", {})
    assert published["message"]["kind"] == "file"
    assert owner.json("POST", f"/api/files/{public_id}/complete", {})["message"]["id"] == published["message"]["id"]
    history = stranger.json("GET", "/api/messages")
    assert len(history) == 1 and history[0]["file"]["id"] == public_id
    assert not history[0]["file"].get("share_url")
    with anonymous.request("GET", f"/api/files/{public_id}/content") as response:
        assert response.status == 401
    with stranger.request("GET", f"/api/files/{public_id}/content") as response:
        assert response.status == 200 and response.read() == b"hello"
    owner.json("DELETE", f"/api/files/{public_id}")
    assert stranger.json("GET", "/api/messages")[0]["file"]["status"] == "deleted"
    print(json.dumps({"bytes": size, "sha256": digest.hexdigest(),
                      "upload_seconds": round(upload_seconds, 2), "download_seconds": round(download_seconds, 2),
                      "private_isolation": True, "owner_relogin": True, "public_deduplication": True,
                      "deleted_link_rejected": True}, ensure_ascii=False), flush=True)


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_for(process, url):
    for _ in range(300):
        if process.poll() is not None:
            raise RuntimeError("acceptance process exited before becoming ready")
        try:
            with urllib.request.urlopen(url, timeout=1) as response:
                if response.status == 200:
                    return
        except (OSError, urllib.error.URLError):
            time.sleep(0.1)
    raise RuntimeError(f"service did not become healthy at {url}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--size-mib", type=int, default=8)
    parser.add_argument("--download-delay", type=float, default=0, help="Total extra seconds during streaming download")
    args = parser.parse_args()
    if not 1 <= args.size_mib <= 4096 or args.download_delay < 0:
        parser.error("size-mib must be 1..4096 and download-delay nonnegative")
    if os.environ.get("COMM_TCP_TEST_STORAGE") != "1":
        wrapper = ROOT / "scripts" / "with-test-storage.py"
        os.execv(sys.executable, [sys.executable, str(wrapper), sys.executable, __file__, *sys.argv[1:]])

    with tempfile.TemporaryDirectory(prefix="lan-chat-file-check-") as directory:
        binary = Path(directory) / "lanchat"
        subprocess.run(["go", "build", "-o", str(binary), "./cmd/lanchat"], cwd=ROOT, check=True)
        with (Path(directory) / "server.log").open("w+") as log:
            backend_port = free_port()
            backend_url = f"http://127.0.0.1:{backend_port}"
            env = dict(os.environ, DEV_HTTP="1", LISTEN_ADDR=f"127.0.0.1:{backend_port}",
                       VOICE_UDP_ADDR="127.0.0.1:0", VOICE_TCP_ADDR="")
            backend = subprocess.Popen([str(binary)], cwd=ROOT, env=env, stdout=log, stderr=log)
            processes = [backend]
            try:
                wait_for(backend, backend_url + "/healthz")
                frontend_port = free_port()
                vite = ROOT / "frontend/node_modules/vite/bin/vite.js"
                dist = str(Path(directory) / "frontend-dist")
                subprocess.run(["node", str(vite), "build", "--outDir", dist], cwd=ROOT / "frontend",
                               stdout=log, stderr=log, check=True)
                frontend = subprocess.Popen(
                    ["node", str(vite), "preview", "--outDir", dist, "--host", "127.0.0.1", "--port", str(frontend_port)],
                    cwd=ROOT / "frontend", env=dict(os.environ, BACKEND_URL=backend_url, TLS_CERT="", TLS_KEY=""),
                    stdout=log, stderr=log,
                )
                processes.append(frontend)
                base = f"http://127.0.0.1:{frontend_port}"
                wait_for(frontend, base + "/healthz")
                run_transfer(base, args.size_mib * MIB, args.download_delay)
            except BaseException:
                log.flush()
                log.seek(0)
                print(log.read(), flush=True)
                raise
            finally:
                for process in reversed(processes):
                    process.send_signal(signal.SIGTERM)
                    try:
                        process.wait(timeout=10)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()


if __name__ == "__main__":
    main()
