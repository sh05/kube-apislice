#!/usr/bin/env python3
"""Render Krew and Homebrew package manifests from release checksums.txt."""

import pathlib
import re
import sys

PLATFORMS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")
PLACEHOLDER = "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")


def load_checksums(checksums_path: pathlib.Path) -> dict[str, str]:
    sums: dict[str, str] = {}
    for raw_line in checksums_path.read_text(encoding="utf-8").splitlines():
        parts = raw_line.split()
        if len(parts) == 2:
            digest, filename = parts[0].lower(), parts[1].lstrip("*")
            if not SHA256_RE.fullmatch(digest):
                raise ValueError(f"invalid SHA-256 digest for {filename!r}: {digest!r}")
            sums[filename] = digest
    return sums


def render_packages(
    repo_root: pathlib.Path,
    tag: str,
    chart_ver: str,
    checksums_path: pathlib.Path,
    out_dir: pathlib.Path,
) -> None:
    sums = load_checksums(checksums_path)

    krew_src = (repo_root / "packaging" / "krew" / "apislice.yaml").read_text(encoding="utf-8")
    brew_src = (repo_root / "packaging" / "homebrew" / "apislice.rb").read_text(encoding="utf-8")

    krew, n_ver = re.subn(r'(version:\s*")v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?(")', rf"\g<1>{tag}\g<2>", krew_src, count=1)
    if n_ver != 1:
        raise ValueError(f"expected exactly 1 Krew version field, got {n_ver}")
    krew = re.sub(
        r"/releases/download/v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?/apislice-v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+?)?-(linux|darwin)-",
        rf"/releases/download/{tag}/apislice-{tag}-\g<1>-",
        krew,
    )
    brew, n_brew_ver = re.subn(
        r'(version\s+")\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?(")',
        rf"\g<1>{chart_ver}\g<2>",
        brew_src,
        count=1,
    )
    if n_brew_ver != 1:
        raise ValueError(f"expected exactly 1 Homebrew version field, got {n_brew_ver}")

    krew_subs = 0
    brew_subs = 0
    for plat in PLATFORMS:
        archive = f"apislice-{tag}-{plat}.tar.gz"
        if archive not in sums:
            raise ValueError(f"missing checksum entry for required archive: {archive}")
        sha = sums[archive]

        krew, n_krew = re.subn(
            rf"(uri: .*{re.escape(archive)}\n\s+sha256: ){re.escape(PLACEHOLDER)}",
            rf"\g<1>{sha}",
            krew,
        )
        if n_krew != 1:
            raise ValueError(f"expected exactly 1 Krew substitution for {archive}, got {n_krew}")
        krew_subs += n_krew

        brew, n_brew = re.subn(
            rf'(url ".*{re.escape(plat)}\.tar\.gz"\n\s+sha256 "){re.escape(PLACEHOLDER)}(")',
            rf"\g<1>{sha}\g<2>",
            brew,
        )
        if n_brew != 1:
            raise ValueError(f"expected exactly 1 Homebrew substitution for {plat}, got {n_brew}")
        brew_subs += n_brew

    if krew_subs != len(PLATFORMS) or brew_subs != len(PLATFORMS):
        raise ValueError(f"unexpected substitution counts: krew={krew_subs}, brew={brew_subs}")
    if PLACEHOLDER in krew:
        raise ValueError("unreplaced placeholder remains in rendered Krew manifest")
    if PLACEHOLDER in brew:
        raise ValueError("unreplaced placeholder remains in rendered Homebrew formula")
    if f'version: "{tag}"' not in krew:
        raise ValueError(f"rendered Krew manifest missing expected version {tag!r}")
    if f'version "{chart_ver}"' not in brew:
        raise ValueError(f"rendered Homebrew formula missing expected version {chart_ver!r}")

    out_dir.mkdir(parents=True, exist_ok=True)
    (out_dir / "apislice.krew.yaml").write_text(krew, encoding="utf-8")
    (out_dir / "apislice.rb").write_text(brew, encoding="utf-8")


def main(argv: list[str]) -> int:
    if len(argv) != 5:
        print(
            "usage: render_release_packages.py <tag> <chart_ver> <checksums_file> <out_dir>",
            file=sys.stderr,
        )
        return 2
    tag, chart_ver, checksums_file, out_dir = argv[1:5]
    repo_root = pathlib.Path(__file__).resolve().parent.parent
    try:
        render_packages(repo_root, tag, chart_ver, pathlib.Path(checksums_file), pathlib.Path(out_dir))
    except Exception as exc:  # noqa: BLE001
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
