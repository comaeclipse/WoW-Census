"""Install the inventory extension into the user's existing Alts Forever addon.

Exact source checks prevent silently patching an incompatible upgrade engine.
All changed files are backed up before any installed file is replaced.
"""
from __future__ import annotations

import argparse
from datetime import datetime
import hashlib
import json
from pathlib import Path
import shutil

HERE = Path(__file__).resolve().parent
DEFAULT = Path(r"C:\Program Files (x86)\World of Warcraft\_forever_\Interface\AddOns\AltsForever")
BEGIN = "-- BEGIN MARKETLENS INVENTORY BRIDGE"
END = "-- END MARKETLENS INVENTORY BRIDGE"
MODULES = ("InventoryModel.lua", "InventoryCapture.lua", "InventoryUI.lua", "InventoryUses.lua")
REPLACEMENTS = (
    ("local function Compare(c, info, link)", "local function Compare(c, info, link, allResults)"),
    ("if new <= 0 and not info.set then return nil end", "if not allResults and new <= 0 and not info.set then return nil end"),
    ("if not best or (best <= 0 and not empty) then return nil end", "if not best or (not allResults and best <= 0 and not empty) then return nil end"),
    ("local gain = total > 0 and (plain + delta) * 100 / total or NEW", "local gain = total > 0 and (plain + delta) * 100 / total or (allResults and plain + delta <= 0 and 0 or NEW)"),
)


def prepare(target: Path) -> dict[str, str]:
    source = (target / "Upgrades.lua").read_text(encoding="utf-8-sig")
    if BEGIN in source:
        start, end = source.index(BEGIN), source.index(END) + len(END)
        source = source[:start].rstrip() + "\n" + source[end:].strip()
    for before, after in REPLACEMENTS:
        if source.count(after) == 1:
            continue
        if source.count(before) != 1:
            raise ValueError(f"Unsupported Upgrades.lua: expected one occurrence of {before!r}")
        source = source.replace(before, after, 1)
    bridge = (HERE / "UpgradeBridge.lua").read_text(encoding="utf-8")
    source = source.rstrip() + "\n\n" + bridge[bridge.index(BEGIN):].rstrip() + "\n"
    output = {"Upgrades.lua": source}
    for module in MODULES:
        output[module] = (HERE / module).read_text(encoding="utf-8")
    for toc in sorted(target.glob("*.toc")):
        text = toc.read_text(encoding="utf-8-sig")
        lines = [line for line in text.splitlines() if line.strip() not in MODULES]
        found = False
        for i, line in enumerate(lines):
            if line.startswith("## SavedVariables:"):
                found = True
                values = [v.strip() for v in line.split(":", 1)[1].split(",")]
                if "AltsForeverInventoryDB" not in values:
                    values.append("AltsForeverInventoryDB")
                lines[i] = "## SavedVariables: " + ", ".join(values)
        if not found or "Upgrades.lua" not in lines:
            raise ValueError(f"Unsupported addon manifest: {toc}")
        output[toc.name] = "\n".join(lines).rstrip() + "\n\n" + "\n".join(MODULES) + "\n"
    if not any(name.endswith(".toc") for name in output):
        raise ValueError("No addon manifest found")
    return output


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", type=Path, default=DEFAULT)
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    target = args.target.resolve(strict=True)
    output = prepare(target)
    # A real Lua parser checks every module and the patched original before installation.
    from lupa.lua51 import LuaRuntime
    runtime = LuaRuntime(unpack_returned_tuples=True)
    compile_lua = runtime.eval("function(s, name) local f,e=loadstring(s,name); assert(f,e); return true end")
    for name, text in output.items():
        if name.endswith(".lua"):
            compile_lua(text, name)
    changed = {name: text for name, text in output.items()
               if not (target / name).exists() or (target / name).read_text(encoding="utf-8-sig") != text}
    if args.dry_run:
        print(json.dumps({"target": str(target), "would_change": list(changed)}, indent=2))
        return
    if not changed:
        print("Already installed; no files changed.")
        return
    backup = Path.home() / "Documents/MarketLensData/addon-backups" / ("alts-inventory-" + datetime.now().strftime("%Y%m%d-%H%M%S-%f"))
    backup.mkdir(parents=True)
    manifest = {}
    for name in changed:
        path = target / name
        if path.exists():
            shutil.copy2(path, backup / name)
            manifest[name] = hashlib.sha256(path.read_bytes()).hexdigest()
        else:
            manifest[name] = None
    (backup / "manifest.json").write_text(json.dumps(manifest, indent=2), encoding="utf-8")
    try:
        for name, text in changed.items():
            temporary = target / (name + ".inventory-tmp")
            temporary.write_text(text, encoding="utf-8", newline="\n")
            temporary.replace(target / name)
    except Exception:
        for name, original_hash in manifest.items():
            if original_hash:
                shutil.copy2(backup / name, target / name)
            else:
                (target / name).unlink(missing_ok=True)
        raise
    print(json.dumps({"installed": str(target), "backup": str(backup), "files": list(changed)}, indent=2))


if __name__ == "__main__":
    main()
