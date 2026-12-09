# Alts Forever: Bags & Upgrades

Local extension for the installed Alts Forever 1.16.0 addon on the Forever client.
Open it with **`/afi`**, **`/af inventory`**, or the **Bags & Upgrades** button
above the Alts Forever overview. Reload the UI after installing it.

The window shows **bag items only** across all recorded alts, in an icon grid on
an opaque dark background. Equipped items, bank contents and mailbox items are
excluded. Equipped gear is retained only as the comparison baseline. Full item
variants remain separate. Gear, Materials, Other, and All bags tabs separate the
inventory. Hover an icon for alt eligibility, estimated upgrades, transfer status,
ownership and sale advice. Click to pin the full locations and replacement gear
in the detail panel; Shift-click links the item in chat. Scroll or use the paging
buttons. The recipient dropdown filters comparisons without hiding other alts
from sale-safety checks.

Normal bag item tooltips also show **Your alts: material uses**. Confirmed uses
come from the character's recorded learned recipes and reagent lists, including
grey recipes and capped professions. Broad material/profession matches (for
example leather and Leatherworking) are labelled as profession materials with
the usable recipe not verified. Stored skill-line IDs support localized profession
names. Open each alt's profession window to record exact recipes. Gear tooltips
list other alts who can equip it or need training/levels, with upgrade estimates;
binding restrictions still apply. The master Alts Forever tooltip switch is respected.

Filters: All items, Upgrades, Sell candidates. Upgrades require confirmed usability
and access. Green status dots mean keep, gold means review, blue means auction
candidate, and grey means vendor candidate. Sales are suggestions, not guarantees;
there is no automatic selling, auctioning, mailing, or item deletion.

## Data and comparison limits

- Reads Alts Forever's existing data, without replacing or rewriting its saves.
- Uses its class restrictions, levels, profession requirements, trained skills,
  selected roles, stat weights, paired slots, and set bonus calculations.
- The engine's percentage is improvement against the whole gear score. It is a
  heuristic, not a simulation of damage or healing. Its existing weapon setup
  constraints remain: incompatible one-/two-hand configurations show that a
  comparison is unavailable instead of presenting a false downgrade.
- Uses tooltip data to check item restrictions. Missing data stays unknown.
- Gear sale suggestions require exact item stats and complete, matching equipment
  snapshots within 24 hours for every potentially eligible alt. Future level
  requirements, upgrades, set bonuses, missing skills and binding uncertainty
  prevent a sale recommendation. Materials and quest items are never treated as
  unneeded based on gear scores. Poor-quality miscellaneous items with vendor
  value are vendor candidates, with a reminder to check other uses.
- Auction candidates have no recorded gear upgrade and an unbound copy; actual
  auction prices and demand are not evaluated. Off-spec, appearance and other
  personal uses still need manual review for all sale candidates.
- Shows non-equipment in the inventory, but does not evaluate consumable, recipe,
  quest-item, or crafting-material usefulness for each alt.
- Unrecorded item variants are not scored as known upgrades. Previously missing
  equipment slots are not treated as empty without a confirmed full gear scan.
- Binding is captured per carried/bank slot on future scans. Previously recorded
  binding stays unknown. Equipped BoE gear and BoP items cannot transfer to alts.
  Matching faction/ruleset is required for confirmed transfer. No mail is sent.
- Counts remain last recorded, not a live scan of logged-out characters. Log
  into each alt to refresh bags and comparison gear.
- Additional binding and gear-completeness metadata uses the separate
  `AltsForeverInventoryDB` saved variable. Unknown base inventory fields are not
  injected into Alts Forever's validated character records.

## Install, verify, restore

From this directory, with Python and `lupa` (Lua 5.1 runtime) installed:

```powershell
python install.py --dry-run
python test_inventory.py
python install.py
```

The default target is
`C:\Program Files (x86)\World of Warcraft\_forever_\Interface\AddOns\AltsForever`.
Use `--target` for another installation. The installer checks the original engine
source before making narrowly scoped changes and compiles the result as Lua 5.1.
The original tooltip behavior remains unchanged; its comparison function accepts
an optional flag so the inventory can also report equal or weaker gear.

Before changing any installed files, the installer saves originals and a SHA-256
manifest under `Documents\MarketLensData\addon-backups\alts-inventory-*`. It
reverts files if installation fails. Running it again is idempotent. To restore,
copy the backup's original files over the installed ones; the original manifests
stop loading the new inventory modules. Saved character inventory is untouched.

An addon-manager update can overwrite these local changes. Rerun the installer
after an update; it refuses engine versions that do not match its patch checks.

Tests execute the real patched upgrade engine under Lua 5.1, exercise the window
through mocked WoW frame APIs, test categories, bag-only counts, capture/binding,
sale-advice blockers and opaque background settings, and reconcile bag counts
against the locally available saved inventory. They do not replace an
in-game visual check after reloading the UI.
