#!/usr/bin/env python3
"""Collect third-party LICENSE/NOTICE/PATENTS files for binary distributions.

Covers:
1. Go standard library (GOROOT/LICENSE and optional PATENTS)
2. Go modules actually linked into ./cmd/papaya-down (respects GOOS/GOARCH env)
3. Frontend production dependencies from web/package-lock.json & web/node_modules
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

LEGAL_FILE_RE = re.compile(r"^(license|licence|copying|notice|patents)(\..+)?$", re.IGNORECASE)


def find_legal_files(directory: Path) -> list[Path]:
    if not directory.is_dir():
        return []
    found = [
        p
        for p in sorted(directory.iterdir(), key=lambda x: x.name.lower())
        if p.is_file() and LEGAL_FILE_RE.match(p.name)
    ]
    return found


def read_text(path: Path) -> str:
    return path.read_text(encoding="utf-8", errors="replace").strip()


def collect_go_stdlib() -> tuple[str, list[tuple[str, str]]]:
    goroot = Path(subprocess.check_output(["go", "env", "GOROOT"], text=True).strip())
    goversion = subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip()
    files = find_legal_files(goroot)
    if not any(f.name.lower().startswith("license") for f in files) and goroot.name == "libexec":
        seen = {f.name.lower() for f in files}
        files.extend(f for f in find_legal_files(goroot.parent) if f.name.lower() not in seen)
    if not any(f.name.lower().startswith("license") for f in files):
        raise RuntimeError(f"Go LICENSE not found under GOROOT={goroot}")
    return goversion, [(f.name, read_text(f)) for f in files]


def is_license_file(name: str) -> bool:
    base = Path(name).name.lower()
    return base.startswith(("license", "licence", "copying"))


def looks_like_license_text(text: str) -> bool:
    lower = text.lower()
    if len(text) < 80:
        return False
    return any(k in lower for k in ("permission", "redistribution", "copyright", "apache license", "mozilla public", "gnu ", "licensed under"))


def collect_go_modules(repo_root: Path, tags: str, pkg: str) -> list[dict]:
    cmd = [
        "go",
        "list",
        "-deps",
        "-f",
        "{{if .Module}}{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}\t{{.Module.Main}}\t{{.Dir}}{{end}}",
    ]
    if tags:
        cmd.extend(["-tags", tags])
    cmd.append(pkg)
    out = subprocess.check_output(cmd, cwd=repo_root, text=True)

    modules: dict[str, dict] = {}
    for line in out.splitlines():
        line = line.strip()
        if not line:
            continue
        parts = line.split("\t")
        if len(parts) != 5:
            continue
        mod_path, version, mod_dir, is_main, pkg_dir = parts
        if is_main == "true" or not mod_path:
            continue
        if not mod_dir:
            raise RuntimeError(f"Go module {mod_path}@{version} has empty Dir (run 'go mod download' first)")

        entry = modules.get(mod_path)
        if entry is None:
            entry = {
                "name": mod_path,
                "version": version,
                "mod_dir": Path(mod_dir).resolve(),
                "files_map": {},
            }
            modules[mod_path] = entry

        mod_root = entry["mod_dir"]
        cur = Path(pkg_dir).resolve() if pkg_dir else mod_root
        visited_root = False
        while True:
            for f in find_legal_files(cur):
                rel = f.relative_to(mod_root).as_posix()
                if rel not in entry["files_map"]:
                    entry["files_map"][rel] = read_text(f)
            if cur == mod_root:
                visited_root = True
                break
            if cur == cur.parent:
                break
            cur = cur.parent
        if not visited_root:
            for f in find_legal_files(mod_root):
                rel = f.relative_to(mod_root).as_posix()
                if rel not in entry["files_map"]:
                    entry["files_map"][rel] = read_text(f)

    result: list[dict] = []
    for mod_path in sorted(modules):
        entry = modules[mod_path]
        files_map: dict[str, str] = entry["files_map"]
        if not any(is_license_file(rel) and looks_like_license_text(body) for rel, body in files_map.items()):
            raise RuntimeError(
                f"No valid LICENSE file found for Go module {mod_path}@{entry['version']} in {entry['mod_dir']}"
            )
        ordered = sorted(files_map.items(), key=lambda kv: (kv[0].count("/"), kv[0].lower()))
        result.append(
            {
                "name": entry["name"],
                "version": entry["version"],
                "files": ordered,
            }
        )
    return result


def package_name_from_lock_key(key: str) -> str:
    idx = key.rfind("node_modules/")
    return key[idx + len("node_modules/") :] if idx >= 0 else key


def fallback_web_license(repo_root: Path, pkg_name: str) -> Path | None:
    safe = pkg_name.replace("/", "__")
    cand = repo_root / "tools" / "licenses" / f"{safe}.LICENSE"
    return cand if cand.is_file() else None


# Libraries bundled directly into upstream dist builds or injected into the
# production bundle at build time (not listed as separate production nodes in
# web/package-lock.json).
BUNDLED_WEB_DEPS: dict[str, list[dict]] = {
    "@vant/popperjs": [
        {
            "name": "@popperjs/core (bundled in @vant/popperjs)",
            "version": "2.11.6",
            "license": "MIT",
            "covers": ["@popperjs/core"],
            "files": [("LICENSE", "@popperjs__core.LICENSE")],
        },
    ],
    "artplayer": [
        {
            "name": "hint.css (bundled in artplayer)",
            "version": "2.7.0",
            "license": "MIT",
            "covers": ["hint.css"],
            "files": [("LICENSE", "hint.css.LICENSE")],
        },
    ],
    "hls.js": [
        {
            "name": "eventemitter3 (bundled in hls.js)",
            "version": "5.0.4",
            "license": "MIT",
            "covers": ["eventemitter3"],
            "files": [("LICENSE", "eventemitter3.LICENSE")],
        },
        {
            "name": "url-toolkit (bundled in hls.js)",
            "version": "2.2.5",
            "license": "Apache-2.0",
            "covers": ["url-toolkit"],
            "files": [("LICENSE", "url-toolkit.LICENSE")],
        },
        {
            "name": "@svta/common-media-library (bundled in hls.js)",
            "version": "cml-cmcd 2.4.0 / cml-id3 1.0.6 / cml-structured-field-values 1.1.3 / cml-utils 1.5.0",
            "license": "Apache-2.0",
            "covers": [
                "@svta/cml-cmcd",
                "@svta/cml-id3",
                "@svta/cml-structured-field-values",
                "@svta/cml-utils",
            ],
            "files": [
                ("LICENSE", "@svta__common-media-library.LICENSE"),
                ("NOTICE", "@svta__common-media-library.NOTICE"),
            ],
        },
    ],
    "vite": [
        {
            "name": "vite (runtime modulepreload helper)",
            "version": "6.4.6",
            "license": "MIT",
            "covers": ["vite"],
            "dev_runtime": True,
            "files": [("LICENSE", "vite.LICENSE")],
        },
    ],
}


def verify_sourcemap_bundled_deps(web_dir: Path, covered_pkgs: set[str]) -> None:
    """Fail if an upstream dist sourcemap bundles an unaccounted node_modules package."""
    for rel_map in ("node_modules/hls.js/dist/hls.mjs.map",):
        map_path = web_dir / rel_map
        if not map_path.is_file():
            continue
        data = json.loads(map_path.read_text(encoding="utf-8", errors="replace"))
        unknown: set[str] = set()
        for src in data.get("sources", []):
            if "node_modules/" not in src:
                continue
            tail = src.split("node_modules/", 1)[1]
            parts = tail.split("/")
            pkg = f"{parts[0]}/{parts[1]}" if parts[0].startswith("@") and len(parts) >= 2 else parts[0]
            if pkg and pkg not in covered_pkgs:
                unknown.add(pkg)
        if unknown:
            raise RuntimeError(
                f"{rel_map} bundles unaccounted third-party packages: {sorted(unknown)}. "
                f"Add their licenses to tools/licenses/ and BUNDLED_WEB_DEPS."
            )


def collect_web_prod_deps(repo_root: Path, web_dir: Path) -> list[dict]:
    lock_path = web_dir / "package-lock.json"
    if not lock_path.is_file():
        raise RuntimeError(f"Missing {lock_path}")
    lock = json.loads(lock_path.read_text(encoding="utf-8"))
    packages = lock.get("packages", {})

    seen: dict[tuple[str, str], dict] = {}
    present_names: set[str] = set()
    all_lock_versions: dict[str, str] = {}
    for key, meta in sorted(packages.items()):
        if not key.startswith("node_modules/"):
            continue
        name = meta.get("name") or package_name_from_lock_key(key)
        version = meta.get("version", "")
        if key == f"node_modules/{name}" and version:
            all_lock_versions[name] = version
        if meta.get("dev") or meta.get("devOptional"):
            continue
        pkg_dir = web_dir / key
        spdx = meta.get("license", "")
        present_names.add(name)
        if (name, version) in seen:
            continue

        files = find_legal_files(pkg_dir)
        file_entries = [(f.name, read_text(f)) for f in files]
        if not any(is_license_file(fname) and looks_like_license_text(body) for fname, body in file_entries):
            fallback = fallback_web_license(repo_root, name)
            if fallback is not None:
                text = read_text(fallback)
                if not looks_like_license_text(text):
                    raise RuntimeError(f"Fallback license {fallback} for {name}@{version} is invalid/too short")
                file_entries.append((f"LICENSE (upstream fallback: {fallback.name})", text))
            else:
                raise RuntimeError(
                    f"Missing full LICENSE text for frontend package {name}@{version} at {pkg_dir}. "
                    f"Add verified upstream license to tools/licenses/{name.replace('/', '__')}.LICENSE"
                )

        seen[(name, version)] = {
            "name": name,
            "version": version,
            "license": spdx,
            "files": file_entries,
        }

    covered_pkgs = set(present_names)
    for parent, specs in sorted(BUNDLED_WEB_DEPS.items()):
        for spec in specs:
            if spec.get("dev_runtime"):
                if parent not in all_lock_versions:
                    continue
                version = all_lock_versions[parent]
            else:
                if parent not in present_names:
                    continue
                version = spec["version"]
            entries: list[tuple[str, str]] = []
            for label, fname in spec["files"]:
                fpath = repo_root / "tools" / "licenses" / fname
                if not fpath.is_file():
                    raise RuntimeError(f"Missing bundled license file {fpath} for {spec['name']}")
                text = read_text(fpath)
                if is_license_file(label) and not looks_like_license_text(text):
                    raise RuntimeError(f"Bundled license file {fpath} for {spec['name']} is invalid/too short")
                entries.append((f"{label} ({fname})", text))
            seen[(spec["name"], version)] = {
                "name": spec["name"],
                "version": version,
                "license": spec["license"],
                "files": entries,
            }
            covered_pkgs.update(spec.get("covers", []))

    verify_sourcemap_bundled_deps(web_dir, covered_pkgs)
    return [seen[k] for k in sorted(seen)]


def render_document(
    goversion: str,
    stdlib_files: list[tuple[str, str]],
    go_modules: list[dict],
    web_deps: list[dict],
) -> str:
    sep = "=" * 78
    sub = "-" * 78
    lines: list[str] = [
        "THIRD-PARTY SOFTWARE LICENSES AND NOTICES",
        sep,
        "",
        "This binary distribution of papaya-down incorporates third-party open-source",
        "components listed below. Each component remains governed by its own license,",
        "independent of papaya-down's LICENSE.",
        "",
        "SUMMARY",
        sub,
        f"- Go Standard Library ({goversion})",
    ]
    for m in go_modules:
        fnames = ", ".join(name for name, _ in m["files"])
        lines.append(f"- [Go] {m['name']} {m['version']} ({fnames})")
    for w in web_deps:
        lic = f" [{w['license']}]" if w.get("license") else ""
        fnames = ", ".join(name for name, _ in w["files"])
        lines.append(f"- [Web] {w['name']} {w['version']}{lic} ({fnames})")

    lines.extend(["", sep, f"Go Standard Library ({goversion})", sep])
    for fname, body in stdlib_files:
        lines.extend(["", f"--- {fname} ---", "", body])

    for m in go_modules:
        lines.extend(["", sep, f"[Go] {m['name']} {m['version']}", sep])
        for fname, body in m["files"]:
            lines.extend(["", f"--- {fname} ---", "", body])

    for w in web_deps:
        lic = f" ({w['license']})" if w.get("license") else ""
        lines.extend(["", sep, f"[Web] {w['name']} {w['version']}{lic}", sep])
        for fname, body in w["files"]:
            lines.extend(["", f"--- {fname} ---", "", body])

    lines.append("")
    return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description="Generate THIRD_PARTY_LICENSES.txt")
    parser.add_argument("--repo", default=".", help="Repository root directory")
    parser.add_argument("--out", required=True, help="Output file path")
    parser.add_argument("--tags", default="embedweb", help="Go build tags")
    parser.add_argument("--pkg", default="./cmd/papaya-down", help="Main Go package")
    parser.add_argument("--skip-web", action="store_true", help="Skip frontend production deps")
    args = parser.parse_args()

    repo_root = Path(args.repo).resolve()
    goversion, stdlib_files = collect_go_stdlib()
    go_modules = collect_go_modules(repo_root, args.tags, args.pkg)
    web_deps = [] if args.skip_web else collect_web_prod_deps(repo_root, repo_root / "web")

    doc = render_document(goversion, stdlib_files, go_modules, web_deps)
    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(doc, encoding="utf-8")

    # Sanity verification of critical upstream attributions (including subpackage & fallback texts)
    required_markers = [
        "Go Standard Library",
        "github.com/refraction-networking/utls",
        "dicttls/LICENSE",
        "github.com/klauspost/compress",
        "zstd/internal/xxhash/LICENSE.txt",
        "github.com/imroc/req/v3",
        "github.com/bluenviron/gohlslib/v2",
        "gopkg.in/yaml.v3",
    ]
    if not args.skip_web:
        required_markers.extend([
            "hls.js",
            "vue",
            "vant",
            "artplayer",
            "Copyright (c) 2018 Harvey Zhao",
            "@vue/devtools-api",
            "hint.css (bundled in artplayer)",
            "Copyright (c) 2021 Kushagra Gour",
            "eventemitter3 (bundled in hls.js)",
            "Copyright (c) 2014 Arnout Kazemier",
            "url-toolkit (bundled in hls.js)",
            "Copyright 2016 Tom Jenkinson",
            "@svta/common-media-library (bundled in hls.js)",
            "Copyright (c) 2020 Jxck",
            "@popperjs/core (bundled in @vant/popperjs)",
            "Copyright (c) 2019 Federico Zivolo",
            "vite (runtime modulepreload helper)",
            "VoidZero Inc. and Vite contributors",
        ])
    missing = [m for m in required_markers if m not in doc]
    if missing:
        raise RuntimeError(f"Generated license notice missing expected entries: {missing}")

    print(
        f"Wrote {out_path} ({len(doc)} bytes): Go stdlib + {len(go_modules)} Go modules + {len(web_deps)} web prod packages"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
