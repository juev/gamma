"""Opt-in live Responses check. Use a built Gamma binary and an environment key."""

import argparse
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("provider", choices=("openai", "deepseek"))
    parser.add_argument("model")
    args = parser.parse_args()
    key_name = {"openai": "OPENAI_API_KEY", "deepseek": "DEEPSEEK_API_KEY"}[args.provider]
    key = os.environ.get(key_name, "").strip()
    if not key:
        parser.error(f"{key_name} must be supplied in the environment")

    denied = "read_file find_files search_text git_diff git_log git_show git_blame web_search web_fetch".split()
    with tempfile.TemporaryDirectory(prefix="gamma-responses-") as tmp:
        home = Path(tmp, "home")
        home.mkdir()
        repo = Path(tmp, "repo")
        repo.mkdir()
        env = {"HOME": str(home), "PATH": os.environ["PATH"]}
        subprocess.run(["git", "init", "-q"], cwd=repo, env=env, check=True, timeout=10)
        name = f"fixture-{secrets.token_hex(8)}.txt"
        Path(repo, name).write_text("original\n")
        subprocess.run(["git", "add", "--", name], cwd=repo, env=env, check=True, timeout=10)
        Path(repo, name).write_text("changed\n")
        index = repo / ".git/index"
        before = (index.read_bytes(), index.stat().st_mtime_ns)
        result = subprocess.run(
            [str(args.binary.resolve()), "run", "--json", "--provider", args.provider,
             "--model", args.model, "--repo", str(repo),
             *[f"--permission={tool}=deny" for tool in denied],
             "Call git_status once, then reply with the exact modified filename."],
            env=env | {key_name: key}, capture_output=True, text=True, timeout=60,
        )
        if result.returncode:
            raise SystemExit(f"Gamma failed (exit {result.returncode}); live output withheld")
        if key in result.stdout or key in result.stderr:
            raise SystemExit("Credential appeared in subprocess output; output withheld")
        try:
            events = [json.loads(line) for line in result.stdout.splitlines()]
        except json.JSONDecodeError:
            raise SystemExit("Invalid Gamma event stream; output withheld") from None
        starts = [e["call"] for e in events if e["type"] == "tool_call_start"]
        results = [(i, e["result"]) for i, e in enumerate(events) if e["type"] == "tool_call_result"]
        if len(starts) != 1 or starts[0]["name"] != "git_status" or len(results) != 1:
            raise SystemExit("Expected exactly one git_status invocation and result")
        position, outcome = results[0]
        if outcome["id"] != starts[0]["id"] or outcome.get("error") or outcome["output"] != f"AM {name}\n":
            raise SystemExit("Unexpected tool outcome; live output withheld")
        chunks = [e["text"] for e in events[position + 1:] if e["type"] == "text"]
        if not chunks or name not in "".join(chunks):
            raise SystemExit("Streamed continuation did not identify the file")
        if (index.read_bytes(), index.stat().st_mtime_ns) != before:
            raise SystemExit("git_status changed the index")
        print("PASS: live Responses streaming, git_status, matching continuation, unchanged index")


if __name__ == "__main__":
    main()
