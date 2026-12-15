#!/usr/bin/env python3
"""MCP-сервер (stdio, JSON по строке) с одним инструментом laptop_exec:
выполняет команду bash (Git Bash) на ноутбуке владельца через `ssh laptop`.
Только stdlib. Логи — только в stderr."""
import base64
import json
import os
import re
import subprocess
import sys
import threading

TOOL_DESC = (
    "Выполнить команду bash (Git Bash) на ноутбуке владельца; это ЕДИНСТВЕННЫЙ способ запускать команды; "
    "файлы /home/evgeniy/laptop/... = C:/Users/user/Disk/... на ноутбуке. "
    "Не запускать бесконечные процессы (серверы, watch): при тайм-ауте удалённый процесс может остаться."
)
MAX_CMDLINE = 7000  # предел командной строки cmd.exe ~8191


def cfg():
    e = os.environ
    return {
        "host": e.get("LAPTOP_SSH_HOST", "laptop"),
        "mount": e.get("LAPTOP_MOUNT", "/home/evgeniy/laptop").rstrip("/"),
        "disk": e.get("LAPTOP_DISK", "C:/Users/user/Disk").replace("\\", "/").rstrip("/"),
        "bash": e.get("LAPTOP_BASH", r"C:\Program Files\Git\bin\bash.exe"),
        "ssh": e.get("LAPTOP_SSH", "ssh"),
        "max_out": int(e.get("LAPTOP_MAX_OUTPUT", "30000")),
    }


def _git_disk(c):
    """C:/Users/user/Disk -> /c/Users/user/Disk"""
    m = re.match(r"^([A-Za-z]):(/.*)?$", c["disk"])
    if not m:
        raise ValueError("LAPTOP_DISK должен быть вида C:/путь")
    return "/" + m.group(1).lower() + (m.group(2) or "")


def to_laptop(path, c=None):
    c = c or cfg()
    mount = c["mount"]
    if path == mount or path.startswith(mount + "/"):
        return _git_disk(c) + path[len(mount):]
    m = re.match(r"^([A-Za-z]):[\\/](.*)$", path)
    if m:
        return "/" + m.group(1).lower() + "/" + m.group(2).replace("\\", "/")
    raise ValueError("workdir вне " + mount)


def map_command(command, c=None):
    c = c or cfg()
    return command.replace(c["mount"], _git_disk(c))


def map_output(text, c=None):
    c = c or cfg()
    m = re.match(r"^([A-Za-z]):(/.*)?$", c["disk"])
    letter, rest = m.group(1), (m.group(2) or "")
    mount = c["mount"]
    # C:\Users\user\Disk\a\b -> mount/a/b
    bs = re.escape(letter + ":" + rest.replace("/", "\\"))
    text = re.sub(
        "(?i)" + bs + r"((?:\\[^\s\"'<>|:*?]*)*)",
        lambda mm: mount + mm.group(1).replace("\\", "/"),
        text,
    )
    for pat in (re.escape(letter + ":" + rest), re.escape("/" + letter + rest)):
        text = re.sub("(?i)" + pat, lambda mm: mount, text)
    return text


def truncate(text, limit):
    if len(text) <= limit:
        return text
    head = limit // 3
    tail = limit - head
    cut = len(text) - limit
    return text[:head] + "\n...[обрезано %d символов]...\n" % cut + text[-tail:]


def decode(b):
    try:
        return b.decode("utf-8")
    except UnicodeDecodeError:
        pass
    try:
        return b.decode("cp866")
    except UnicodeDecodeError:
        return b.decode("utf-8", errors="replace")


def build_argv(command, workdir, c=None):
    c = c or cfg()
    wd = to_laptop(workdir, c)
    wd_q = "'" + wd.replace("'", "'\\''") + "'"
    script = "cd %s || exit 97\nexport LANG=C.UTF-8\nchcp.com 65001 >/dev/null 2>&1\n%s\n" % (
        wd_q, map_command(command, c))
    b64 = base64.b64encode(script.encode("utf-8")).decode("ascii")
    remote = '"%s" -lc "source <(printf %%s %s | base64 -d) </dev/null"' % (c["bash"], b64)
    if len(remote) > MAX_CMDLINE:
        raise ValueError("команда слишком длинная (%d знаков в base64); запишите её в файл и запустите файл" % len(b64))
    return [c["ssh"], c["host"], remote]


def laptop_exec(args):
    c = cfg()
    command = args.get("command")
    if not isinstance(command, str) or not command.strip():
        return "параметр command обязателен", True
    workdir = args.get("workdir") or c["mount"]
    try:
        timeout = int(args.get("timeout_sec") or 120)
    except (TypeError, ValueError):
        timeout = 120
    timeout = max(1, min(timeout, 1800))
    try:
        argv = build_argv(command, workdir, c)
    except ValueError as ex:
        return str(ex), True
    try:
        p = subprocess.run(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                           stderr=subprocess.STDOUT, timeout=timeout)
    except subprocess.TimeoutExpired:
        return "TIMEOUT после %d с" % timeout, True
    except OSError as ex:
        return "не удалось запустить ssh: %s" % ex, True
    out = truncate(map_output(decode(p.stdout), c), c["max_out"])
    prefix = ""
    if p.returncode == 255:
        prefix = "ssh к ноутбуку не удался (ноутбук не в VPN или на адресе другой ПК)\n"
    return "%sexit=%d\n%s" % (prefix, p.returncode, out), False


TOOL = {
    "name": "laptop_exec",
    "description": TOOL_DESC,
    "inputSchema": {
        "type": "object",
        "properties": {
            "command": {"type": "string", "description": "команда bash"},
            "workdir": {"type": "string", "description": "рабочая папка (по умолчанию /home/evgeniy/laptop)"},
            "timeout_sec": {"type": "integer", "description": "тайм-аут, по умолчанию 120, максимум 1800"},
        },
        "required": ["command"],
    },
}

_lock = threading.Lock()


def send(obj):
    line = json.dumps(obj, ensure_ascii=False)
    with _lock:
        sys.stdout.write(line + "\n")
        sys.stdout.flush()


def handle_call(mid, params):
    try:
        if (params or {}).get("name") != "laptop_exec":
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32602, "message": "неизвестный инструмент"}})
            return
        text, is_err = laptop_exec((params or {}).get("arguments") or {})
    except Exception as ex:  # noqa: BLE001
        text, is_err = "внутренняя ошибка: %s" % ex, True
    send({"jsonrpc": "2.0", "id": mid,
          "result": {"content": [{"type": "text", "text": text}], "isError": is_err}})


def main():
    threads = []
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except ValueError:
            print("bad json", file=sys.stderr)
            continue
        if not isinstance(msg, dict) or "id" not in msg:
            continue
        mid, method, params = msg["id"], msg.get("method"), msg.get("params") or {}
        if method == "initialize":
            send({"jsonrpc": "2.0", "id": mid, "result": {
                "protocolVersion": params.get("protocolVersion") or "2025-06-18",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "laptop", "version": "1"}}})
        elif method == "ping":
            send({"jsonrpc": "2.0", "id": mid, "result": {}})
        elif method == "tools/list":
            send({"jsonrpc": "2.0", "id": mid, "result": {"tools": [TOOL]}})
        elif method == "tools/call":
            t = threading.Thread(target=handle_call, args=(mid, params))
            t.start()
            threads.append(t)
        else:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32601, "message": "method not found"}})
    for t in threads:
        t.join()


if __name__ == "__main__":
    main()
