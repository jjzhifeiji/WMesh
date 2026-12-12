#!/usr/bin/env python3
"""免登录发布：照管理端「选择文件夹上传」的做法，把 pack.sh 打出的包发到云端。

读目录里的 <kind>-v<版本>-<版本名>.json 和同名包文件；每种只留最高版本，
对照云端已发布的决定发布、跳过或拒绝；本地核 SHA-256 后逐个 POST /v1/software。
云端服务包发完自动确认并等它换好。云端需开免登录发布（WMESH_OPEN_DEPLOY，默认开）。

用法:
  scripts/publish.py [目录]            默认仓库根 dist/
  --url URL                            云端地址，默认 $WMESH_WAN_URL 或 http://47.104.80.10:52080
  --dry-run                            只列计划，不上传
  --no-confirm                         云端服务包发完不确认安装
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import sys
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

KINDS = ("wan_service", "factory_service", "client_apk")
LABEL = {"wan_service": "云端服务", "factory_service": "厂端服务", "client_apk": "示教器"}
DEFAULT_URL = "http://47.104.80.10:52080"
APPLY_LIMIT_S = 600


class ApiError(Exception):
    def __init__(self, status: int, code: str):
        super().__init__(f"HTTP {status} {code}")
        self.status = status
        self.code = code


def call(base: str, method: str, path: str, body: bytes | None = None, ctype: str | None = None, timeout: float = 60):
    req = urllib.request.Request(base + path, data=body, method=method)
    if ctype:
        req.add_header("Content-Type", ctype)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as res:
            raw = res.read()
            return json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            code = json.loads(raw).get("error") or e.reason
        except Exception:
            code = str(e.reason)
        raise ApiError(e.code, str(code)) from None


def parse_meta(path: Path) -> dict | None:
    try:
        o = json.loads(path.read_text(encoding="utf-8"))
    except Exception:
        return None
    if not isinstance(o, dict) or o.get("kind") not in KINDS:
        return None
    v = o.get("version")
    if not isinstance(v, int) or isinstance(v, bool) or v < 1:
        return None
    name, file, sha = o.get("versionName"), o.get("file"), o.get("sha256")
    if not isinstance(name, str) or not name.strip() or not isinstance(file, str) or not file.strip():
        return None
    if not isinstance(sha, str) or len(sha.strip()) != 64:
        return None
    try:
        int(sha.strip(), 16)
    except ValueError:
        return None
    return {"kind": o["kind"], "version": v, "versionName": name.strip(), "file": file.strip(), "sha256": sha.strip().lower()}


def plan(folder: Path, published: list[dict]) -> list[dict]:
    """同管理端 planDistPublish：每种取目录里最高版，再对照云端。"""
    files = {p.name: p for p in folder.rglob("*") if p.is_file()}
    found = []
    for p in files.values():
        if not p.name.endswith(".json"):
            continue
        meta = parse_meta(p)
        if not meta:
            continue
        pack = files.get(meta["file"])
        found.append({**meta, "path": pack, "action": "publish" if pack else "reject",
                      "reason": "" if pack else f"找不到包文件 {meta['file']}"})

    rows, latest = [], {}
    for row in sorted(found, key=lambda r: (r["kind"], -r["version"])):
        if row["action"] == "reject":
            rows.append(row)
            continue
        if row["kind"] in latest:
            rows.append({**row, "action": "skip", "reason": f"目录里已有更高的 v{latest[row['kind']]['version']}，跳过"})
            continue
        latest[row["kind"]] = row

    top = {}
    for r in published:
        cur = top.get(r["kind"])
        if not cur or r["version"] > cur["version"]:
            top[r["kind"]] = r
    for row in latest.values():
        cur = top.get(row["kind"])
        if not cur or row["version"] > cur["version"]:
            row.update(action="publish", reason="新版本，将上传")
        elif row["version"] < cur["version"]:
            row.update(action="skip", reason=f"已有 {LABEL[row['kind']]} v{cur['version']}，跳过旧版")
        elif base64.b64decode(cur.get("digest") or "") == bytes.fromhex(row["sha256"]):
            row.update(action="publish", reason="同版本同摘要，将核对补传")
        else:
            row.update(action="reject", reason="同版本摘要不同，原件不动")
        rows.append(row)
    return sorted(rows, key=lambda r: (r["kind"], -r["version"]))


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def publish(base: str, row: dict) -> None:
    boundary = uuid.uuid4().hex
    parts = []
    for k in ("kind", "version", "versionName"):
        parts.append(f'--{boundary}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{row[k]}\r\n'.encode())
    parts.append(
        f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{row["file"]}"\r\n'
        f"Content-Type: application/octet-stream\r\n\r\n".encode()
    )
    body = b"".join(parts) + row["path"].read_bytes() + f"\r\n--{boundary}--\r\n".encode()
    call(base, "POST", "/v1/software", body, f"multipart/form-data; boundary={boundary}", timeout=1800)


def confirm_wan(base: str, version: int) -> bool:
    """同管理端「云端服务有新版本 → 立即更新」：确认后等 app 换好。"""
    pending = call(base, "GET", "/v1/software/pending")
    if not pending or pending.get("version") != version:
        print(f"  云端服务 v{version} 没有待确认（已装或更高版已装），不用确认")
        return True
    call(base, "POST", "/v1/software/confirm", json.dumps({"kind": "wan_service", "version": version}).encode(), "application/json")
    print(f"  已确认安装云端服务 v{version}，等它换好…")
    began = time.time()
    while time.time() - began < APPLY_LIMIT_S:
        time.sleep(3)
        try:
            row = call(base, "GET", "/v1/software/apply", timeout=10) or {}
        except (ApiError, OSError):
            continue  # 换容器时会断一阵
        if row.get("phase") == "ok":
            print(f"  云端服务 v{version} 已装好")
            return True
        if row.get("phase") == "fail":
            print(f"  云端服务 v{version} 安装失败：{row.get('error') or '未知原因'}")
            return False
    print("  等候超时，请稍后到管理端查看是否已装上")
    return False


def main() -> int:
    root = Path(__file__).resolve().parent.parent
    ap = argparse.ArgumentParser(description="免登录发布 pack.sh 打出的包")
    ap.add_argument("dir", nargs="?", default=str(root / "dist"))
    ap.add_argument("--url", default=os.environ.get("WMESH_WAN_URL", DEFAULT_URL))
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--no-confirm", action="store_true")
    a = ap.parse_args()
    base = a.url.rstrip("/")
    folder = Path(a.dir)
    if not folder.is_dir():
        print(f"publish: 目录不存在 {folder}", file=sys.stderr)
        return 2

    try:
        published = call(base, "GET", "/v1/software") or []
    except ApiError as e:
        hint = "（云端没开免登录发布，或还是旧版本）" if e.status == 401 else ""
        print(f"publish: 读云端发布列表失败 {e}{hint}", file=sys.stderr)
        return 1
    rows = plan(folder, published)
    if not rows:
        print("目录里没有 pack.sh 打出的包")
        return 0
    for r in rows:
        print(f"[{r['action']:7}] {LABEL[r['kind']]} {r['versionName']}（v{r['version']}） {r['reason']}")
    todo = [r for r in rows if r["action"] == "publish"]
    if not todo or a.dry_run:
        print("没有需要上传的新包" if not todo else "dry-run：不上传")
        return 0

    failed = 0
    for r in todo:
        tag = f"{LABEL[r['kind']]} {r['versionName']}（v{r['version']}）"
        if sha256_file(r["path"]) != r["sha256"]:
            print(f"✗ {tag} 文件摘要与 json 对不上，不上传")
            failed += 1
            continue
        size = r["path"].stat().st_size
        print(f"… {tag} 上传 {size / 1048576:.1f} MiB")
        try:
            publish(base, r)
        except ApiError as e:
            if e.code == "revision is not strictly newer":
                print(f"- {tag} 已有更高版本，跳过")
                continue
            if e.code == "asset integrity check failed":
                print(f"✗ {tag} 同版本摘要不同，原件不动")
            else:
                print(f"✗ {tag} 发布失败 {e}")
            failed += 1
            continue
        print(f"✓ {tag} 已发布")
        if r["kind"] == "wan_service" and not a.no_confirm:
            if not confirm_wan(base, r["version"]):
                failed += 1
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
