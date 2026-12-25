#!/usr/bin/env python3
"""Combine multiple single-architecture 64-bit Mach-O binaries into a macOS Universal Binary."""

import argparse
import os
import struct
import sys

FAT_MAGIC = 0xCAFEBABE
MH_MAGIC_64 = 0xFEEDFACF
MH_CIGAM_64 = 0xCFFAEDFE
ALIGN_POW2 = 14  # 16384-byte page alignment (required for Apple Silicon arm64)
ALIGN_BYTES = 1 << ALIGN_POW2


def read_macho64_slice(path: str) -> tuple[int, int, bytes]:
    with open(path, "rb") as f:
        data = f.read()
    if len(data) < 32:
        raise ValueError(f"{path}: file too small to be a Mach-O binary")
    magic_le = struct.unpack_from("<I", data, 0)[0]
    if magic_le == MH_MAGIC_64:
        cputype, cpusubtype = struct.unpack_from("<II", data, 4)
    elif magic_le == MH_CIGAM_64:
        cputype, cpusubtype = struct.unpack_from(">II", data, 4)
    else:
        raise ValueError(f"{path}: unsupported Mach-O magic 0x{magic_le:08x}")
    return cputype, cpusubtype, data


def align_up(offset: int, boundary: int) -> int:
    rem = offset % boundary
    return offset if rem == 0 else offset + (boundary - rem)


def build_universal(inputs: list[str], output: str) -> None:
    if len(inputs) < 2:
        raise ValueError("need at least 2 Mach-O input slices")
    slices = []
    seen_cpus = set()
    for p in inputs:
        cputype, cpusubtype, data = read_macho64_slice(p)
        if (cputype, cpusubtype) in seen_cpus:
            raise ValueError(f"duplicate Mach-O architecture (0x{cputype:x}, 0x{cpusubtype:x}) in {p}")
        seen_cpus.add((cputype, cpusubtype))
        slices.append((cputype, cpusubtype, data))

    header_size = 8 + 20 * len(slices)
    offset = align_up(header_size, ALIGN_BYTES)
    entries = []
    for cputype, cpusubtype, data in slices:
        entries.append((cputype, cpusubtype, offset, len(data), ALIGN_POW2, data))
        offset = align_up(offset + len(data), ALIGN_BYTES)

    out_dir = os.path.dirname(os.path.abspath(output))
    os.makedirs(out_dir, exist_ok=True)
    with open(output, "wb") as f:
        f.write(struct.pack(">II", FAT_MAGIC, len(entries)))
        for cputype, cpusubtype, off, size, align, _ in entries:
            f.write(struct.pack(">IIIII", cputype, cpusubtype, off, size, align))
        for _, _, off, _, _, data in entries:
            cur = f.tell()
            if off > cur:
                f.write(b"\x00" * (off - cur))
            f.write(data)
    os.chmod(output, 0o755)


def main() -> int:
    parser = argparse.ArgumentParser(description="Create a macOS Mach-O Universal Binary")
    parser.add_argument("--out", required=True, help="Output universal binary path")
    parser.add_argument("inputs", nargs="+", help="Single-arch Mach-O 64-bit binaries")
    args = parser.parse_args()
    build_universal(args.inputs, args.out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
