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
    "zvec_grep_rg": {"command": "rg -n --hidden --no-ignore -F 42"},
    "zvec_grep_find_definition": {"symbol": "target", "globs": ["*.rs"]},
}


def verify(binary, root, reviews_started, scenario):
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
    for symbol, value in (("old_target", 1), ("target", 42)):
        (repo / "calls.rs").write_text(
            f"fn {symbol}() -> i32 {{\n    {value}\n}}\n"
            + "// 42 more matches\n" * 210
        )
        run("git", "add", "calls.rs")
        run(
            "git", "-c", "user.name=test", "-c", "user.email=test@example.org",
            "commit", "-qm", str(value),
        )
    base = run("git", "rev-parse", "HEAD~1").stdout.strip()
    head = run("git", "rev-parse", "HEAD").stdout.strip()

    storage = repo / ".zvec-grep"
    if scenario == "broken":
        storage.mkdir()
        (storage / "manifest.json").write_text("{")
        (storage / "stale.rs").write_text("fn target() -> i32 { 42 }")
        (repo / ".git/info/exclude").write_text(".zvec-grep/\n")
    elif scenario == "ignored":
        (repo / ".git/info/exclude").write_text("ignored.rs\n")
        (repo / "ignored.rs").write_text("fn target() -> i32 { 42 }")
    elif scenario == "ancestor":
        # An existing index without a manifest normally makes discovery fail.
        (root / ".zvec-grep/index").mkdir(parents=True)

    tools = TOOLS.copy()
    if scenario == "clean":
        tools["zvec_grep_rg"] = {"command": "rg -il 'TARGET' -g '*.rs'"}
    else:
        requested = 2 if scenario == "broken" else 999
        command = TOOLS["zvec_grep_rg"]["command"] + " --block-buffered -j99"
        if scenario == "broken":
            command += " --debug"
        tools["zvec_grep_rg"] = {"command": f"{command} | head -{requested}"}

    seen = {}
    advertised = set()
    payload_entries = set()
    request_count = 0

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_args):
            pass

        def do_POST(self):
            nonlocal request_count
            request_count += 1
            if request_count == 1:
                reviews_started.wait(timeout=30)
            for directory in runtime.glob("ocr-zg-*"):
                payload_entries.update(path.relative_to(directory) for path in directory.rglob("*"))
            req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            offered = {tool["function"]["name"] for tool in req.get("tools", [])}
            advertised.update(offered)
            for message in req["messages"]:
                if message["role"] == "tool":
                    seen[message["tool_call_id"]] = message["content"]
            msg = {"role": "assistant", "content": "Inspect the changed file."}
            if "task_done" in offered:
                calls = {"task_done": {"state": "DONE"}} if seen else tools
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
    assert {name for name in advertised if name.startswith("zvec_grep_")} == set(TOOLS), advertised
    removed = {"code_search", "find_definition", "semantic_search", "caller", "callee"}
    assert advertised.isdisjoint(removed), advertised
    assert Path("zg") in payload_entries, payload_entries
    unexpected = {Path("models"), Path("runtime/models"), Path("index"), Path("runtime/index")}
    assert payload_entries.isdisjoint(unexpected), payload_entries & unexpected
    definition = seen["zvec_grep_find_definition"]
    assert "calls.rs:1" in definition and "stale.rs" not in definition, definition
    matches = seen["zvec_grep_rg"]
    if scenario == "clean":
        assert matches.strip() in {"calls.rs", "./calls.rs"}, matches
    else:
        limit = min(requested, 200)
        assert "calls.rs:2:    42" in matches, matches
        assert matches.count("42 more matches") == limit - 1, matches
        assert "Output limit reached" in matches and "stale.rs" not in matches, matches
    if scenario == "ignored":
        assert "ignored.rs" not in matches and "ignored.rs" not in definition, seen
        assert (repo / "ignored.rs").is_file()
    if scenario == "broken":
        assert (storage / "manifest.json").read_text() == "{"
    else:
        assert not storage.exists(), "unexpected checkout index"
    assert not run("git", "status", "--porcelain").stdout
    assert not list(runtime.glob("ocr-zg-*")), "the bundled runtime was not cleaned up"
    print(f"Review complete at {head}: {result['tool_calls']['by_tool']}")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="ocr-zg-smoke-", dir="/tmp") as directory:
        binary = Path(sys.argv[1]).resolve()
        scenarios = ("clean", "broken", "ancestor", "ignored")
        reviews_started = threading.Barrier(len(scenarios))
        with ThreadPoolExecutor(max_workers=len(scenarios)) as pool:
            reviews = []
            for scenario in scenarios:
                root = Path(directory) / scenario
                root.mkdir()
                reviews.append(pool.submit(verify, binary, root, reviews_started, scenario))
            for review in reviews:
                review.result()
