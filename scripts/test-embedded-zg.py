#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 alibaba/open-code-review Contributors

"""Exercise a relocated OCR binary against a loopback model and a clean Git head."""

from concurrent.futures import ThreadPoolExecutor
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading


TOOLS = {
    "find_definition": {"symbol": "target"},
    "semantic_search": {"query": "target", "globs": ["*.rs"]},
    "caller": {"symbol": "target"},
    "callee": {"symbol": "invoke"},
}


def verify(binary, root, reviews_started):
    repo = root / "repo"
    repo.mkdir()
    home = root / "home"
    home.mkdir()
    runtime = root / "tmp"
    runtime.mkdir()
    ocr = root / "ocr"
    shutil.copy2(binary, ocr)
    git = shutil.which("git")
    path = os.defpath
    if git:
        path = str(Path(git).parent) + os.pathsep + path
    env = {
        "HOME": str(home),
        "OCR_HOME": str(root / "sessions"),
        "PATH": path,
        "TMPDIR": str(runtime),
        "LC_ALL": "C",
        "OCR_NO_UPDATE": "1",
        "OCR_ENABLE_TELEMETRY": "0",
        "OCR_LLM_PROTOCOL": "openai",
        "OCR_LLM_TOKEN": "loopback",
        "OCR_LLM_MODEL": "test-model",
        "OCR_USE_ANTHROPIC": "false",
    }

    def run(*args, check=True):
        result = subprocess.run(
            args, cwd=repo, env=env, capture_output=True, text=True, timeout=90
        )
        if check and result.returncode:
            raise RuntimeError(
                f"{args} exited {result.returncode}\n{result.stdout}\n{result.stderr}"
            )
        return result

    run("git", "init", "-q")
    for value in (1, 42):
        (repo / "calls.rs").write_text(
            f"fn target() -> i32 {{\n    {value}\n}}\n"
            "fn invoke() -> i32 {\n    target()\n}\n"
        )
        run("git", "add", "calls.rs")
        run(
            "git", "-c", "user.name=test", "-c", "user.email=test@example.org",
            "commit", "-qm", str(value),
        )
    base = run("git", "rev-parse", "HEAD~1").stdout.strip()
    head = run("git", "rev-parse", "HEAD").stdout.strip()

    seen = {}
    advertised = set()
    request_count = 0

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            nonlocal request_count
            request_count += 1
            if request_count == 1:
                reviews_started.wait(timeout=30)
            req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            offered = {tool["function"]["name"] for tool in req.get("tools", [])}
            advertised.update(offered)
            for message in req["messages"]:
                if message["role"] == "tool":
                    seen[message["tool_call_id"]] = message["content"]
            msg = {"role": "assistant", "content": "Inspect the changed file."}
            if "task_done" in offered:
                calls = {"task_done": {"state": "DONE"}} if seen else TOOLS
                msg = {
                    "role": "assistant",
                    "content": "",
                    "tool_calls": [
                        {
                            "id": name,
                            "type": "function",
                            "function": {"name": name, "arguments": json.dumps(args)},
                        }
                        for name, args in calls.items()
                    ],
                }
            response = json.dumps({
                "id": "offline",
                "object": "chat.completion",
                "model": "test-model",
                "choices": [{
                    "index": 0, "message": msg,
                    "finish_reason": "tool_calls" if "tool_calls" in msg else "stop",
                }],
                "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(response)))
            self.end_headers()
            self.wfile.write(response)

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as api:
        thread = threading.Thread(target=api.serve_forever, daemon=True)
        thread.start()
        env["OCR_LLM_URL"] = f"http://127.0.0.1:{api.server_port}/v1/chat/completions"
        output = root / "ocr_result.json"
        args = (ocr, "review", "--from", base, "--to", head, "--effort", "low",
                "--format", "json", "--audience", "agent", "--output", output)
        try:
            run("git", "checkout", "-q", base)
            wrong_head = run(*args, check=False)
            assert wrong_head.returncode and "checkout HEAD differs" in wrong_head.stderr, (
                wrong_head.returncode, wrong_head.stdout, wrong_head.stderr
            )
            assert request_count == 0
            run("git", "checkout", "-q", head)
            run(*args)
        finally:
            api.shutdown()
            thread.join()

    result = json.loads(output.read_text())
    assert result["manifest"]["terminal_state"] == "complete", result["manifest"]
    assert result["tool_calls"]["by_tool"] == dict.fromkeys(TOOLS, 1), result["tool_calls"]
    assert result["tool_calls"]["failure"] == 0, result["tool_calls"]
    assert set(TOOLS) <= advertised and "code_search" not in advertised, advertised
    assert "calls.rs:1" in seen["find_definition"], seen
    assert "42" in seen["semantic_search"], seen
    assert "invoke" in seen["caller"] and "target" in seen["callee"], seen
    assert not run("git", "status", "--porcelain").stdout
    assert not list(runtime.glob("ocr-zg-*")), "the bundled runtime was not cleaned up"
    print(f"Review complete at {head}: {result['tool_calls']['by_tool']}")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="ocr-zg-smoke-", dir="/tmp") as directory:
        binary = Path(sys.argv[1]).resolve()
        roots = [Path(directory) / name for name in ("first", "second")]
        for root in roots:
            root.mkdir()
        reviews_started = threading.Barrier(len(roots))
        with ThreadPoolExecutor(max_workers=len(roots)) as pool:
            reviews = [pool.submit(verify, binary, root, reviews_started) for root in roots]
            for review in reviews:
                review.result()
