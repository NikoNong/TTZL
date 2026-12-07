#!/usr/bin/env python3
"""Automated TTZL Desktop GitHub Release publisher, docs/releases.json updater, and GitHub Pages deployer.

Reads GITHUB_TOKEN strictly from environment variables (never writes, logs, or commits tokens).
"""
from __future__ import annotations

import argparse
import hashlib
import http.client
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
RELEASES_JSON = ROOT / "docs/releases.json"
MAX_GITHUB_ASSET_BYTES = 2 * 1024 * 1024 * 1024  # 2 GiB GitHub Releases hard per-asset cap

ASSET_CATALOG = {
    "portable_zip": {
        "label": "① TTZL Desktop 便携解压 / 覆盖升级包 (ZIP，不含原版 APK)",
        "description": "推荐电脑端玩家直接解压或覆盖升级 0.2.1 使用；包含最新 TTZL-Desktop.exe、安装器及优化版 Lunaria x64 运行环境，不覆盖既有游戏包与本地存档。",
    },
    "setup_exe": {
        "label": "② TTZL Desktop Windows 安装包 (NSIS x64)",
        "description": "标准 Per-User Windows 安装程序，创建桌面/开始菜单快捷方式并安装全部运行环境（不含原版 2.7 GiB APK，支持自动复制同目录或保留既有游戏包）。",
    },
    "source_zip": {
        "label": "③ 完整工程源码与可复现构建归档 (ZIP)",
        "description": "包含 launcher Go 启动器源码、installer NSIS 与校验脚本、windows-filename/perf 两轮补丁及可离线复现 lunaria.exe 的 lunaria-corresponding-source.tar.gz。",
    },
    "full_bundle": {
        "label": "④ 完整离线整合大包 (> 2 GiB 外链资产)",
        "description": "超过 GitHub Releases 单文件 2 GiB 上限且严禁分卷，在 docs/releases.json 中以 external_pending / external_mirror 登记精确字节数与 SHA-256。",
    },
    "checksums": {
        "label": "⑤ SHA-256 完整校验清单",
        "description": "包含本版本全部发行产物的精确 SHA-256 哈希核验文本。",
    },
}


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while True:
            chunk = f.read(4 * 1024 * 1024)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


def human_size(n: int) -> str:
    if n >= 1024 * 1024 * 1024:
        return f"{n / (1024 * 1024 * 1024):.2f} GiB"
    if n >= 1024 * 1024:
        return f"{n / (1024 * 1024):.2f} MiB"
    if n >= 1024:
        return f"{n / 1024:.1f} KiB"
    return f"{n} B"


def classify_asset(filename: str) -> dict:
    low = filename.lower()
    if low == "sha256sums.txt":
        return ASSET_CATALOG["checksums"]
    if "portable" in low and low.endswith(".zip"):
        return ASSET_CATALOG["portable_zip"]
    if "setup" in low and low.endswith(".exe"):
        return ASSET_CATALOG["setup_exe"]
    if "source" in low and low.endswith(".zip"):
        return ASSET_CATALOG["source_zip"]
    if low.endswith(".apk") or low.endswith(".apks") or "full" in low:
        return ASSET_CATALOG["full_bundle"]
    return {"label": "Release Asset", "description": filename}


def parse_external_spec(spec: str) -> tuple[str, str]:
    if "=" in spec:
        path_str, url = spec.split("=", 1)
        return path_str.strip(), url.strip()
    return spec.strip(), ""


def gh_request(
    method: str,
    url: str,
    token: str,
    payload: dict | None = None,
    timeout: int = 600,
) -> tuple[int, dict | str]:
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {token}",
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "ttzl-release-publisher",
    }
    data = None
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
        headers["Content-Type"] = "application/json"

    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read().decode("utf-8", "replace")
            try:
                return resp.status, json.loads(body) if body else {}
            except json.JSONDecodeError:
                return resp.status, body
    except urllib.error.HTTPError as e:
        body = e.read().decode("utf-8", "replace")
        try:
            return e.code, json.loads(body) if body else {"message": e.reason}
        except json.JSONDecodeError:
            return e.code, body


def gh_upload_file(url: str, token: str, path: Path, content_type: str, timeout: int = 1800) -> tuple[int, dict | str]:
    parsed = urllib.parse.urlparse(url)
    target = parsed.path + (f"?{parsed.query}" if parsed.query else "")
    size = path.stat().st_size
    conn = http.client.HTTPSConnection(parsed.netloc, timeout=timeout)
    try:
        conn.putrequest("POST", target)
        conn.putheader("Accept", "application/vnd.github+json")
        conn.putheader("Authorization", f"Bearer {token}")
        conn.putheader("X-GitHub-Api-Version", "2022-11-28")
        conn.putheader("User-Agent", "ttzl-release-publisher")
        conn.putheader("Content-Type", content_type)
        conn.putheader("Content-Length", str(size))
        conn.endheaders()
        with path.open("rb") as f:
            while True:
                chunk = f.read(4 * 1024 * 1024)
                if not chunk:
                    break
                conn.send(chunk)
        resp = conn.getresponse()
        body = resp.read().decode("utf-8", "replace")
        try:
            return resp.status, json.loads(body) if body else {}
        except json.JSONDecodeError:
            return resp.status, body
    finally:
        conn.close()


def write_sha256sums(paths: list[Path], out_path: Path) -> Path:
    lines = []
    seen = set()
    for p in paths:
        if p.name in seen:
            continue
        seen.add(p.name)
        lines.append(f"{sha256_file(p)}  {p.name}")
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return out_path


def make_asset_entry(path: Path, hosted_on: str, download_url: str, repo: str, tag: str) -> dict:
    meta = classify_asset(path.name)
    size = path.stat().st_size
    return {
        "filename": path.name,
        "label": meta["label"],
        "description": meta["description"],
        "bytes": size,
        "human_size": human_size(size),
        "sha256": sha256_file(path),
        "hosted_on": hosted_on,
        "download_url": f"https://github.com/{repo}/releases/download/{tag}/{path.name}" if hosted_on == "github_release" else download_url,
    }


def apply_external_backfill(entry: dict, filename: str, url: str) -> bool:
    for a in entry.get("assets", []):
        if a.get("filename") == filename or Path(filename).name == a.get("filename"):
            a["hosted_on"] = "external_mirror" if url else "external_pending"
            a["download_url"] = url
            return True
    return False


def update_releases_json(
    repo: str,
    tag: str,
    version: str,
    title: str,
    engine: str,
    highlights: list[str],
    changelog: list[str],
    github_assets: list[Path],
    external_assets: list[tuple[Path, str]],
    published_at: str,
) -> dict:
    owner, repo_name = repo.split("/", 1)
    pages_url = f"https://{owner.lower()}.github.io/{repo_name}/"

    if RELEASES_JSON.is_file():
        doc = json.loads(RELEASES_JSON.read_text(encoding="utf-8"))
    else:
        doc = {"schema": 1, "game": "TTZL Desktop", "repo": repo, "pages_url": pages_url, "releases": []}

    assets_entries = [
        make_asset_entry(p, "github_release", "", repo, tag)
        for p in github_assets
    ]
    for p, ext_url in external_assets:
        assets_entries.append(
            make_asset_entry(p, "external_mirror" if ext_url else "external_pending", ext_url, repo, tag)
        )

    new_entry = {
        "tag": tag,
        "version": version,
        "title": title,
        "published_at_utc": published_at,
        "engine": engine,
        "release_url": f"https://github.com/{repo}/releases/tag/{tag}",
        "highlights": highlights,
        "changelog": changelog,
        "assets": assets_entries,
    }

    existing = [r for r in doc.get("releases", []) if r.get("tag") != tag]
    doc["schema"] = 1
    doc["game"] = "TTZL Desktop"
    doc["repo"] = repo
    doc["pages_url"] = pages_url
    doc["updated_at_utc"] = published_at
    doc["releases"] = [new_entry] + existing

    RELEASES_JSON.parent.mkdir(parents=True, exist_ok=True)
    RELEASES_JSON.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return new_entry


def build_release_body(entry: dict, pages_url: str) -> str:
    lines = [
        f"# {entry['title']} (`{entry['tag']}`)",
        "",
        f"- **永久发布下载站（GitHub Pages）**：{pages_url}",
        f"- **运行环境**：`{entry['engine']}`",
        f"- **发布时间 (UTC)**：`{entry['published_at_utc']}`",
        "",
        "## 更新内容",
    ]
    for item in entry.get("changelog", []):
        lines.append(f"- {item}")
    lines.extend(["", "## 本版交付清单与 SHA-256 校验", "", "| 资产 | 大小 | 托管状态 | SHA-256 |", "| --- | --- | --- | --- |"])
    for a in entry.get("assets", []):
        if a.get("hosted_on") == "github_release":
            host_note = "GitHub Release 直传"
        elif a.get("download_url"):
            host_note = "外链镜像"
        else:
            host_note = "超 2 GiB 上限 (external_pending)"
        lines.append(f"| `{a['filename']}` | {a['human_size']} ({a['bytes']:,} B) | {host_note} | `{a['sha256']}` |")
    lines.extend([
        "",
        "> **说明**：",
        "> 1. 本发行版**不包含** 2.72 GiB 原版 `TTZL.apk` 本体。0.2.1 老用户直接覆盖解压或运行安装程序即可升级并保留原游戏包与本地存档；新用户自备原版 `TTZL.apk` 放入 `游戏包/ttzl/` 或在启动器导入即可。",
        "> 2. 若后续需要发布超过 GitHub Releases 2 GiB 单文件上限的大包，严禁私自分卷；脚本会自动将其完整字节数与 SHA-256 以 `external_pending` 写入 `docs/releases.json`，后续可通过 `--external-asset <文件>=<直链>` 一键回填。",
    ])
    return "\n".join(lines)


def ensure_pages(repo: str, branch: str, token: str) -> tuple[int, str, bool, int]:
    base_api = f"https://api.github.com/repos/{repo}"
    pcode, pinfo = gh_request("GET", f"{base_api}/pages", token)
    if pcode == 404:
        pcode, pinfo = gh_request("POST", f"{base_api}/pages", token, payload={"source": {"branch": branch, "path": "/docs"}})
    elif pcode == 200:
        cur_src = (pinfo.get("source") or {}) if isinstance(pinfo, dict) else {}
        if cur_src.get("branch") != branch or cur_src.get("path") != "/docs":
            pcode, pinfo = gh_request("PUT", f"{base_api}/pages", token, payload={"source": {"branch": branch, "path": "/docs"}})

    if pcode not in (200, 201, 204, 409):
        print(f"WARNING GitHub Pages API returned HTTP {pcode}: {pinfo}", file=sys.stderr)

    owner, repo_name = repo.split("/", 1)
    pages_url = f"https://{owner.lower()}.github.io/{repo_name}/"
    pages_ready = False
    pages_status = 0
    for _ in range(36):
        try:
            with urllib.request.urlopen(urllib.request.Request(pages_url + "releases.json", method="GET"), timeout=10) as r:
                pages_status = r.status
                if r.status == 200:
                    pages_ready = True
                    break
        except Exception:
            pass
        time.sleep(5)
    return pcode, pages_url, pages_ready, pages_status


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--repo", default="NikoNong/TTZL")
    ap.add_argument("--tag", required=True)
    ap.add_argument("--version", default="")
    ap.add_argument("--title", default="TTZL Desktop")
    ap.add_argument("--engine", default="Lunaria ARM64 + ANGLE D3D11 (Windows x64)")
    ap.add_argument("--branch", default="main")
    ap.add_argument("--prerelease", action="store_true")
    ap.add_argument("--highlights", nargs="*", default=[])
    ap.add_argument("--changelog", nargs="+", default=[])
    ap.add_argument("--assets", nargs="*", type=Path, default=[], help="Assets <= 2 GiB uploaded to GitHub Releases; > 2 GiB auto-recorded as external_pending without splitting")
    ap.add_argument("--external-asset", nargs="*", default=[], help="Oversized or external assets as <path>, <path>=<url>, or <filename>=<url> (with --backfill-only)")
    ap.add_argument("--sha256sums-out", type=Path, default=ROOT / "build/dist/SHA256SUMS.txt")
    ap.add_argument("--update-json-only", action="store_true")
    ap.add_argument("--backfill-only", action="store_true", help="Update external_mirror download_url in existing docs/releases.json entry and optionally sync Release body")
    ap.add_argument("--preserve-timestamp", action="store_true", help="Keep existing published_at_utc if tag already exists in docs/releases.json")
    args = ap.parse_args()

    owner, repo_name = args.repo.split("/", 1)
    pages_url = f"https://{owner.lower()}.github.io/{repo_name}/"
    backfill_mode = args.backfill_only or (bool(args.external_asset) and not args.assets and not args.changelog)

    if backfill_mode:
        if not RELEASES_JSON.is_file():
            print(f"ERROR: Missing {RELEASES_JSON}", file=sys.stderr)
            return 2
        doc = json.loads(RELEASES_JSON.read_text(encoding="utf-8"))
        entry = next((r for r in doc.get("releases", []) if r.get("tag") == args.tag), None)
        if not entry:
            print(f"ERROR: Tag {args.tag} not found in {RELEASES_JSON}", file=sys.stderr)
            return 2
        for spec in args.external_asset:
            target, url = parse_external_spec(spec)
            if not apply_external_backfill(entry, target, url):
                ep = Path(target)
                if not ep.is_file():
                    print(f"ERROR: Asset {target} not in releases.json and not found on disk", file=sys.stderr)
                    return 2
                entry["assets"].append(
                    make_asset_entry(ep, "external_mirror" if url else "external_pending", url, args.repo, args.tag)
                )
        RELEASES_JSON.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(json.dumps({"backfilledTag": args.tag, "releasesJson": str(RELEASES_JSON)}, ensure_ascii=False))
        if args.update_json_only:
            return 0
    else:
        if not args.version or not args.changelog:
            print("ERROR: --version and --changelog are required unless --backfill-only is used", file=sys.stderr)
            return 2
        github_assets: list[Path] = []
        external_assets: list[tuple[Path, str]] = []
        for p in args.assets:
            if not p.is_file():
                print(f"ERROR: Missing asset file: {p}", file=sys.stderr)
                return 2
            sz = p.stat().st_size
            if sz > MAX_GITHUB_ASSET_BYTES:
                print(f"INFO: Asset exceeds 2 GiB GitHub cap ({sz} > {MAX_GITHUB_ASSET_BYTES}); recording as external_pending without splitting: {p.name}", file=sys.stderr)
                external_assets.append((p, ""))
            else:
                github_assets.append(p)

        for spec in args.external_asset:
            path_str, url = parse_external_spec(spec)
            ep = Path(path_str)
            if not ep.is_file():
                print(f"ERROR: Missing external asset file: {ep}", file=sys.stderr)
                return 2
            external_assets.append((ep, url))

        sums_file = write_sha256sums(github_assets + [p for p, _ in external_assets], args.sha256sums_out)
        all_github_uploads = github_assets + [sums_file]

        published_at = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        if args.preserve_timestamp and RELEASES_JSON.is_file():
            old_doc = json.loads(RELEASES_JSON.read_text(encoding="utf-8"))
            old_entry = next((r for r in old_doc.get("releases", []) if r.get("tag") == args.tag), None)
            if old_entry and old_entry.get("published_at_utc"):
                published_at = old_entry["published_at_utc"]

        entry = update_releases_json(
            args.repo,
            args.tag,
            args.version,
            args.title,
            args.engine,
            args.highlights,
            args.changelog,
            all_github_uploads,
            external_assets,
            published_at,
        )
        print(json.dumps({
            "releasesJsonUpdated": str(RELEASES_JSON),
            "sha256Sums": str(sums_file),
            "tag": args.tag,
            "githubUploadCount": len(all_github_uploads),
            "externalAssetsCount": len(external_assets),
        }, ensure_ascii=False))
        if args.update_json_only:
            return 0

    token = os.environ.get("GITHUB_TOKEN", "").strip()
    if not token:
        print("ERROR: GITHUB_TOKEN environment variable is required", file=sys.stderr)
        return 2

    base_api = f"https://api.github.com/repos/{args.repo}"
    body_md = build_release_body(entry, pages_url)

    code, rel = gh_request("GET", f"{base_api}/releases/tags/{args.tag}", token)
    if code == 404:
        code, rel = gh_request(
            "POST",
            f"{base_api}/releases",
            token,
            payload={
                "tag_name": args.tag,
                "target_commitish": args.branch,
                "name": f"{args.tag} — {entry['title']}",
                "body": body_md,
                "draft": False,
                "prerelease": args.prerelease,
            },
        )
    elif code == 200 and isinstance(rel, dict):
        code, rel = gh_request(
            "PATCH",
            f"{base_api}/releases/{rel['id']}",
            token,
            payload={
                "tag_name": args.tag,
                "name": f"{args.tag} — {entry['title']}",
                "body": body_md,
                "draft": False,
                "prerelease": args.prerelease,
            },
        )
    if code not in (200, 201) or not isinstance(rel, dict):
        print(f"ERROR creating/updating release: HTTP {code} -> {rel}", file=sys.stderr)
        return 1

    release_id = rel["id"]
    uploaded = []
    if not backfill_mode:
        existing_assets = {a["name"]: a["id"] for a in rel.get("assets", [])}
        for p in all_github_uploads:
            if p.name in existing_assets:
                dcode, dres = gh_request("DELETE", f"{base_api}/releases/assets/{existing_assets[p.name]}", token)
                if dcode not in (200, 204):
                    print(f"ERROR deleting old asset {p.name}: {dcode} {dres}", file=sys.stderr)
                    return 1
            up_url = f"https://uploads.github.com/repos/{args.repo}/releases/{release_id}/assets?name={urllib.parse.quote(p.name)}"
            low = p.name.lower()
            if low.endswith(".apk") or low.endswith(".apks"):
                ctype = "application/vnd.android.package-archive"
            elif low.endswith(".exe"):
                ctype = "application/vnd.microsoft.portable-executable"
            elif low.endswith(".zip"):
                ctype = "application/zip"
            elif low.endswith(".txt"):
                ctype = "text/plain; charset=utf-8"
            else:
                ctype = "application/octet-stream"
            ucode, ures = gh_upload_file(up_url, token, p, content_type=ctype, timeout=1800)
            if ucode not in (200, 201) or not isinstance(ures, dict):
                print(f"ERROR uploading {p.name}: HTTP {ucode} -> {ures}", file=sys.stderr)
                return 1
            uploaded.append({"name": p.name, "size": ures.get("size"), "url": ures.get("browser_download_url")})

    pcode, pages_url, pages_ready, pages_status = ensure_pages(args.repo, args.branch, token)
    print(json.dumps({
        "releaseTag": args.tag,
        "releaseHtmlUrl": rel.get("html_url"),
        "uploadedAssets": uploaded,
        "pagesApiCode": pcode,
        "pagesUrl": pages_url,
        "pagesLive": pages_ready,
        "pagesStatus": pages_status,
    }, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
