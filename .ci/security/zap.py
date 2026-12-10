#!/usr/bin/env python3
"""Run official ZAP API scan against an owned fixture on an internal Docker network."""
import argparse
import ipaddress
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile

from report_gate import zap as check_report

ROOT = Path(__file__).resolve().parents[2]
IMAGE = "ghcr.io/zaproxy/zaproxy@sha256:d0fa70b1d435b883ed66ab97f8b50a5406dc75e9fbaeef80a8884293c8f9437c"
CHECK = r'''
import json, os, time, urllib.request, urllib.error
base = "http://git-sync:8080"
def request(path, authenticated=True, method="GET"):
    headers = {"Authorization": os.environ["ZAP_AUTH_HEADER_VALUE"]} if authenticated else {}
    with urllib.request.urlopen(urllib.request.Request(base+path, headers=headers, method=method), timeout=3) as response:
        return response.status, response.read()
for attempt in range(30):
    try:
        code, data = request("/status")
        status = json.loads(data)
        if code == 200 and status["ready"]: break
    except (OSError, urllib.error.URLError): pass
    time.sleep(0.5)
else: raise RuntimeError("fixture not ready")
for path in ("/status", "/metrics", "/webhook"):
    try: request(path, False)
    except urllib.error.HTTPError as error:
        if error.code != 401: raise
    else: raise RuntimeError("fixture authorization is not enforced")
assert request("/metrics")[0] == 200
assert request("/webhook", method="POST")[0] == 202
print(json.dumps({"ready": status["ready"], "sha": status["sha"]}))
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reports", type=Path, default=ROOT / "reports" / "zap")
    args = parser.parse_args()
    reports = args.reports.resolve()
    reports.mkdir(parents=True, exist_ok=True)
    if any(reports.iterdir()):
        parser.error("report directory must be empty; stale scanner output cannot establish a pass")
    reports.chmod(0o777)  # Only this owned report directory is writable by the scanner UID.
    loopback = socket.gethostbyname("localhost")
    if not ipaddress.ip_address(loopback).is_loopback:
        parser.error("localhost must resolve to loopback")
    dns_option = f"--dns={loopback}"
    prefix = "git-sync-zap-" + secrets.token_hex(6)
    app, scanner, client, network, data = (prefix + suffix for suffix in ("-app", "-scanner", "-check", "-net", "-data"))
    image = prefix + ":fixture"
    token = secrets.token_hex(32)
    if os.environ.get("GITHUB_ACTIONS") == "true":
        print("::add-mask::" + token, flush=True)
    env = dict(os.environ, GITSYNC_HTTP_AUTH_TOKEN=token, ZAP_AUTH_HEADER="Authorization",
               ZAP_AUTH_HEADER_VALUE="Bearer " + token, ZAP_AUTH_HEADER_SITE="git-sync")

    def docker(*args, timeout=60, check=True, output=None):
        result = subprocess.run(["docker", *args], cwd=ROOT, env=env, stdout=subprocess.PIPE,
                                stderr=subprocess.STDOUT, text=True, encoding="utf-8", errors="replace", timeout=timeout)
        if output:
            (reports / output).write_text(result.stdout, encoding="utf-8")
        if check and result.returncode:
            raise RuntimeError(f"Docker command failed ({result.returncode}): {result.stdout[-3000:]}")
        return result

    with tempfile.TemporaryDirectory(prefix=prefix) as temporary:
        fixture = Path(temporary) / "origin"
        fixture.mkdir()
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        def git(*args):
            return subprocess.run(["git", "-C", str(fixture), *args], env=git_env, check=True,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=15).stdout.strip()
        git("init", "-b", "main")
        git("config", "user.name", "ZAP fixture")
        git("config", "user.email", "fixture@example.invalid")
        git("config", "commit.gpgsign", "false")
        git("config", "core.hooksPath", os.devnull)
        (fixture / "config").write_bytes(b"zap-fixture\n")
        git("add", "config")
        git("commit", "-m", "fixture")
        expected_sha = git("rev-parse", "HEAD")
        for entry in [fixture, *fixture.rglob("*")]:
            entry.chmod(0o755 if entry.is_dir() else 0o644)
        try:
            print("Building disposable application image", flush=True)
            docker("build", "-t", image, ".", timeout=600, output="build.log")
            docker("pull", IMAGE, timeout=300, output="image-pull.log")
            (reports / "image.txt").write_text(IMAGE + "\n", encoding="utf-8")
            docker("network", "create", "--internal", network)
            docker("volume", "create", data)
            docker("run", "-d", "--name", app, "--network", network, "--network-alias", "git-sync", dns_option,
                   "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--memory=128m",
                   "--mount", f"type=volume,source={data},target=/git",
                   "--mount", f"type=bind,source={fixture},target=/fixture,readonly",
                   "-e", "GITSYNC_REPOSITORY_URL=/fixture", "-e", "GITSYNC_LOCAL_PATH=/git/root",
                   "-e", "GITSYNC_INTERVAL=1h", "-e", "GITSYNC_TIMEOUT=5s",
                   "-e", "GITSYNC_HTTP_SERVER_ADDR=0.0.0.0:8080", "-e", "GITSYNC_HTTP_AUTH_TOKEN", image)
            def check_fixture():
                result = docker("run", "--rm", "--name", client, "--network", network, dns_option,
                                "-e", "ZAP_AUTH_HEADER_VALUE", "--entrypoint", "python3", IMAGE, "-c", CHECK,
                                timeout=45)
                status = json.loads(result.stdout)
                if status["sha"] != expected_sha:
                    raise RuntimeError("fixture revision changed")
                return status
            check_fixture()
            print("Scanning only http://git-sync:8080 on an internal network", flush=True)
            result = docker("run", "--rm", "--name", scanner, "--network", network, dns_option,
                            "--cpus=2", "--memory=2g", "--pids-limit=256", "--cap-drop=ALL",
                            "--security-opt=no-new-privileges", "-e", "ZAP_AUTH_HEADER",
                            "-e", "ZAP_AUTH_HEADER_VALUE", "-e", "ZAP_AUTH_HEADER_SITE",
                            "--mount", f"type=bind,source={ROOT / '.ci' / 'security'},target=/zap/inputs,readonly",
                            "--mount", f"type=bind,source={reports},target=/zap/wrk",
                            IMAGE, "zap-api-scan.py", "-t", "/zap/inputs/openapi.json", "-f", "openapi", "-S",
                            "--hook", "/zap/inputs/zap_hooks.py", "-T", "3",
                            "-J", "report_json.json", "-r", "report_html.html", "-w", "report_md.md",
                            "-z", "-config connection.timeoutInSecs=5",
                            timeout=480, check=False, output="scan.log")
            if result.returncode not in (0, 2):
                raise RuntimeError(f"ZAP failed with exit {result.returncode}; inspect scan.log")
            status = check_fixture()
            # Read only the owned fixture volume; Docker cp cannot reliably read
            # tmpfs-backed data on all Docker Desktop backends.
            docker("run", "--rm", "--name", client, "--network=none",
                   "--mount", f"type=volume,source={data},target=/data,readonly",
                   "--entrypoint", "python3", IMAGE, "-c",
                   "from pathlib import Path; assert Path('/data/root/data/config').read_bytes() == b'zap-fixture\\n'")
            docker("stop", "--time=8", app, timeout=15)
            stopped = docker("inspect", "--format", "{{.State.ExitCode}}", app)
            if stopped.stdout.strip() != "0":
                raise RuntimeError("fixture did not stop cleanly")
            status.update(contents_unchanged=True, clean_shutdown=True)
            (reports / "fixture.json").write_text(json.dumps(status, indent=2) + "\n", encoding="utf-8")
            print(json.dumps(check_report(reports), indent=2), flush=True)
        finally:
            docker("logs", app, check=False, output="application.log")
            for name in (scanner, client, app):
                docker("rm", "-f", name, check=False)
            docker("network", "rm", network, check=False)
            docker("volume", "rm", data, check=False)
            docker("image", "rm", image, check=False)


if __name__ == "__main__":
    main()
