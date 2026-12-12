#!/usr/bin/env python3
"""One-time removal of verified redundant incident deployment candidates."""
import json
from pathlib import Path
import shutil

root = Path("/var/lib/wowcensus-maintenance/architecture-recovery").resolve(strict=True)
targets = [root / name for name in (
    "recovery-v2.tar.gz", "recovery-v3.tar.gz", "recovery-v4.tar.gz", "testbins",
    "v2-20261212T000332Z/bin", "v3-20261212T001004Z/bin", "v4-20261212T002539Z/bin")]
targets += [Path("/srv/wcstaging/wcingest.recovery"), Path("/srv/wcstaging/wcworker.recovery")]
allowed_files = {"wcingest-v2", "wcworker-v2", "wowcensus-v2", "wcworker-v3", "wowcensus-v3", "wcingest-v4"}
checked = []
for path in targets:
    if not path.exists():
        continue
    resolved = path.resolve(strict=True)
    if path.is_symlink() or not (resolved.is_relative_to(root) or resolved in
                                  (Path("/srv/wcstaging/wcingest.recovery"), Path("/srv/wcstaging/wcworker.recovery"))):
        raise RuntimeError(f"unverified target: {path}")
    files = list(resolved.iterdir()) if resolved.is_dir() else [resolved]
    if resolved.is_dir() and any(not file.is_file() or file.is_symlink() or file.name not in allowed_files for file in files):
        raise RuntimeError(f"unexpected candidate directory contents: {resolved}")
    checked.append((resolved, files))
active = set()
for proc in Path("/proc").iterdir():
    if proc.name.isdigit():
        try:
            active.add((proc / "exe").resolve(strict=True))
        except (OSError, RuntimeError):
            pass
if any(file in active for _, files in checked for file in files):
    raise RuntimeError("candidate is still executing")
removed = []
for path, files in checked:
    removed.append({"path": str(path), "bytes": sum(file.stat().st_size for file in files)})
    if path.is_dir():
        shutil.rmtree(path)
    else:
        path.unlink()
record = {"removed": removed, "bytes": sum(item["bytes"] for item in removed)}
(root / "candidate-cleanup.json").write_text(json.dumps(record, indent=2) + "\n")
print(json.dumps(record, indent=2))
