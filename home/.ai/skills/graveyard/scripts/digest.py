#!/usr/bin/env python3
"""Condense pi, Claude Code or Codex transcripts into a readable timeline.

Keeps user messages, assistant prose, and one line per tool call, and lists
the files the agent wrote or edited at the end. Tool output and thinking are
dropped. Long messages are truncated with --max-chars.

Usage: digest.py [--max-chars N] transcript.jsonl [more.jsonl ...]
"""

import argparse
import json
import re
import sys

WRITE_TOOLS = {"write", "edit", "Write", "Edit", "MultiEdit", "apply_patch"}


def clip(text, n):
    text = text.strip()
    return text if len(text) <= n else text[:n] + f" …[+{len(text) - n} chars]"


def blocks(content):
    if isinstance(content, str):
        return [{"type": "text", "text": content}]
    return content or []


def tool_line(name, args):
    if not isinstance(args, dict):
        return f"{name}: {str(args)[:160]}"
    for key in ("command", "path", "file_path", "pattern", "query", "url", "code"):
        if key in args:
            return f"{name}: {str(args[key]).splitlines()[0][:160] if args[key] else ''}"
    return f"{name}: {json.dumps(args)[:160]}"


def written_path(name, args):
    if name not in WRITE_TOOLS or not isinstance(args, dict):
        if name == "apply_patch" or (isinstance(args, str) and "*** Begin Patch" in args):
            return re.findall(r"\*\*\* (?:Add|Update) File: ([^\s\\]+)", str(args))
        return []
    p = args.get("path") or args.get("file_path")
    return [p] if p else []


def events(line):
    """Yield (kind, text, tool_name, tool_args) for one JSONL record."""
    rec = json.loads(line)
    t = rec.get("type")
    # pi: {"type":"message","message":{role, content}}
    # claude: {"type":"user"|"assistant","message":{role, content}}
    if t in ("message", "user", "assistant") and isinstance(rec.get("message"), dict):
        msg = rec["message"]
        role = msg.get("role")
        if role not in ("user", "assistant"):
            return
        for b in blocks(msg.get("content")):
            bt = b.get("type")
            if bt == "text" and b.get("text", "").strip():
                yield role, b["text"], None, None
            elif bt in ("toolCall", "tool_use"):
                yield "tool", None, b.get("name"), b.get("arguments", b.get("input"))
        return
    # codex: {"type":"response_item","payload":{...}}
    if t == "response_item":
        p = rec.get("payload", {})
        if p.get("type") == "message" and p.get("role") in ("user", "assistant"):
            for b in p.get("content", []):
                txt = b.get("text", "")
                if txt.strip() and not txt.lstrip().startswith(("<environment_context", "<permissions", "# AGENTS.md", "<user_instructions")):
                    yield p["role"], txt, None, None
        elif p.get("type") in ("function_call", "custom_tool_call"):
            args = p.get("arguments", p.get("input"))
            try:
                args = json.loads(args) if isinstance(args, str) and args.startswith("{") else args
            except ValueError:
                pass
            yield "tool", None, p.get("name"), args


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--max-chars", type=int, default=1500)
    ap.add_argument("files", nargs="+")
    a = ap.parse_args()
    written = []
    for path in a.files:
        print(f"# {path}\n")
        with open(path) as fh:
            for line in fh:
                try:
                    evs = list(events(line))
                except ValueError:
                    continue
                for kind, text, name, args in evs:
                    if kind == "tool":
                        print(f"  · {tool_line(name, args)}")
                        written += written_path(name, args)
                    else:
                        print(f"\n## {kind}\n{clip(text, a.max_chars)}\n")
    if written:
        print("\n# Files written or edited")
        for p in dict.fromkeys(written):
            print(f"- {p}")


if __name__ == "__main__":
    sys.exit(main())
