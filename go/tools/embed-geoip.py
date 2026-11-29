#!/usr/bin/env python3
"""Fetch geoip-ru.srs per third_party/geoip.lock.json, verify sha256, write the embed file.

usage: embed-geoip.py LOCK OUT CACHE_DIR
"""
import hashlib, json, os, sys, urllib.request

lock, out, cache = sys.argv[1:4]
meta = json.load(open(lock))
os.makedirs(cache, exist_ok=True)
cached = os.path.join(cache, "geoip-" + meta["sha256"])
data = None
if os.path.exists(cached):
    data = open(cached, "rb").read()
    if hashlib.sha256(data).hexdigest() != meta["sha256"]:
        data = None
if data is None:
    try:
        with urllib.request.urlopen(meta["url"], timeout=60) as r:
            data = r.read(8 << 20)
    except Exception as e:
        sys.exit(f"embed-geoip: нет файла geoip-ru.srs в кэше и не скачивается ({e}); сборка без списка РФ запрещена")
    if hashlib.sha256(data).hexdigest() != meta["sha256"]:
        sys.exit("embed-geoip: sha256 mismatch")
    open(cached + ".part", "wb").write(data)
    os.replace(cached + ".part", cached)
os.makedirs(os.path.dirname(out), exist_ok=True)
open(out + ".tmp", "wb").write(data)
os.replace(out + ".tmp", out)
print(f"embed-geoip: {len(data)} bytes")
