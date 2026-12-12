#!/usr/bin/env python3
"""Remove only hash-verified candidates retained locally and already installed."""
import hashlib
import json
from pathlib import Path

root = Path('/var/lib/wowcensus-maintenance/architecture-recovery').resolve(strict=True)
candidates = []
for directory, names in [('alerts-v1', ['wcalert']), ('compression-v5', ['wcingest', 'wcspool', 'staging.test'])]:
    manifest = json.loads((root / directory / 'manifest.json').read_text())
    candidates += [(root / directory / name, manifest[name]) for name in names]
candidates += [(root / 'alerts-v1.tar.gz', 'bf999b0a8aa5ef45e5e58abc6363a234230f3cc78c5fd9a83b9ee863a435ded5'),
               (root / 'compression-v5.tar.gz', 'd3b4ccafbc806fcff554d3d52267cd515dba95f4f140e9fb827cf851d6f55e45'),
               (root / 'census-cursor.test', '473c90b06451eda09bb5675228efca26d1a9abee18219913fd99dfe2bd39f24a'),
               (Path('/srv/wcstaging/census-cursor.test'), '473c90b06451eda09bb5675228efca26d1a9abee18219913fd99dfe2bd39f24a')]
active = set()
for proc in Path('/proc').iterdir():
    if proc.name.isdigit():
        try:
            active.add((proc / 'exe').resolve(strict=True))
        except (OSError, RuntimeError):
            pass
checked = []
for path, expected in candidates:
    if not path.exists():
        continue
    resolved = path.resolve(strict=True)
    if path.is_symlink() or not path.is_file() or resolved in active:
        raise SystemExit('Candidate unsafe/active: ' + str(path))
    if not resolved.is_relative_to(root) and resolved != Path('/srv/wcstaging/census-cursor.test'):
        raise SystemExit('Outside explicit candidate roots')
    if hashlib.sha256(path.read_bytes()).hexdigest() != expected:
        raise SystemExit('Candidate changed: ' + str(path))
    checked.append((path, path.stat().st_size))
for path, _ in checked:
    path.unlink()
record = {'reclaimed_bytes': sum(size for _, size in checked), 'removed': [{'path': str(path), 'bytes': size} for path, size in checked]}
(root / 'tranche-candidate-cleanup.json').write_text(json.dumps(record, indent=2) + '\n')
print(json.dumps(record, indent=2))
