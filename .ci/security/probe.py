#!/usr/bin/env python3
"""Bounded black-box tests of an owned local git-sync process; no external targets."""
import argparse
import base64
import concurrent.futures
import hashlib
import http.client
import ipaddress
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import tempfile
import time


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def run(binary, mode, reports):
    checks = []
    loopback = socket.gethostbyname("localhost")
    require(ipaddress.ip_address(loopback).is_loopback, "localhost must resolve to loopback")
    with tempfile.TemporaryDirectory(prefix="git-sync-security-") as directory:
        root = Path(directory)
        repo = root / "origin"
        repo.mkdir()
        def git(*args):
            subprocess.run(["git", "-C", str(repo), *args], check=True,
                           stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, timeout=10)
        git("init", "-b", "main")
        git("config", "user.name", "Security fixture")
        git("config", "user.email", "security@example.invalid")
        git("config", "core.hooksPath", "/dev/null")
        git("config", "commit.gpgsign", "false")
        (repo / "config").write_text("trusted-fixture\n", encoding="utf-8")
        git("add", "config")
        git("commit", "-m", "fixture")
        with socket.socket() as reservation:
            reservation.bind((loopback, 0))
            port = reservation.getsockname()[1]
        credential = secrets.token_hex(24)
        env = {key: value for key, value in os.environ.items() if not key.startswith("GITSYNC_")}
        env.update(GITSYNC_REPOSITORY_URL=str(repo), GITSYNC_REPOSITORY_BRANCH="main",
                   GITSYNC_LOCAL_PATH=str(root / "mirror"), GITSYNC_INTERVAL="1h",
                   GITSYNC_TIMEOUT="5s", GITSYNC_HTTP_SERVER_ADDR=f"{loopback}:{port}")
        if mode == "bearer":
            env["GITSYNC_HTTP_AUTH_TOKEN"] = credential
            authorization = "Bearer " + credential
        else:
            env.update(GITSYNC_HTTP_AUTH_USERNAME="fixture", GITSYNC_HTTP_AUTH_PASSWORD=credential)
            authorization = "Basic " + base64.b64encode(("fixture:" + credential).encode()).decode()
        log_path = reports / f"runtime-{mode}.log"
        with log_path.open("wb") as log:
            process = subprocess.Popen([binary], env=env, stdout=log, stderr=log)
            try:
                def request(path, method="GET", auth=True, headers=None, body=None, chunked=False):
                    connection = http.client.HTTPConnection(loopback, port, timeout=3)
                    try:
                        fields = {"Authorization": authorization} if auth else {}
                        fields.update(headers or {})
                        connection.request(method, path, body=body, headers=fields, encode_chunked=chunked)
                        response = connection.getresponse()
                        return response.status, dict(response.getheaders()), response.read()
                    finally:
                        connection.close()

                def status():
                    code, _, body = request("/status")
                    require(code == 200, f"status failed: {code}")
                    return json.loads(body)

                def wait_ready():
                    deadline = time.monotonic() + 10
                    while time.monotonic() < deadline:
                        require(process.poll() is None, "application exited during startup/recovery")
                        try:
                            current = status()
                            if current["ready"] and current["last_success"] != "0001-01-01T00:00:00Z":
                                return current
                        except (OSError, http.client.HTTPException):
                            pass
                        time.sleep(0.05)
                    raise AssertionError("application did not become ready")

                before = wait_ready()
                for path in ("/status", "/metrics", "/webhook"):
                    for bad in (None, "Bearer wrong", "Basic !!!!", authorization + ", wrong"):
                        code, _, body = request(path, "POST", auth=False,
                                                headers={} if bad is None else {"Authorization": bad})
                        require(code == 401, f"authorization bypass: {path} -> {code}")
                        require(credential.encode() not in body, "secret disclosed in denied response")
                checks.append("missing/wrong/malformed credentials denied on all protected endpoints")

                for header, value in (("Origin", "https://attacker.invalid"), ("Origin", "null"),
                                      ("Sec-Fetch-Site", "cross-site"), ("Sec-Fetch-Site", "same-site")):
                    require(request("/webhook", "POST", headers={header: value})[0] == 403,
                            f"cross-origin write accepted: {header}")
                checks.append("cross-origin writes denied with valid credentials")

                for chunked in (False, True):
                    body = [b"x" * 32768, b"x" * 32768, b"x"] if chunked else b"x" * 65537
                    require(request("/webhook", "POST", body=body, chunked=chunked)[0] == 413,
                            "oversized request triggered webhook")
                checks.append("fixed-length and chunked oversized bodies denied")

                def raw(payload):
                    with socket.create_connection((loopback, port), timeout=3) as connection:
                        connection.sendall(payload)
                        data = b""
                        while b"\r\n\r\n" not in data and len(data) < 8192:
                            part = connection.recv(8192)
                            if not part:
                                break
                            data += part
                        return data

                prefix = b"POST /webhook HTTP/1.1\r\nHost: localhost\r\n"
                auth_line = b"Authorization: " + authorization.encode() + b"\r\n"
                response = raw(prefix + auth_line + b"Authorization: wrong\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
                require(response.startswith(b"HTTP/1.1 401"), "duplicate Authorization accepted")
                response = raw(prefix + auth_line + b"Content-Length: 1\r\nContent-Length: 2\r\nConnection: close\r\n\r\nx")
                require(response.startswith(b"HTTP/1.1 400"), "conflicting Content-Length accepted")
                response = raw(prefix + b"Bad Header: x\r\n\r\n")
                require(response.startswith(b"HTTP/1.1 400"), "invalid header syntax accepted")
                response = raw(b"GET /status HTTP/1.1\r\nHost: localhost\r\nX-Fill: " + b"x" * (80 << 10) + b"\r\n\r\n")
                require(response.startswith(b"HTTP/1.1 431"), "oversized headers accepted")
                checks.append("ambiguous credentials/framing, malformed and oversized headers rejected")

                with socket.create_connection((loopback, port), timeout=3) as slow_body:
                    slow_body.sendall(prefix + auth_line + b"Content-Length: 65536\r\nConnection: close\r\n\r\nx")
                    require(request("/livez", auth=False)[0] == 200, "slow body blocked other traffic")
                    slow_body.settimeout(12)
                    response = slow_body.recv(4096)
                    require(not response or response.startswith((b"HTTP/1.1 400", b"HTTP/1.1 408")),
                            "incomplete body did not expire without triggering action")
                checks.append("incomplete authenticated body expires without triggering work")

                for path in ("/../webhook", "/%2e%2e/webhook", "//webhook", "/%2fwebhook",
                             "/webhook%00", "/status?q=%3Cscript%3Ealert(1)%3C/script%3E",
                             "/.git/config", "/debug/pprof/heap", "/metrics/../webhook"):
                    code, _, body = request(path, "POST", auth=False)
                    require(code in (400, 401, 403, 404, 405, 301, 302, 307, 308), f"path bypass: {path}")
                    require(credential.encode() not in body, "path response disclosed credential")
                code, headers, body = request("/status?q=%3Cscript%3Ealert(1)%3C/script%3E")
                require(code == 200 and headers.get("Content-Type") == "application/json", "unsafe status type")
                require(headers.get("X-Content-Type-Options") == "nosniff", "MIME sniffing protection missing")
                require(headers.get("Cache-Control") == "no-store", "sensitive response cacheable")
                require(b"<script>" not in body, "request script reflected as HTML")
                checks.append("path confusion/probe paths do not bypass auth; JSON output not HTML")

                time.sleep(1.1)
                require(status()["last_fetch_attempt"] == before["last_fetch_attempt"], "denied request triggered fetch")
                checks.append("all denied attacks left fetch state unchanged")

                def metrics():
                    code, _, body = request("/metrics")
                    require(code == 200, "metrics unavailable")
                    result = {}
                    for line in body.decode().splitlines():
                        if line and not line.startswith("#"):
                            key, value, *_ = line.split()
                            if "{" not in key:
                                result[key] = float(value)
                    return result
                resources_before = metrics()
                def flood(_):
                    return request("/status", auth=False)[0]
                with concurrent.futures.ThreadPoolExecutor(max_workers=24) as executor:
                    codes = list(executor.map(flood, range(240)))
                require(all(code in (401, 429) for code in codes), "load caused unexpected response")
                wait_ready()

                held = []
                try:
                    for _ in range(128):
                        held.append(socket.create_connection((loopback, port), timeout=3))
                    time.sleep(0.2)
                    with socket.create_connection((loopback, port), timeout=3) as overflow:
                        overflow.sendall(b"GET /livez HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
                        overflow.settimeout(0.3)
                        try:
                            overflow.recv(1024)
                        except socket.timeout:
                            pass
                        else:
                            raise AssertionError("connection admission exceeded 128 sockets")
                finally:
                    for connection in held:
                        connection.close()
                wait_ready()
                checks.append("connection admission bounded at 128; recovers after sockets close")
                # Idle partial headers must expire without killing the process.
                slow = socket.create_connection((loopback, port), timeout=3)
                try:
                    slow.sendall(b"GET /status HTTP/1.1\r\nHost:")
                    require(request("/livez", auth=False)[0] == 200, "slow client blocked other traffic")
                    slow.settimeout(7)
                    require(slow.recv(1024) == b"", "partial headers did not expire")
                finally:
                    slow.close()
                time.sleep(0.2)
                resources_after = metrics()
                for metric, allowance in (("go_goroutines", 8), ("process_open_fds", 8)):
                    require(metric in resources_before and metric in resources_after, f"missing resource metric: {metric}")
                    require(resources_after[metric] <= resources_before[metric] + allowance, f"resources retained: {metric}")
                checks.append("240 requests/24 clients and slow headers: service recovers; goroutines/FDs bounded")

                require(request("/webhook", "POST", body=b"{}")[0] == 202, "valid webhook blocked")
                deadline = time.monotonic() + 4
                while status()["last_fetch_attempt"] == before["last_fetch_attempt"] and time.monotonic() < deadline:
                    time.sleep(0.05)
                require(status()["last_fetch_attempt"] != before["last_fetch_attempt"], "valid webhook had no effect")
                data = root / "mirror" / "data" / "config"
                require(data.read_text(encoding="utf-8") == "trusted-fixture\n", "attacks changed mirror contents")
                require(process.poll() is None, "application crashed")
                process.send_signal(signal.SIGTERM)
                require(process.wait(timeout=8) == 0, "unclean shutdown after attacks")
                checks.append("valid webhook still works; contents preserved; clean shutdown")
                selected = ("go_goroutines", "process_open_fds", "process_resident_memory_bytes", "go_memstats_heap_alloc_bytes")
                return {"mode": mode, "checks": checks,
                        "resources_before": {key: resources_before[key] for key in selected},
                        "resources_after": {key: resources_after[key] for key in selected}, "result": "PASS"}
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=3)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True)
    parser.add_argument("--reports", default="reports/runtime-security")
    args = parser.parse_args()
    require(os.name == "posix", "run on Linux for process/FD/shutdown checks")
    reports = Path(args.reports).resolve()
    reports.mkdir(parents=True, exist_ok=True)
    binary = str(Path(args.binary).resolve())
    results = []
    try:
        for mode in ("bearer", "basic"):
            result = run(binary, mode, reports)
            results.append(result)
            print(f"{mode}: PASS ({len(result['checks'])} groups)", flush=True)
    except Exception as error:
        results.append({"result": "FAIL", "error": str(error)})
        raise
    finally:
        (reports / "results.json").write_text(json.dumps({"binary_sha256": hashlib.sha256(Path(binary).read_bytes()).hexdigest(),
                                                        "results": results}, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
