#!/usr/bin/env python3
"""Sync Google Antigravity CLI releases to a dedicated Cloudflare R2 mirror bucket.

Guardrails:
- Strict bucket/prefix isolation: only touches antigravity-cli/manifests/ and antigravity-cli/versions/.
- Atomic 5-secret validation (0/5 = clean skip, 1..4/5 = fail fast, 5/5 = enabled).
- Zero writes when upstream manifests match current mirror manifests.
- Hard per-version size cap (default 1300 MB) checked before any upload; aborts with 0 partial objects.
- Pre-upload SHA-512 verification against official upstream manifest.
- Post-upload public URL verification (HTTP 206 Range + full size + SHA-256 + SHA-512) before
  switching manifests or deleting old versions.
- Keeps strictly the latest 1 active version under antigravity-cli/versions/.
"""

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

DEFAULT_UPSTREAM_BASE = (
    "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
)
DEFAULT_PLATFORMS = (
    "windows_amd64",
    "windows_arm64",
    "linux_amd64",
    "linux_arm64",
    "darwin_amd64",
    "darwin_arm64",
)
DEFAULT_MAX_VERSION_MB = 1300
USER_AGENT = "agent-onboard-mirror-sync/1.0"
PREFIX_MANIFESTS = "antigravity-cli/manifests"
PREFIX_VERSIONS = "antigravity-cli/versions"

SECRET_NAMES = (
    "MIRROR_R2_PUBLIC_BASE_URL",
    "R2_ACCOUNT_ID",
    "MIRROR_R2_ACCESS_KEY_ID",
    "MIRROR_R2_SECRET_ACCESS_KEY",
    "MIRROR_R2_BUCKET",
)

VERSION_RE = re.compile(r"^[A-Za-z0-9._-]+$")
SHA512_RE = re.compile(r"^[0-9a-f]{128}$")
BUCKET_RE = re.compile(r"^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$")
ACCOUNT_RE = re.compile(r"^[A-Za-z0-9-]+$")


def is_loopback_host(host: str) -> bool:
    h = (host or "").strip().lower().strip("[]")
    return h in ("localhost", "127.0.0.1", "::1")


def validate_url(raw: str, allow_loopback_http: bool = False) -> str:
    s = (raw or "").strip().rstrip("/")
    u = urllib.parse.urlparse(s)
    if not u.scheme or not u.netloc or u.username or u.password or u.query or u.fragment:
        raise ValueError(f"Invalid URL: {raw!r}")
    if u.scheme == "https":
        return s
    if allow_loopback_http and u.scheme == "http" and is_loopback_host(u.hostname or ""):
        return s
    raise ValueError(f"Refusing non-HTTPS URL: {raw!r}")


def artifact_filename(platform: str) -> str:
    if platform.startswith("windows_"):
        return f"{platform}.exe"
    return f"{platform}.tar.gz"


def artifact_content_type(filename: str) -> str:
    if filename.endswith(".tar.gz"):
        return "application/gzip"
    return "application/octet-stream"


def write_github_output(path: str, pairs: dict) -> None:
    if not path:
        return
    with open(path, "a", encoding="utf-8", newline="\n") as f:
        for k, v in pairs.items():
            if "\n" in str(k) or "\r" in str(k) or "\n" in str(v) or "\r" in str(v):
                raise ValueError(f"Unsafe newline in GITHUB_OUTPUT for {k!r}")
            f.write(f"{k}={v}\n")


def validate_secrets(allow_loopback_http: bool = False) -> dict | None:
    present = {}
    missing = []
    for name in SECRET_NAMES:
        val = (os.environ.get(name) or "").strip()
        if val:
            present[name] = val
        else:
            missing.append(name)

    if not present:
        return None
    if missing:
        raise RuntimeError(
            f"Partial mirror R2 configuration ({len(present)}/{len(SECRET_NAMES)}; "
            f"missing: {', '.join(missing)}). Configure all 5 secrets or leave all unset."
        )

    public_base = validate_url(present["MIRROR_R2_PUBLIC_BASE_URL"], allow_loopback_http)
    account_id = present["R2_ACCOUNT_ID"]
    bucket = present["MIRROR_R2_BUCKET"]
    if not ACCOUNT_RE.match(account_id):
        raise RuntimeError("Invalid R2_ACCOUNT_ID format.")
    if not BUCKET_RE.match(bucket):
        raise RuntimeError(f"Invalid MIRROR_R2_BUCKET: {bucket!r}")

    return {
        "public_base": public_base,
        "account_id": account_id,
        "access_key_id": present["MIRROR_R2_ACCESS_KEY_ID"],
        "secret_access_key": present["MIRROR_R2_SECRET_ACCESS_KEY"],
        "bucket": bucket,
    }


def http_request(
    url: str,
    method: str = "GET",
    headers: dict | None = None,
    timeout: int = 30,
    attempts: int = 3,
):
    req_headers = {"User-Agent": USER_AGENT}
    if headers:
        req_headers.update(headers)
    last_err = None
    for attempt in range(1, attempts + 1):
        req = urllib.request.Request(url, method=method, headers=req_headers)
        try:
            return urllib.request.urlopen(req, timeout=timeout)
        except urllib.error.HTTPError as e:
            if e.code in (408, 429, 500, 502, 503, 504) and attempt < attempts:
                last_err = e
                time.sleep(attempt)
                continue
            raise
        except Exception as e:
            last_err = e
            if attempt < attempts:
                time.sleep(attempt)
                continue
            raise
    raise last_err


def fetch_upstream_manifest(base_url: str, platform: str, allow_loopback_http: bool) -> dict:
    url = f"{base_url.rstrip('/')}/{platform}.json"
    validate_url(url, allow_loopback_http)
    with http_request(url, method="GET", timeout=20, attempts=3) as resp:
        raw = resp.read(1 << 20)
    data = json.loads(raw.decode("utf-8"))
    ver = str(data.get("version") or "").strip().lstrip("vV")
    bin_url = str(data.get("url") or "").strip()
    sha512_hex = str(data.get("sha512") or "").strip().lower()
    if not ver or not VERSION_RE.match(ver) or ver in (".", ".."):
        raise ValueError(f"Invalid upstream version for {platform}: {ver!r}")
    if not SHA512_RE.match(sha512_hex):
        raise ValueError(f"Invalid upstream sha512 for {platform}")
    validate_url(bin_url, allow_loopback_http)
    return {"version": ver, "url": bin_url, "sha512": sha512_hex}


def head_content_length(url: str, allow_loopback_http: bool) -> int | None:
    validate_url(url, allow_loopback_http)
    with http_request(url, method="HEAD", timeout=20, attempts=3) as resp:
        cl = resp.headers.get("Content-Length")
        return int(cl) if cl and cl.isdigit() else None


def download_and_hash(
    url: str,
    dest_path: str,
    expected_sha512: str,
    max_remaining_bytes: int,
    allow_loopback_http: bool,
) -> tuple[int, str, str]:
    validate_url(url, allow_loopback_http)
    h512 = hashlib.sha512()
    h256 = hashlib.sha256()
    total = 0
    with http_request(url, method="GET", timeout=120, attempts=3) as resp:
        with open(dest_path, "wb") as f:
            while True:
                chunk = resp.read(256 * 1024)
                if not chunk:
                    break
                total += len(chunk)
                if total > max_remaining_bytes:
                    raise RuntimeError(
                        f"Download aborted: total size exceeded hard cap while fetching {url}"
                    )
                h512.update(chunk)
                h256.update(chunk)
                f.write(chunk)
    got512 = h512.hexdigest()
    if got512 != expected_sha512:
        raise RuntimeError(
            f"Upstream SHA-512 mismatch for {url}: want {expected_sha512[:16]}..., got {got512[:16]}..."
        )
    return total, got512, h256.hexdigest()


def verify_public_artifact(
    public_url: str,
    local_path: str,
    expected_size: int,
    expected_sha512: str,
    expected_sha256: str,
    allow_loopback_http: bool,
) -> None:
    validate_url(public_url, allow_loopback_http)

    # 1. Verify Range resume (HTTP 206 Partial Content) on first <=64 bytes.
    probe_end = min(63, max(0, expected_size - 1))
    with open(local_path, "rb") as lf:
        want_prefix = lf.read(probe_end + 1)
    with http_request(
        public_url,
        method="GET",
        headers={"Range": f"bytes=0-{probe_end}"},
        timeout=30,
        attempts=3,
    ) as resp:
        status = getattr(resp, "status", resp.getcode())
        if status != 206:
            raise RuntimeError(f"Range probe expected HTTP 206 for {public_url}, got HTTP {status}")
        cr = resp.headers.get("Content-Range") or ""
        if f"/{expected_size}" not in cr:
            raise RuntimeError(
                f"Range Content-Range mismatch for {public_url}: got {cr!r}, want total {expected_size}"
            )
        got_prefix = resp.read(probe_end + 2)
        if got_prefix != want_prefix:
            raise RuntimeError(f"Range prefix bytes mismatch for {public_url}")

    # 2. Verify full object downloadability, size, SHA-256, and SHA-512.
    h512 = hashlib.sha512()
    h256 = hashlib.sha256()
    total = 0
    with http_request(public_url, method="GET", timeout=120, attempts=3) as resp:
        cl = resp.headers.get("Content-Length")
        if cl and cl.isdigit() and int(cl) != expected_size:
            raise RuntimeError(
                f"Content-Length mismatch for {public_url}: want {expected_size}, got {cl}"
            )
        while True:
            chunk = resp.read(256 * 1024)
            if not chunk:
                break
            total += len(chunk)
            if total > expected_size:
                raise RuntimeError(f"Downloaded size exceeded expected {expected_size} for {public_url}")
            h512.update(chunk)
            h256.update(chunk)
    if total != expected_size:
        raise RuntimeError(f"Size mismatch for {public_url}: want {expected_size}, got {total}")
    if h256.hexdigest() != expected_sha256:
        raise RuntimeError(f"SHA-256 mismatch after upload for {public_url}")
    if h512.hexdigest() != expected_sha512:
        raise RuntimeError(f"SHA-512 mismatch after upload for {public_url}")


class AwsCliR2Store:
    def __init__(self, cfg: dict, aws_cli: str = "aws"):
        self.bucket = cfg["bucket"]
        self.endpoint = f"https://{cfg['account_id']}.r2.cloudflarestorage.com"
        self.aws_cli = aws_cli
        self.env = os.environ.copy()
        self.env["AWS_ACCESS_KEY_ID"] = cfg["access_key_id"]
        self.env["AWS_SECRET_ACCESS_KEY"] = cfg["secret_access_key"]
        self.env["AWS_DEFAULT_REGION"] = "auto"
        self.put_count = 0
        self.delete_count = 0

    def _run(self, args: list[str], allow_missing: bool = False) -> tuple[int, str, str]:
        proc = subprocess.run(
            [self.aws_cli, *args, "--endpoint-url", self.endpoint],
            env=self.env,
            capture_output=True,
            text=True,
        )
        if proc.returncode != 0 and not allow_missing:
            raise RuntimeError(
                f"aws {' '.join(args)} failed (exit {proc.returncode}): {proc.stderr.strip() or proc.stdout.strip()}"
            )
        return proc.returncode, proc.stdout, proc.stderr

    def get_json(self, key: str) -> dict | None:
        with tempfile.NamedTemporaryFile(delete=False) as tf:
            tmp = tf.name
        try:
            rc, _, err = self._run(["s3", "cp", f"s3://{self.bucket}/{key}", tmp], allow_missing=True)
            if rc != 0:
                if any(tok in err for tok in ("404", "NoSuchKey", "Not Found", "does not exist")):
                    return None
                raise RuntimeError(f"Failed to read s3://{self.bucket}/{key}: {err.strip()}")
            with open(tmp, "r", encoding="utf-8") as f:
                return json.load(f)
        finally:
            if os.path.exists(tmp):
                os.remove(tmp)

    def put_file(self, local_path: str, key: str, content_type: str, cache_control: str) -> None:
        last_err = None
        for attempt in range(1, 4):
            try:
                self._run(
                    [
                        "s3",
                        "cp",
                        local_path,
                        f"s3://{self.bucket}/{key}",
                        "--content-type",
                        content_type,
                        "--cache-control",
                        cache_control,
                    ]
                )
                self.put_count += 1
                return
            except Exception as e:
                last_err = e
                if attempt < 3:
                    time.sleep(attempt * 2)
        raise last_err

    def list_keys(self, prefix: str) -> list[str]:
        keys: list[str] = []
        token = None
        while True:
            args = ["s3api", "list-objects-v2", "--bucket", self.bucket, "--prefix", prefix]
            if token:
                args.extend(["--continuation-token", token])
            _, out, _ = self._run(args)
            if not out.strip():
                break
            data = json.loads(out)
            for item in data.get("Contents") or []:
                if k := item.get("Key"):
                    keys.append(k)
            if not data.get("IsTruncated"):
                break
            token = data.get("NextContinuationToken")
            if not token:
                break
        return keys

    def delete_key(self, key: str) -> None:
        if not key.startswith(f"{PREFIX_VERSIONS}/"):
            raise RuntimeError(f"Refusing to delete key outside {PREFIX_VERSIONS}/: {key!r}")
        self._run(["s3api", "delete-object", "--bucket", self.bucket, "--key", key])
        self.delete_count += 1


def sync_mirror(
    store,
    upstream_base: str,
    public_base: str,
    platforms: tuple[str, ...],
    max_version_bytes: int,
    allow_loopback_http: bool = False,
) -> dict:
    upstream = {}
    for plat in platforms:
        upstream[plat] = fetch_upstream_manifest(upstream_base, plat, allow_loopback_http)

    # Determine expected mirror state and check if all platforms are already up to date.
    plan = {}
    need_sync = []
    for plat, m in upstream.items():
        ver = m["version"]
        fname = artifact_filename(plat)
        bin_key = f"{PREFIX_VERSIONS}/{ver}/{fname}"
        manifest_key = f"{PREFIX_MANIFESTS}/{plat}.json"
        mirror_url = f"{public_base.rstrip('/')}/{bin_key}"
        cur = store.get_json(manifest_key)
        up_to_date = (
            isinstance(cur, dict)
            and cur.get("version") == ver
            and (cur.get("sha512") or "").lower() == m["sha512"]
            and cur.get("url") == mirror_url
        )
        plan[plat] = {
            "version": ver,
            "upstream_url": m["url"],
            "sha512": m["sha512"],
            "filename": fname,
            "bin_key": bin_key,
            "manifest_key": manifest_key,
            "mirror_url": mirror_url,
            "up_to_date": up_to_date,
        }
        if not up_to_date:
            need_sync.append(plat)

    if not need_sync:
        print("All platforms up to date; zero R2 writes performed.")
        return {
            "changed": False,
            "versions": sorted({p["version"] for p in plan.values()}),
            "total_bytes": 0,
            "puts": store.put_count,
            "deletes": store.delete_count,
        }

    # Pre-check total version size via HEAD across all platforms before downloading/uploading.
    head_total = 0
    for plat, item in plan.items():
        cl = head_content_length(item["upstream_url"], allow_loopback_http)
        if cl is not None:
            head_total += cl
    if head_total > max_version_bytes:
        raise RuntimeError(
            f"Aborting sync: version total size {head_total / (1024 * 1024):.1f} MB "
            f"exceeds hard limit {max_version_bytes / (1024 * 1024):.1f} MB (0 objects uploaded)."
        )

    uploaded_bin_keys: list[str] = []
    total_downloaded = 0
    with tempfile.TemporaryDirectory(prefix="agy-mirror-sync-") as tmpdir:
        # 1. Download and verify SHA-512 locally for all changed platforms, enforcing hard byte cap.
        for plat in need_sync:
            item = plan[plat]
            local_path = os.path.join(tmpdir, item["filename"])
            remaining = max_version_bytes - total_downloaded
            if remaining <= 0:
                raise RuntimeError(
                    f"Aborting sync: cumulative size exceeded hard limit "
                    f"{max_version_bytes / (1024 * 1024):.1f} MB (0 objects uploaded)."
                )
            size, sha512_hex, sha256_hex = download_and_hash(
                item["upstream_url"],
                local_path,
                item["sha512"],
                remaining,
                allow_loopback_http,
            )
            total_downloaded += size
            item["local_path"] = local_path
            item["size"] = size
            item["sha256"] = sha256_hex
            print(f"Downloaded & verified {plat} v{item['version']} ({size / (1024 * 1024):.1f} MB)")

        if total_downloaded > max_version_bytes:
            raise RuntimeError(
                f"Aborting sync: downloaded total {total_downloaded / (1024 * 1024):.1f} MB "
                f"exceeds hard limit {max_version_bytes / (1024 * 1024):.1f} MB (0 objects uploaded)."
            )

        # 2. Upload versioned binaries (immutable cache), then verify public download + Range + hashes.
        try:
            for plat in need_sync:
                item = plan[plat]
                store.put_file(
                    item["local_path"],
                    item["bin_key"],
                    artifact_content_type(item["filename"]),
                    "public, max-age=31536000, immutable",
                )
                uploaded_bin_keys.append(item["bin_key"])

            for plat in need_sync:
                item = plan[plat]
                verify_public_artifact(
                    item["mirror_url"],
                    item["local_path"],
                    item["size"],
                    item["sha512"],
                    item["sha256"],
                    allow_loopback_http,
                )
                print(f"Verified public mirror download & Range 206 for {plat}: {item['mirror_url']}")
        except Exception:
            # Roll back partial new-version uploads without touching live manifests or old versions.
            for k in uploaded_bin_keys:
                try:
                    store.delete_key(k)
                except Exception:
                    pass
            raise

        # 3. Switch manifests (short cache max-age=300) only after all binaries pass verification.
        for plat in need_sync:
            item = plan[plat]
            manifest_path = os.path.join(tmpdir, f"{plat}.json")
            payload = {
                "version": item["version"],
                "url": item["mirror_url"],
                "sha512": item["sha512"],
            }
            with open(manifest_path, "w", encoding="utf-8", newline="\n") as mf:
                json.dump(payload, mf, indent=2)
                mf.write("\n")
            store.put_file(
                manifest_path,
                item["manifest_key"],
                "application/json; charset=utf-8",
                "public, max-age=300",
            )

    # 4. Prune old version objects strictly under antigravity-cli/versions/ (keep only latest 1 version).
    active_keys = {item["bin_key"] for item in plan.values()}
    existing_version_keys = store.list_keys(f"{PREFIX_VERSIONS}/")
    pruned = 0
    for key in existing_version_keys:
        if key not in active_keys:
            store.delete_key(key)
            pruned += 1
            print(f"Pruned old version object: {key}")

    summary = {
        "changed": True,
        "versions": sorted({p["version"] for p in plan.values()}),
        "total_bytes": total_downloaded,
        "puts": store.put_count,
        "deletes": store.delete_count,
        "pruned": pruned,
    }
    print(
        f"Sync complete: versions={summary['versions']} "
        f"downloaded={total_downloaded / (1024 * 1024):.1f} MB "
        f"puts={summary['puts']} deletes={summary['deletes']}"
    )
    return summary


def main() -> int:
    parser = argparse.ArgumentParser(description="Sync Antigravity CLI releases to Cloudflare R2 mirror.")
    parser.add_argument("--mode", choices=("validate", "sync"), default="sync")
    parser.add_argument("--upstream-base", default=DEFAULT_UPSTREAM_BASE)
    parser.add_argument("--platforms", default=",".join(DEFAULT_PLATFORMS))
    parser.add_argument("--max-version-mb", type=int, default=DEFAULT_MAX_VERSION_MB)
    parser.add_argument("--aws-cli", default="aws")
    parser.add_argument("--github-output", default=os.environ.get("GITHUB_OUTPUT", ""))
    parser.add_argument("--allow-loopback-http", action="store_true")
    args = parser.parse_args()

    cfg = validate_secrets(allow_loopback_http=args.allow_loopback_http)
    if cfg is None:
        write_github_output(args.github_output, {"mirror_enabled": "false"})
        print("Mirror R2 secrets not configured (0/5); skipping Antigravity mirror sync.")
        return 0

    write_github_output(
        args.github_output,
        {"mirror_enabled": "true", "mirror_public_base_url": cfg["public_base"]},
    )
    if args.mode == "validate":
        print(
            f"Verified Mirror R2 configuration (5/5 secrets present, "
            f"bucket={cfg['bucket']}, publicBase={cfg['public_base']})."
        )
        return 0

    platforms = tuple(p.strip() for p in args.platforms.split(",") if p.strip())
    if not platforms:
        raise ValueError("At least one platform must be specified.")
    max_bytes = args.max_version_mb * 1024 * 1024
    store = AwsCliR2Store(cfg, aws_cli=args.aws_cli)
    sync_mirror(
        store=store,
        upstream_base=args.upstream_base,
        public_base=cfg["public_base"],
        platforms=platforms,
        max_version_bytes=max_bytes,
        allow_loopback_http=args.allow_loopback_http,
    )
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        sys.exit(1)
