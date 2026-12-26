#!/usr/bin/env python3
"""Unit and acceptance tests for scripts/sync-antigravity-mirror.py."""

import hashlib
import http.server
import importlib.util
import json
import os
import re
import socketserver
import threading
import unittest

SCRIPT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "sync-antigravity-mirror.py")
spec = importlib.util.spec_from_file_location("sync_antigravity_mirror", SCRIPT_PATH)
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)


class InMemoryR2Store:
    """In-memory S3/R2 store backed by an HTTP server supporting Range requests."""

    def __init__(self):
        self.objects: dict[str, dict] = {}
        self.put_count = 0
        self.delete_count = 0
        self.corrupt_next_public_read = False

    def get_json(self, key: str):
        obj = self.objects.get(key)
        if not obj:
            return None
        return json.loads(obj["data"].decode("utf-8"))

    def put_file(self, local_path: str, key: str, content_type: str, cache_control: str):
        with open(local_path, "rb") as f:
            data = f.read()
        self.objects[key] = {
            "data": data,
            "content_type": content_type,
            "cache_control": cache_control,
        }
        self.put_count += 1

    def list_keys(self, prefix: str):
        return sorted(k for k in self.objects if k.startswith(prefix))

    def delete_key(self, key: str):
        if not key.startswith(f"{mod.PREFIX_VERSIONS}/"):
            raise RuntimeError(f"Refusing to delete key outside versions prefix: {key}")
        self.objects.pop(key, None)
        self.delete_count += 1


class MockHTTPServer:
    def __init__(self, store: InMemoryR2Store):
        self.store = store
        self.upstream_manifests: dict[str, dict] = {}
        self.upstream_binaries: dict[str, bytes] = {}
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, fmt, *args):
                pass

            def do_HEAD(self):
                path = self.path.lstrip("/")
                if path.startswith("upstream-bin/"):
                    data = outer.upstream_binaries.get(path)
                    if data is None:
                        self.send_response(404)
                        self.end_headers()
                        return
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    return
                self.send_response(404)
                self.end_headers()

            def do_GET(self):
                path = self.path.lstrip("/")
                if path.startswith("upstream-manifests/"):
                    plat = path.split("/", 1)[1].removesuffix(".json")
                    m = outer.upstream_manifests.get(plat)
                    if not m:
                        self.send_response(404)
                        self.end_headers()
                        return
                    body = json.dumps(m).encode("utf-8")
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                    return

                if path.startswith("upstream-bin/"):
                    data = outer.upstream_binaries.get(path)
                    if data is None:
                        self.send_response(404)
                        self.end_headers()
                        return
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    self.wfile.write(data)
                    return

                # Public mirror serving from InMemoryR2Store (with Range support)
                obj = outer.store.objects.get(path)
                if not obj:
                    self.send_response(404)
                    self.end_headers()
                    return
                data = obj["data"]
                if outer.store.corrupt_next_public_read and not self.headers.get("Range"):
                    outer.store.corrupt_next_public_read = False
                    data = b"X" * len(data)
                rng = self.headers.get("Range")
                if rng:
                    m = re.match(r"^bytes=(\d+)-(\d+)$", rng.strip())
                    if m:
                        start, end = int(m.group(1)), int(m.group(2))
                        part = data[start : end + 1]
                        self.send_response(206)
                        self.send_header("Content-Range", f"bytes {start}-{end}/{len(data)}")
                        self.send_header("Content-Length", str(len(part)))
                        self.send_header("Cache-Control", obj["cache_control"])
                        self.end_headers()
                        self.wfile.write(part)
                        return
                self.send_response(200)
                self.send_header("Content-Type", obj["content_type"])
                self.send_header("Cache-Control", obj["cache_control"])
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.httpd = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        self.port = self.httpd.server_address[1]
        self.base_url = f"http://127.0.0.1:{self.port}"
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    def set_upstream(self, version: str, payloads: dict[str, bytes]):
        self.upstream_manifests.clear()
        self.upstream_binaries.clear()
        for plat, data in payloads.items():
            bin_path = f"upstream-bin/{version}/{plat}"
            self.upstream_binaries[bin_path] = data
            self.upstream_manifests[plat] = {
                "version": version,
                "url": f"{self.base_url}/{bin_path}",
                "sha512": hashlib.sha512(data).hexdigest(),
            }

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()


class SyncMirrorAcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.store = InMemoryR2Store()
        self.srv = MockHTTPServer(self.store)
        self.platforms = ("windows_amd64", "linux_amd64")

    def tearDown(self):
        self.srv.close()

    def test_new_version_sync_prunes_old_and_second_run_is_zero_writes(self):
        # 1. Initial sync of v1.6.3
        self.srv.set_upstream(
            "1.6.3",
            {
                "windows_amd64": b"WIN-1.6.3-" + b"A" * 2048,
                "linux_amd64": b"LIN-1.6.3-" + b"B" * 1024,
            },
        )
        res1 = mod.sync_mirror(
            store=self.store,
            upstream_base=f"{self.srv.base_url}/upstream-manifests",
            public_base=self.srv.base_url,
            platforms=self.platforms,
            max_version_bytes=10 * 1024 * 1024,
            allow_loopback_http=True,
        )
        self.assertTrue(res1["changed"])
        self.assertEqual(res1["versions"], ["1.6.3"])

        # Verify cache headers
        self.assertEqual(
            self.store.objects["antigravity-cli/versions/1.6.3/windows_amd64.exe"]["cache_control"],
            "public, max-age=31536000, immutable",
        )
        self.assertEqual(
            self.store.objects["antigravity-cli/manifests/windows_amd64.json"]["cache_control"],
            "public, max-age=300",
        )

        # 2. Second run with NO upstream change -> strictly 0 writes & 0 deletes
        puts_before, dels_before = self.store.put_count, self.store.delete_count
        res2 = mod.sync_mirror(
            store=self.store,
            upstream_base=f"{self.srv.base_url}/upstream-manifests",
            public_base=self.srv.base_url,
            platforms=self.platforms,
            max_version_bytes=10 * 1024 * 1024,
            allow_loopback_http=True,
        )
        self.assertFalse(res2["changed"])
        self.assertEqual(self.store.put_count, puts_before)
        self.assertEqual(self.store.delete_count, dels_before)

        # 3. Upstream releases v1.6.4 -> syncs new, verifies Range 206 + hashes, deletes v1.6.3
        self.srv.set_upstream(
            "1.6.4",
            {
                "windows_amd64": b"WIN-1.6.4-" + b"C" * 2048,
                "linux_amd64": b"LIN-1.6.4-" + b"D" * 1024,
            },
        )
        res3 = mod.sync_mirror(
            store=self.store,
            upstream_base=f"{self.srv.base_url}/upstream-manifests",
            public_base=self.srv.base_url,
            platforms=self.platforms,
            max_version_bytes=10 * 1024 * 1024,
            allow_loopback_http=True,
        )
        self.assertTrue(res3["changed"])
        self.assertEqual(res3["pruned"], 2)
        version_keys = self.store.list_keys("antigravity-cli/versions/")
        self.assertEqual(
            version_keys,
            [
                "antigravity-cli/versions/1.6.4/linux_amd64.tar.gz",
                "antigravity-cli/versions/1.6.4/windows_amd64.exe",
            ],
        )

    def test_size_cap_aborts_before_any_upload(self):
        self.srv.set_upstream(
            "1.6.5",
            {
                "windows_amd64": b"W" * 6000,
                "linux_amd64": b"L" * 6000,
            },
        )
        with self.assertRaises(RuntimeError) as ctx:
            mod.sync_mirror(
                store=self.store,
                upstream_base=f"{self.srv.base_url}/upstream-manifests",
                public_base=self.srv.base_url,
                platforms=self.platforms,
                max_version_bytes=10000,  # 12000 > 10000
                allow_loopback_http=True,
            )
        self.assertIn("exceeds hard limit", str(ctx.exception))
        self.assertEqual(self.store.put_count, 0)
        self.assertEqual(len(self.store.objects), 0)

    def test_post_upload_integrity_failure_preserves_old_version_and_manifests(self):
        self.srv.set_upstream(
            "1.6.3",
            {
                "windows_amd64": b"WIN-1.6.3-" + b"A" * 512,
                "linux_amd64": b"LIN-1.6.3-" + b"B" * 512,
            },
        )
        mod.sync_mirror(
            store=self.store,
            upstream_base=f"{self.srv.base_url}/upstream-manifests",
            public_base=self.srv.base_url,
            platforms=self.platforms,
            max_version_bytes=10 * 1024 * 1024,
            allow_loopback_http=True,
        )

        # Now release v1.6.4 but simulate corrupted public read after upload
        self.srv.set_upstream(
            "1.6.4",
            {
                "windows_amd64": b"WIN-1.6.4-" + b"C" * 512,
                "linux_amd64": b"LIN-1.6.4-" + b"D" * 512,
            },
        )
        self.store.corrupt_next_public_read = True
        with self.assertRaises(RuntimeError):
            mod.sync_mirror(
                store=self.store,
                upstream_base=f"{self.srv.base_url}/upstream-manifests",
                public_base=self.srv.base_url,
                platforms=self.platforms,
                max_version_bytes=10 * 1024 * 1024,
                allow_loopback_http=True,
            )

        # Manifest must still point to 1.6.3 and 1.6.4 partial objects must be rolled back
        self.assertEqual(
            self.store.get_json("antigravity-cli/manifests/windows_amd64.json")["version"],
            "1.6.3",
        )
        self.assertEqual(
            self.store.list_keys("antigravity-cli/versions/"),
            [
                "antigravity-cli/versions/1.6.3/linux_amd64.tar.gz",
                "antigravity-cli/versions/1.6.3/windows_amd64.exe",
            ],
        )


if __name__ == "__main__":
    unittest.main()
